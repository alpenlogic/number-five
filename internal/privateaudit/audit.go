//go:build production && privateaudit

// Package privateaudit is a private production switch's call audit (§9): it
// keeps every committed call event in local files, plaintext or encrypted
// for the administrator's RSA key. It is compiled only into the production
// build with the privateaudit tag, and the switch refuses it on a public
// network. It is separate from the development journals, which production
// never contains.
//
// Committed events pass through two bounded stages. The engine hands each
// one to Record, which only copies it into a queue, or, when the queue is
// full or audit is failing, notes it as a gap; it never waits. The sealing
// stage turns records into file operations: plaintext lines, or frames
// encrypted in memory. The disk stage writes and syncs them. So in encrypted
// mode only ciphertext waits for the disk, and no stage retains plaintext to
// retry it. The queue bound covers both stages together.
//
// Any failure (a full queue, or a failed create, write or sync) closes
// admission: new dials and invitations get audit_unavailable while calls in
// progress continue. A segment whose write or sync failed is abandoned and
// the call continues in a new segment, with a fresh key when encrypted,
// beginning with an AUDIT_GAP record of the sequences that may be missing.
// A failed plaintext segment is first cut back to its last synced line, so
// viewers never see a partial line, and a segment with nothing synced is
// removed. Segment numbers after a call's first come from one serial that
// only grows, so no file name is reused. To recover, the disk stage first
// probes the directory as it opens call files (create, write, sync, remove,
// directory sync); then every pending gap is written to its call's file and
// an AUDIT_RECOVERED record to the health file, and admission reopens only
// once all of them are synced with no newer failure. Logging never happens
// under a lock that Record takes. Nothing here is a crash-delivery
// guarantee: events still queued when the process dies are lost without a
// gap record.
package privateaudit

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/alpenlogic/number-five/internal/auditenvelope"
	"github.com/alpenlogic/number-five/internal/calls"
)

const (
	// Queue bounds across both stages.
	DefaultMaxQueueRecords = 4096
	DefaultMaxQueueBytes   = 16 << 20
	// Segment limits: a call rolls to a new segment, never a call cap.
	DefaultMaxSegmentBytes   = 64 << 20
	DefaultMaxSegmentRecords = auditenvelope.MaxRecords
	// DefaultMaxOpenSegments bounds open files; the least recently used
	// call's segment is finished first.
	DefaultMaxOpenSegments = 256
	// DefaultMaxCalls bounds per-call state, including calls with gaps
	// waiting to be reported while audit is failing.
	DefaultMaxCalls = 16384
	// DefaultRetryInterval is how often a failing audit tries to recover.
	DefaultRetryInterval = 5 * time.Second
	healthFile           = "audit-health.jsonl"
)

// Config selects and bounds a private switch's audit. Zero limits use the
// defaults.
type Config struct {
	// Mode is "plaintext" or "encrypted".
	Mode string
	// Directory holds the audit files. It is created 0700 when missing and
	// must otherwise be a directory of this user's with no group or other
	// access.
	Directory string
	// Recipient is the encrypted mode's recipient key: the contents of a
	// PEM certificate or public key file. Plaintext mode takes none.
	Recipient []byte
	// Log receives payload-free failure and recovery notices.
	Log io.Writer

	MaxQueueRecords   int
	MaxQueueBytes     int
	MaxSegmentBytes   int64
	MaxSegmentRecords uint64
	MaxOpenSegments   int
	MaxCalls          int
	RetryInterval     time.Duration

	now  func() time.Time
	open func(path string, flag int, perm os.FileMode) (file, error)
}

// file is what the disk stage needs of an open file.
type file interface {
	io.Writer
	Sync() error
	Truncate(int64) error
	Close() error
}

func openFile(path string, flag int, perm os.FileMode) (file, error) {
	return os.OpenFile(path, flag|syscall.O_NOFOLLOW, perm)
}

// Stats are payload-free counters.
type Stats struct {
	Records   uint64 // events written
	Dropped   uint64 // events noted as gaps before reaching a file
	Abandoned uint64 // segments abandoned after a failed write or sync
	Gaps      uint64 // gap records written
	Failures  uint64 // times audit started failing
	Untracked uint64 // dropped events whose call could not be tracked
}

// Sink is the audit recorder handed to the engine.
type Sink struct {
	cfg       Config
	recipient *auditenvelope.Recipient

	failed     atomic.Bool
	generation atomic.Uint64
	// probed is the failure generation whose file probe succeeded.
	probed atomic.Uint64

	mu          sync.Mutex
	in          []calls.AuditRecord
	out         []op
	queued      int // records waiting in either stage
	queuedBytes int
	dropped     map[string]*gap
	untracked   uint64
	losses      []loss
	reasons     []string // failure categories for the stages to log
	closing     bool

	sealWake, diskWake chan struct{}
	// laneWake tells the sealing stage that closings were done.
	laneWake           chan struct{}
	sealDone, diskDone chan struct{}

	stats struct{ records, dropped, abandoned, gaps, failures, untracked atomic.Uint64 }
	// calls and openSegments are the sealing stage's current counts.
	calls, openSegments atomic.Int64
	// finishing counts closings queued but not yet done by the disk stage,
	// at most MaxOpenSegments.
	finishing atomic.Int64
}

// gap is a range of a call's sequences that may be missing.
type gap struct {
	from, to uint64
	ended    bool
}

func (g *gap) add(from, to uint64) {
	if g.from == 0 || from < g.from {
		g.from = from
	}
	if to > g.to {
		g.to = to
	}
}

// loss is the disk stage's report of sequences that did not reach a synced
// file; abandoned means the segment itself was given up.
type loss struct {
	call      string
	seg       uint64
	from, to  uint64
	abandoned bool
	ended     bool // the call's end was among what was lost
}

type opKind uint8

const (
	opOpen opKind = iota
	opAppend
	opClose
	opProbe
	opHealth
)

type op struct {
	kind        opKind
	call        string
	seg         uint64
	name        string
	data        []byte
	first, last uint64 // the sequences data holds, if any
	gap         gap    // the gap a gap line reports, re-reported if it is lost
	close       bool   // opAppend: the segment ends with this line
	retire      bool   // the call ended with this segment
	generation  uint64 // opProbe, opHealth: the failure it would recover from
	reserved    bool   // it holds size bytes and one item of the queue bound
	ends        bool   // opClose: counted in finishing until the disk does it
	size        int
}

// Open validates the configuration, writes and syncs a start record, and
// starts the stages. Close stops them.
func Open(cfg Config) (*Sink, error) {
	if cfg.MaxQueueRecords == 0 {
		cfg.MaxQueueRecords = DefaultMaxQueueRecords
	}
	if cfg.MaxQueueBytes == 0 {
		cfg.MaxQueueBytes = DefaultMaxQueueBytes
	}
	if cfg.MaxSegmentBytes == 0 {
		cfg.MaxSegmentBytes = DefaultMaxSegmentBytes
	}
	if cfg.MaxSegmentRecords == 0 || cfg.MaxSegmentRecords > auditenvelope.MaxRecords {
		cfg.MaxSegmentRecords = DefaultMaxSegmentRecords
	}
	if cfg.MaxOpenSegments == 0 {
		cfg.MaxOpenSegments = DefaultMaxOpenSegments
	}
	if cfg.MaxCalls == 0 {
		cfg.MaxCalls = DefaultMaxCalls
	}
	// Eviction needs a call without an open segment.
	cfg.MaxCalls = max(cfg.MaxCalls, 2)
	cfg.MaxOpenSegments = min(cfg.MaxOpenSegments, cfg.MaxCalls-1)
	if cfg.RetryInterval == 0 {
		cfg.RetryInterval = DefaultRetryInterval
	}
	if cfg.now == nil {
		cfg.now = time.Now
	}
	if cfg.open == nil {
		cfg.open = openFile
	}
	if cfg.Log == nil {
		cfg.Log = io.Discard
	}
	s := &Sink{cfg: cfg, dropped: map[string]*gap{}, sealWake: make(chan struct{}, 1), diskWake: make(chan struct{}, 1), laneWake: make(chan struct{}, 1), sealDone: make(chan struct{}), diskDone: make(chan struct{})}
	switch cfg.Mode {
	case "plaintext":
		if len(cfg.Recipient) != 0 {
			return nil, errors.New("plaintext audit takes no recipient key; remove recipientCertificate or choose encrypted")
		}
	case "encrypted":
		if len(cfg.Recipient) == 0 {
			return nil, errors.New("encrypted audit needs recipientCertificate, the administrator's PEM certificate or public key")
		}
		r, err := auditenvelope.ParseRecipient(cfg.Recipient)
		if err != nil {
			return nil, err
		}
		s.recipient = r
	default:
		return nil, errors.New("audit mode must be off, plaintext or encrypted")
	}
	if err := privateDirectory(cfg.Directory); err != nil {
		return nil, err
	}
	health, err := cfg.open(filepath.Join(cfg.Directory, healthFile), os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0600)
	if err != nil {
		return nil, fmt.Errorf("cannot open the audit health file: %w", err)
	}
	start := map[string]any{"type": "AUDIT_STARTED", "at": cfg.now().UTC(), "mode": cfg.Mode}
	if s.recipient != nil {
		start["recipient"] = s.recipient.Fingerprint
	}
	if err := writeSynced(health, record(start)); err != nil {
		health.Close()
		return nil, fmt.Errorf("cannot write the audit directory: %w", err)
	}
	go s.seal()
	go s.disk(health)
	return s, nil
}

// privateDirectory creates dir 0700 when missing and otherwise requires a
// directory of this user's with no group or other access.
func privateDirectory(dir string) error {
	if dir == "" || !filepath.IsAbs(dir) {
		return errors.New("the audit directory must be an absolute path")
	}
	if err := os.Mkdir(dir, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return fmt.Errorf("cannot create the audit directory: %w", err)
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !info.IsDir() || !ok || int(st.Uid) != os.Getuid() || info.Mode().Perm()&0077 != 0 {
		return fmt.Errorf("the audit directory %s must be a directory owned by this user with no group or other access", dir)
	}
	return nil
}

// Record queues a copy of a committed event, or notes it as a gap when audit
// is failing or the queue is full. It never waits.
func (s *Sink) Record(r calls.AuditRecord) {
	s.mu.Lock()
	switch {
	case s.closing:
		s.noteDropped(r)
	case s.failed.Load():
		s.noteDropped(r)
	case len(r.Line) > auditenvelope.MaxRecordBytes, s.queued >= s.cfg.MaxQueueRecords, s.queuedBytes+len(r.Line) > s.cfg.MaxQueueBytes:
		s.noteDropped(r)
		s.fail("queue full")
	default:
		r.Line = append([]byte(nil), r.Line...)
		s.in = append(s.in, r)
		s.queued++
		s.queuedBytes += len(r.Line)
	}
	s.mu.Unlock()
	wake(s.sealWake)
}

// Admit refuses new calls while audit is failing.
func (s *Sink) Admit() error {
	if s.failed.Load() {
		return calls.ErrAuditUnavailable
	}
	return nil
}

// noteDropped records a gap for r's call; the caller holds s.mu.
func (s *Sink) noteDropped(r calls.AuditRecord) {
	s.stats.dropped.Add(1)
	g := s.dropped[r.CallID]
	if g == nil {
		if len(s.dropped) >= s.cfg.MaxCalls {
			s.untracked++
			s.stats.untracked.Add(1)
			return
		}
		g = &gap{}
		s.dropped[r.CallID] = g
	}
	g.add(r.Sequence, r.Sequence)
	if r.Type == "CALL_ENDED" {
		g.ended = true
	}
}

// fail closes admission. The caller holds s.mu; the stages log the reason.
func (s *Sink) fail(reason string) {
	s.generation.Add(1)
	if !s.failed.Swap(true) {
		s.stats.failures.Add(1)
		s.reasons = append(s.reasons, reason)
	}
}

func wake(c chan struct{}) {
	select {
	case c <- struct{}{}:
	default:
	}
}

// Stats returns the payload-free counters.
func (s *Sink) Stats() Stats {
	return Stats{Records: s.stats.records.Load(), Dropped: s.stats.dropped.Load(), Abandoned: s.stats.abandoned.Load(), Gaps: s.stats.gaps.Load(), Failures: s.stats.failures.Load(), Untracked: s.stats.untracked.Load()}
}

// Close finishes every open segment that can be finished, writes a stop
// record and stops the stages, or gives up after timeout. Call it after the
// engine has stopped recording.
func (s *Sink) Close(timeout time.Duration) error {
	s.mu.Lock()
	already := s.closing
	s.closing = true
	s.mu.Unlock()
	if already {
		return nil
	}
	wake(s.sealWake)
	select {
	case <-s.diskDone:
		return nil
	case <-time.After(timeout):
		return errors.New("private audit did not finish before shutdown; queued events were lost")
	}
}

func record(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err) // only maps of plain values are recorded
	}
	return append(b, '\n')
}

func writeSynced(f file, data []byte) error {
	n, err := f.Write(data)
	if err == nil && n != len(data) {
		err = io.ErrShortWrite
	}
	if err == nil {
		err = f.Sync()
	}
	return err
}

// callState is the sealing stage's view of one call.
type callState struct {
	id     string
	seg    uint64
	open   bool
	sealer *auditenvelope.Sealer
	// records and size count the open segment's contents.
	records uint64
	size    int64
	gap     *gap
	ended   bool
	used    uint64
}

// sealer is the sealing stage's state. Every operation it queues, except a
// segment's closing, reserves its share of the queue bound under s.mu as it
// is made, so concurrent Record calls and the stage never overrun the bound
// together. Closings are bounded instead by the open-segment limit: each
// open segment has at most one, and each is a small final frame or none.
type sealer struct {
	s       *Sink
	calls   map[string]*callState
	pending map[string]bool // calls with a gap to report or an end to finish; all in calls
	open    int
	tick    uint64
	// serial numbers every segment after a call's first. It only grows, so
	// no file name is ever used twice in a process, even after a call's
	// state was evicted or its end was lost.
	serial uint64
	ops    []op
	// credit is the queue share of the record being turned into operations,
	// spent by its first operation and released if unspent.
	credit, creditBytes int
	lastTry             time.Time
	recoveredGen        uint64
}

// finalSlack bounds a final frame: a frame header, tag and small trailer.
const finalSlack = 128

func (s *Sink) seal() {
	defer close(s.sealDone)
	st := &sealer{s: s, calls: map[string]*callState{}, pending: map[string]bool{}}
	timer := time.NewTicker(s.cfg.RetryInterval)
	defer timer.Stop()
	for {
		select {
		case <-s.sealWake:
		case <-timer.C:
		}
		s.mu.Lock()
		batch := s.in
		s.in = nil
		dropped := s.dropped
		s.dropped = map[string]*gap{}
		losses := s.losses
		s.losses = nil
		reasons := s.reasons
		s.reasons = nil
		closing := s.closing
		s.mu.Unlock()
		for _, reason := range reasons {
			fmt.Fprintf(s.cfg.Log, "5xb: private audit cannot write (%s): new dials and invitations are refused until audit writes succeed; calls in progress continue\n", reason)
		}
		for id, g := range dropped {
			st.noteGap(st.call(id, false), g.from, g.to, g.ended)
		}
		for _, l := range losses {
			c := st.call(l.call, false)
			if l.to != 0 || l.ended {
				st.noteGap(c, l.from, l.to, l.ended)
			}
			if l.abandoned && c.open && c.seg == l.seg {
				c.open, c.sealer = false, nil
				st.open--
				c.seg = st.next()
			}
		}
		failed := s.failed.Load()
		for _, r := range batch {
			st.credit, st.creditBytes = 1, len(r.Line)
			st.record(r, failed)
			st.release()
		}
		gen := s.generation.Load()
		switch {
		case closing:
		case !failed:
			st.flushGaps()
		case s.probed.Load() == gen:
			// The disk passed a probe since the latest failure: write the
			// gaps, then a recovery record; admission reopens once both
			// are synced with no newer failure.
			if st.recoveredGen != gen && st.flushGaps() && st.recover(gen) {
				st.recoveredGen = gen
			}
		case s.cfg.now().Sub(st.lastTry) >= s.cfg.RetryInterval:
			st.lastTry = s.cfg.now()
			st.probe(gen)
		}
		if closing {
			st.finish(failed)
		}
		st.publish()
		s.calls.Store(int64(len(st.calls)))
		s.openSegments.Store(int64(st.open))
		if closing {
			return
		}
	}
}

// publish hands the queued operations to the disk stage.
func (st *sealer) publish() {
	st.s.mu.Lock()
	st.s.out = append(st.s.out, st.ops...)
	st.s.mu.Unlock()
	st.ops = nil
	wake(st.s.diskWake)
}

func (st *sealer) next() uint64 {
	st.serial++
	return st.serial
}

// call returns id's state, making it. A call's first segment is numbered 0
// only when its state starts at its first event; otherwise it takes the next
// serial. When the state is full, the least recently used call without an
// open segment is evicted (MaxOpenSegments < MaxCalls, so there is one); an
// unwritten gap of its is counted as untracked.
func (st *sealer) call(id string, first bool) *callState {
	st.tick++
	if c := st.calls[id]; c != nil {
		c.used = st.tick
		return c
	}
	if len(st.calls) >= st.s.cfg.MaxCalls {
		var lru *callState
		for _, c := range st.calls {
			if !c.open && (lru == nil || c.used < lru.used) {
				lru = c
			}
		}
		if lru != nil {
			if lru.gap != nil {
				st.s.mu.Lock()
				st.s.untracked++
				st.s.mu.Unlock()
				st.s.stats.untracked.Add(1)
			}
			st.retire(lru)
		}
	}
	c := &callState{id: id, used: st.tick}
	if !first {
		c.seg = st.next()
	}
	st.calls[id] = c
	return c
}

func (st *sealer) noteGap(c *callState, from, to uint64, ended bool) {
	if to != 0 {
		if c.gap == nil {
			c.gap = &gap{}
		}
		c.gap.add(from, to)
	}
	c.ended = c.ended || ended
	st.pending[c.id] = true
}

// reserve takes n bytes and one item of the queue bound, spending the
// current record's credit first.
func (st *sealer) reserve(n int) bool {
	s := st.s
	s.mu.Lock()
	defer s.mu.Unlock()
	if st.credit > 0 {
		extra := n - st.creditBytes
		if extra > 0 && s.queuedBytes+extra > s.cfg.MaxQueueBytes {
			return false
		}
		s.queuedBytes += extra
		st.credit, st.creditBytes = 0, 0
		return true
	}
	if s.queued >= s.cfg.MaxQueueRecords || s.queuedBytes+n > s.cfg.MaxQueueBytes {
		return false
	}
	s.queued++
	s.queuedBytes += n
	return true
}

// release returns an unspent record credit.
func (st *sealer) release() {
	if st.credit == 0 {
		return
	}
	st.s.mu.Lock()
	st.s.queued--
	st.s.queuedBytes -= st.creditBytes
	st.s.mu.Unlock()
	st.credit, st.creditBytes = 0, 0
}

// push queues an operation; reserved ones hold a share of the bound.
func (st *sealer) push(o op, reserved bool) {
	o.reserved = reserved
	st.ops = append(st.ops, o)
}

// record turns one committed event into file operations, or a gap.
func (st *sealer) record(r calls.AuditRecord, failed bool) {
	c := st.call(r.CallID, r.Sequence == 1 && r.Type == "CALL_CREATED")
	end := r.Type == "CALL_ENDED"
	if failed {
		st.s.stats.dropped.Add(1)
		st.noteGap(c, r.Sequence, r.Sequence, end)
		return
	}
	if !st.write(c, r.Line, r.Sequence, end) {
		st.s.stats.dropped.Add(1)
		st.noteGap(c, r.Sequence, r.Sequence, end)
		st.s.mu.Lock()
		st.s.fail("queue full")
		st.s.mu.Unlock()
		return
	}
	if end {
		st.retire(c)
	}
}

// write appends one line to c's current segment, opening or rolling it as
// needed, with any pending gap first. With end, the same operation finishes
// the segment, so a call's last event needs no separate closing. It reports
// false when the queue has no room; what it already queued stays valid.
func (st *sealer) write(c *callState, line []byte, seq uint64, end bool) bool {
	if c.open && (c.records >= st.s.cfg.MaxSegmentRecords || c.size+int64(len(line)) > st.s.cfg.MaxSegmentBytes) && !st.closeWaiting(c, "rollover") {
		return false
	}
	if !c.open && !st.openSegment(c) {
		return false
	}
	if c.gap != nil {
		g := c.gap
		gapLine := record(map[string]any{"type": "AUDIT_GAP", "callId": c.id, "fromSequence": g.from, "toSequence": g.to, "committedAt": st.s.cfg.now().UTC()})
		if !st.appendLine(c, gapLine, 0, *g, end && line == nil) {
			return false
		}
		c.gap = nil
		st.s.stats.gaps.Add(1)
	}
	return line == nil || st.appendLine(c, line, seq, gap{}, end)
}

func (st *sealer) appendLine(c *callState, line []byte, seq uint64, reported gap, end bool) bool {
	need := len(line)
	if c.sealer != nil {
		need += 5 + 16
		if end {
			need += finalSlack
		}
	}
	// Room first: a counter is spent only for a frame that will be queued.
	if !st.reserve(need) {
		return false
	}
	data := line
	if c.sealer != nil {
		frame, err := c.sealer.Seal(line)
		if err != nil {
			st.unreserve(need)
			return false
		}
		data = frame
		if end {
			final, err := c.sealer.Final("call_ended")
			if err == nil {
				data = append(data, final...)
			}
		}
	}
	st.push(op{kind: opAppend, call: c.id, seg: c.seg, name: st.name(c), data: data, first: seq, last: seq, gap: reported, close: end, retire: end, size: need}, true)
	c.records++
	c.size += int64(len(data))
	if end {
		c.open, c.sealer = false, nil
		st.open-- // the call retires; it needs no next segment
	}
	return true
}

// unreserve returns a reservation that made no operation.
func (st *sealer) unreserve(n int) {
	st.s.mu.Lock()
	st.s.queued--
	st.s.queuedBytes -= n
	st.s.mu.Unlock()
}

func (st *sealer) name(c *callState) string {
	if st.s.recipient != nil {
		return "audit-" + c.id + "-" + strconv.FormatUint(c.seg, 10) + ".vsa"
	}
	if c.seg == 0 {
		return "call-" + c.id + ".jsonl"
	}
	return "call-" + c.id + "-" + strconv.FormatUint(c.seg, 10) + ".jsonl"
}

// openSegment starts c's segment, finishing the least recently used open
// segment first when too many are open. It fails when that closing has no
// room: while the disk is stalled, new segments are refused rather than
// closings piling up.
func (st *sealer) openSegment(c *callState) bool {
	if st.open >= st.s.cfg.MaxOpenSegments {
		var lru *callState
		for _, o := range st.calls {
			if o.open && o != c && (lru == nil || o.used < lru.used) {
				lru = o
			}
		}
		if lru == nil || !st.closeWaiting(lru, "idle") {
			return false
		}
	}
	var prefix []byte
	var sealer *auditenvelope.Sealer
	if st.s.recipient != nil {
		var err error
		if sealer, prefix, err = auditenvelope.NewSegment(st.s.recipient, c.id, c.seg, st.s.cfg.now()); err != nil {
			return false
		}
	}
	if !st.reserve(len(prefix)) {
		return false
	}
	c.open, c.sealer, c.records, c.size = true, sealer, 0, int64(len(prefix))
	st.open++
	st.push(op{kind: opOpen, call: c.id, seg: c.seg, name: st.name(c), data: prefix, size: len(prefix)}, true)
	return true
}

// closeSegment finishes c's open segment, if any. Closings have their own
// lane instead of a queue reservation: at most MaxOpenSegments are queued,
// each at most a finalSlack-byte final frame. It reports false, changing
// nothing, when the lane is full.
func (st *sealer) closeSegment(c *callState, reason string, retire bool) bool {
	if !c.open {
		return true
	}
	if st.s.finishing.Load() >= int64(st.s.cfg.MaxOpenSegments) {
		return false
	}
	var data []byte
	if c.sealer != nil {
		if frame, err := c.sealer.Final(reason); err == nil {
			data = frame
		}
	}
	st.push(op{kind: opClose, call: c.id, seg: c.seg, name: st.name(c), data: data, retire: retire, ends: true}, false)
	st.s.finishing.Add(1)
	c.open, c.sealer = false, nil
	st.open--
	if !retire {
		c.seg = st.next()
	}
	return true
}

// laneWait bounds how long the sealing stage waits for the disk stage to
// make room in the closing lane. A working disk makes it in milliseconds; a
// stalled one means the event becomes a gap instead.
const laneWait = 100 * time.Millisecond

// closeWaiting closes c's segment, first handing the queued operations to
// the disk stage and waiting up to laneWait when the closing lane is full.
func (st *sealer) closeWaiting(c *callState, reason string) bool {
	if st.closeSegment(c, reason, false) {
		return true
	}
	st.publish()
	deadline := time.NewTimer(laneWait)
	defer deadline.Stop()
	for {
		select {
		case <-st.s.laneWake:
			if st.closeSegment(c, reason, false) {
				return true
			}
		case <-deadline.C:
			return st.closeSegment(c, reason, false)
		}
	}
}

// retire forgets an ended or evicted call. If the disk later reports that
// its end was lost, the loss brings it back, ended, under a new segment.
func (st *sealer) retire(c *callState) {
	delete(st.calls, c.id)
	delete(st.pending, c.id)
}

// flushGaps writes the pending gaps and finishes ended calls whose end was
// dropped or lost. It reports whether all were queued.
func (st *sealer) flushGaps() bool {
	for id := range st.pending {
		c := st.calls[id]
		if c == nil {
			delete(st.pending, id)
			continue
		}
		if c.gap != nil && !st.write(c, nil, 0, c.ended) {
			return false // no room yet; try again next round
		}
		if c.ended {
			if !st.closeSegment(c, "call_ended", true) {
				return false
			}
			st.retire(c)
			continue
		}
		delete(st.pending, id)
	}
	return true
}

// probe asks the disk stage to create, write, sync and remove a file as the
// call files are, and sync the directory.
func (st *sealer) probe(gen uint64) {
	if st.reserve(0) {
		st.push(op{kind: opProbe, generation: gen}, true)
	}
}

// recover queues the recovery record. It follows the gap records just
// queued, so it is synced only after them.
func (st *sealer) recover(gen uint64) bool {
	st.s.mu.Lock()
	untracked := st.s.untracked
	st.s.mu.Unlock()
	data := record(map[string]any{"type": "AUDIT_RECOVERED", "at": st.s.cfg.now().UTC(), "gapRecords": st.s.stats.gaps.Load(), "untrackedDrops": untracked, "dropped": st.s.stats.dropped.Load()})
	if !st.reserve(len(data)) {
		return false
	}
	st.push(op{kind: opHealth, data: data, generation: gen, size: len(data)}, true)
	return true
}

// finish closes every open segment at shutdown, except one whose call has a
// gap that cannot be written: it stays unfinished, so it is evidently
// incomplete rather than sealed as complete.
func (st *sealer) finish(failed bool) {
	unreported := 0
	ids := make([]string, 0, len(st.calls))
	for id := range st.calls {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		c := st.calls[id]
		if c.gap != nil && (failed || !st.write(c, nil, 0, false)) {
			unreported++
			continue
		}
		// The closing lane drains as the disk stage works; Close's timeout
		// bounds the wait if the disk never does.
		for !st.closeWaiting(c, "shutdown") {
		}
	}
	if unreported > 0 {
		fmt.Fprintf(st.s.cfg.Log, "5xb: private audit stopped with %d calls whose gaps are in no file; their last segments are left unfinished\n", unreported)
	}
}

// diskSegment is the disk stage's view of an open file.
type diskSegment struct {
	f         file
	path      string
	call      string
	seg       uint64
	prefix    int64 // the encrypted header's bytes
	size      int64 // bytes written
	synced    int64 // bytes known synced
	firstSeq  uint64
	written   uint64 // highest sequence written
	syncedSeq uint64 // highest sequence synced
	dirty     bool
	unsynced  uint64 // events written since the last sync
	lines     uint64 // events and gap lines written since the last sync
	durable   bool   // some event or gap line is synced
	// Gap lines written but not yet synced, and all of the segment's: an
	// abandoned segment's lost gap lines are reported again.
	unsyncedGap, allGap gap
}

func (s *Sink) disk(health file) {
	defer close(s.diskDone)
	files := map[string]*diskSegment{}
	dir := s.cfg.Directory
	for {
		select {
		case <-s.diskWake:
		case <-s.sealDone:
		}
		s.mu.Lock()
		batch := s.out
		s.out = nil
		closing := s.closing
		s.mu.Unlock()
		var losses []loss
		var healthOps []op
		var notices []string
		reserved, reservedBytes := 0, 0
		created, probed := false, false
		failNow := func(reason string) {
			s.mu.Lock()
			s.fail(reason)
			s.mu.Unlock()
		}
		abandon := func(name string, o *diskSegment, through uint64, reason string, ended bool) {
			delete(files, name)
			// Cut the segment back to what was last synced. A failed sync
			// may still leave the written bytes, so this also removes an
			// encrypted segment's final frame: the reader then refuses the
			// segment as incomplete. Plaintext keeps only whole lines.
			if err := o.f.Truncate(o.synced); err == nil {
				err = o.f.Sync()
			} else if s.recipient != nil {
				// Without the cut, a final frame may remain: rename the file
				// so it is not taken for a finished segment.
				if err := os.Rename(o.path, o.path+".abandoned"); err == nil {
					o.path += ".abandoned"
				} else {
					notices = append(notices, "an abandoned private audit segment could not be cut back or renamed and may read as complete: "+name)
				}
			} else {
				notices = append(notices, "a private audit file may end with an incomplete line: "+name)
			}
			_ = o.f.Close()
			if !o.durable {
				// Nothing in it reached the disk: remove the file this
				// process created, rather than leave an empty one per retry.
				_ = os.Remove(o.path)
			}
			s.stats.abandoned.Add(1)
			from, lost := max(o.syncedSeq+1, o.firstSeq), o.unsyncedGap
			if s.recipient != nil {
				// An unfinished encrypted segment is refused whole.
				from, lost = o.firstSeq, o.allGap
			}
			if through != 0 && from != 0 && through >= from {
				lost.add(from, through)
			}
			l := loss{call: o.call, seg: o.seg, abandoned: true, ended: ended}
			if lost.to != 0 {
				l.from, l.to = lost.from, lost.to
			}
			losses = append(losses, l)
			failNow(reason)
		}
		finished := int64(0)
		for _, o := range batch {
			if o.reserved {
				reserved++
				reservedBytes += o.size
			}
			if o.ends {
				finished++
			}
			path := filepath.Join(dir, o.name)
			switch o.kind {
			case opOpen:
				f, err := s.cfg.open(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL|os.O_APPEND, 0600)
				if err != nil {
					losses = append(losses, loss{call: o.call, seg: o.seg, abandoned: true})
					s.stats.abandoned.Add(1)
					failNow("create: " + category(err))
					continue
				}
				created = true
				seg := &diskSegment{f: f, path: path, call: o.call, seg: o.seg, prefix: int64(len(o.data))}
				files[o.name] = seg
				if len(o.data) > 0 {
					if err := writeAll(f, o.data); err != nil {
						abandon(o.name, seg, 0, "write: "+category(err), false)
						continue
					}
					seg.size, seg.dirty = int64(len(o.data)), true
				}
			case opAppend, opClose:
				seg := files[o.name]
				if seg == nil {
					// Its segment was abandoned: these sequences are gaps.
					lost := o.gap
					if o.last != 0 {
						lost.add(o.first, o.last)
					}
					if lost.to != 0 || o.retire {
						losses = append(losses, loss{call: o.call, seg: o.seg, from: lost.from, to: lost.to, ended: o.retire})
					}
					continue
				}
				if o.last != 0 && seg.firstSeq == 0 {
					seg.firstSeq = o.first
				}
				if o.gap.to != 0 {
					seg.unsyncedGap.add(o.gap.from, o.gap.to)
					seg.allGap.add(o.gap.from, o.gap.to)
				}
				if len(o.data) > 0 {
					if err := writeAll(seg.f, o.data); err != nil {
						abandon(o.name, seg, max(o.last, seg.written), "write: "+category(err), o.retire)
						continue
					}
					seg.size += int64(len(o.data))
					seg.dirty = true
					if o.kind == opAppend {
						seg.lines++
					}
					if o.last != 0 {
						seg.written = o.last
						seg.unsynced++
					}
				}
				if o.kind == opClose || o.close {
					if err := seg.f.Sync(); err != nil {
						abandon(o.name, seg, seg.written, "sync: "+category(err), o.retire)
						continue
					}
					s.synced(seg)
					if err := seg.f.Close(); err != nil {
						notices = append(notices, "a private audit file close failed after sync: "+category(err))
					}
					delete(files, o.name)
				}
			case opProbe:
				if err := s.probe(dir, o.generation); err != nil {
					notices = append(notices, "private audit is still failing: "+category(err))
					continue
				}
				probed = true
			case opHealth:
				healthOps = append(healthOps, o)
			}
		}
		for name, seg := range files {
			if !seg.dirty {
				continue
			}
			if err := seg.f.Sync(); err != nil {
				abandon(name, seg, seg.written, "sync: "+category(err), false)
				continue
			}
			s.synced(seg)
		}
		if created {
			if err := syncDirectory(dir); err != nil {
				failNow("sync: " + category(err))
			}
		}
		for _, o := range healthOps {
			if err := writeSynced(health, o.data); err != nil {
				failNow("health: " + category(err))
				continue
			}
			s.mu.Lock()
			recovered := s.generation.Load() == o.generation && s.failed.Swap(false)
			s.mu.Unlock()
			if recovered {
				notices = append(notices, "private audit writes again; new calls are admitted")
			}
		}
		if finished > 0 {
			s.finishing.Add(-finished)
			wake(s.laneWake)
		}
		s.mu.Lock()
		s.queued -= reserved
		s.queuedBytes -= reservedBytes
		s.losses = append(s.losses, losses...)
		s.mu.Unlock()
		// Logging happens with no lock held: a blocked log stalls only
		// this stage, never Record or the engine.
		for _, n := range notices {
			fmt.Fprintln(s.cfg.Log, "5xb: "+n)
		}
		if len(losses) > 0 || probed {
			wake(s.sealWake)
		}
		if closing && len(batch) == 0 && isClosed(s.sealDone) {
			s.stop(health, files)
			return
		}
	}
}

// probe proves the directory takes new files: it creates, writes and syncs
// a file exactly as call files are opened, removes it and syncs the
// directory. Success is recorded for the failure generation it answers.
func (s *Sink) probe(dir string, generation uint64) error {
	path := filepath.Join(dir, ".audit-probe-"+strconv.FormatUint(generation, 10))
	_ = os.Remove(path) // a probe left by an interrupted attempt
	f, err := s.cfg.open(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL|os.O_APPEND, 0600)
	if err != nil {
		return err
	}
	err = writeSynced(f, []byte("probe\n"))
	err = errors.Join(err, f.Close(), os.Remove(path))
	if err == nil {
		err = syncDirectory(dir)
	}
	if err == nil {
		s.probed.Store(generation)
	}
	return err
}

// synced records that everything written to seg is on disk.
func (s *Sink) synced(seg *diskSegment) {
	s.stats.records.Add(seg.unsynced)
	seg.durable = seg.durable || seg.lines > 0
	seg.synced, seg.syncedSeq, seg.dirty, seg.unsynced, seg.lines, seg.unsyncedGap = seg.size, seg.written, false, 0, 0, gap{}
}

// stop closes files left open, unfinished, and writes the stop record.
func (s *Sink) stop(health file, files map[string]*diskSegment) {
	for _, seg := range files {
		_ = seg.f.Close()
	}
	st := s.Stats()
	data := record(map[string]any{"type": "AUDIT_STOPPED", "at": s.cfg.now().UTC(), "failing": s.failed.Load(), "unfinishedSegments": len(files), "records": st.Records, "dropped": st.Dropped, "gaps": st.Gaps, "abandoned": st.Abandoned})
	if err := writeSynced(health, data); err != nil {
		fmt.Fprintf(s.cfg.Log, "5xb: private audit stop record failed: %s\n", category(err))
	}
	_ = health.Close()
	fmt.Fprintf(s.cfg.Log, "5xb: private audit wrote %d events; %d noted as gaps, %d gap records, %d segments abandoned\n", st.Records, st.Dropped, st.Gaps, st.Abandoned)
}

func isClosed(c chan struct{}) bool {
	select {
	case <-c:
		return true
	default:
		return false
	}
}

func writeAll(f file, data []byte) error {
	n, err := f.Write(data)
	if err == nil && n != len(data) {
		err = io.ErrShortWrite
	}
	return err
}

func syncDirectory(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	err = d.Sync()
	return errors.Join(err, d.Close())
}

// category names an error without its path, which holds a call ID.
func category(err error) string {
	var pe *os.PathError
	if errors.As(err, &pe) {
		return pe.Err.Error()
	}
	return err.Error()
}
