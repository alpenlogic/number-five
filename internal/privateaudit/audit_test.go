//go:build production && privateaudit

package privateaudit

import (
	"bytes"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alpenlogic/number-five/internal/auditenvelope"
	"github.com/alpenlogic/number-five/internal/calls"
)

var (
	keyOnce sync.Once
	testKey *rsa.PrivateKey
)

func key(t *testing.T) *rsa.PrivateKey {
	t.Helper()
	keyOnce.Do(func() {
		k, err := rsa.GenerateKey(rand.Reader, 2048)
		if err != nil {
			panic(err)
		}
		testKey = k
	})
	return testKey
}

func publicPEM(t *testing.T) []byte {
	der, err := x509.MarshalPKIXPublicKey(&key(t).PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der})
}

func directory(t *testing.T) string {
	dir := filepath.Join(t.TempDir(), "audit")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	return dir
}

// line is an encoded event as the engine commits it.
func line(call string, seq uint64, typ, message string) []byte {
	b, _ := json.Marshal(map[string]any{"type": typ, "callId": call, "sequence": seq, "message": message, "committedAt": time.Now().UTC()})
	return append(b, '\n')
}

func rec(call string, seq uint64, typ, message string) calls.AuditRecord {
	return calls.AuditRecord{CallID: call, Sequence: seq, Type: typ, Line: line(call, seq, typ, message)}
}

func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func open(t *testing.T, cfg Config) *Sink {
	t.Helper()
	if cfg.RetryInterval == 0 {
		cfg.RetryInterval = 20 * time.Millisecond
	}
	s, err := Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func closeSink(t *testing.T, s *Sink) {
	t.Helper()
	if err := s.Close(5 * time.Second); err != nil {
		t.Fatal(err)
	}
}

// events returns the decoded lines of a plaintext file.
func events(t *testing.T, path string) []map[string]any {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(data) > 0 && data[len(data)-1] != '\n' {
		t.Fatalf("%s ends with a partial line", filepath.Base(path))
	}
	var out []map[string]any
	for _, l := range bytes.SplitAfter(data, []byte("\n")) {
		if len(l) == 0 {
			continue
		}
		var v map[string]any
		if err := json.Unmarshal(l, &v); err != nil {
			t.Fatalf("%s: %v in %q", filepath.Base(path), err, l)
		}
		out = append(out, v)
	}
	return out
}

func decrypt(t *testing.T, path string) ([]map[string]any, auditenvelope.Segment, error) {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var out []map[string]any
	seg, err := auditenvelope.Read(f, key(t), func(b []byte) error {
		var v map[string]any
		if err := json.Unmarshal(b, &v); err != nil {
			return err
		}
		out = append(out, v)
		return nil
	})
	return out, seg, err
}

func types(events []map[string]any) string {
	var t []string
	for _, e := range events {
		t = append(t, fmt.Sprint(e["type"]))
	}
	return strings.Join(t, ",")
}

func health(t *testing.T, dir string) []map[string]any {
	return events(t, filepath.Join(dir, healthFile))
}

func TestPlaintextAuditWritesViewerJournals(t *testing.T) {
	dir := directory(t)
	s := open(t, Config{Mode: "plaintext", Directory: dir})
	want := [][]byte{}
	for i, typ := range []string{"CALL_CREATED", "PARTICIPANT_JOINED", "MESSAGE", "CALL_ENDED"} {
		r := rec("call1", uint64(i+1), typ, "hello")
		want = append(want, r.Line)
		s.Record(r)
	}
	s.Record(rec("call2", 1, "CALL_CREATED", ""))
	eventually(t, "call1 retired", func() bool { return s.calls.Load() == 1 })
	closeSink(t, s)
	got, err := os.ReadFile(filepath.Join(dir, "call-call1.jsonl"))
	if err != nil || !bytes.Equal(got, bytes.Join(want, nil)) {
		t.Fatalf("journal %q, %v", got, err)
	}
	for _, name := range []string{"call-call1.jsonl", "call-call2.jsonl", healthFile} {
		if info, err := os.Stat(filepath.Join(dir, name)); err != nil || info.Mode().Perm() != 0600 {
			t.Fatalf("%s: %v, %v", name, info, err)
		}
	}
	if h := types(health(t, dir)); h != "AUDIT_STARTED,AUDIT_STOPPED" {
		t.Fatalf("health %s", h)
	}
	if st := s.Stats(); st.Records != 5 || st.Dropped != 0 || st.Failures != 0 {
		t.Fatalf("stats %+v", st)
	}
	if s.Admit() != nil {
		t.Fatal("a healthy audit refused admission")
	}
}

func TestEncryptedAuditKeepsNoPlaintext(t *testing.T) {
	dir := directory(t)
	s := open(t, Config{Mode: "encrypted", Directory: dir, Recipient: publicPEM(t), MaxSegmentRecords: 3})
	s.Record(rec("call1", 1, "CALL_CREATED", ""))
	for i := 2; i <= 5; i++ {
		s.Record(rec("call1", uint64(i), "MESSAGE", "plaintext marker"))
	}
	s.Record(rec("call1", 6, "CALL_ENDED", ""))
	closeSink(t, s)
	entries, _ := os.ReadDir(dir)
	var all []map[string]any
	var names []string
	for _, e := range entries {
		data, _ := os.ReadFile(filepath.Join(dir, e.Name()))
		if bytes.Contains(data, []byte("plaintext marker")) || bytes.Contains(data, []byte("MESSAGE")) {
			t.Fatalf("%s holds plaintext", e.Name())
		}
		if strings.HasSuffix(e.Name(), ".vsa") {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	if strings.Join(names, " ") != "audit-call1-0.vsa audit-call1-1.vsa" {
		t.Fatalf("segments %v", names)
	}
	reasons := []string{}
	for _, name := range names {
		got, seg, err := decrypt(t, filepath.Join(dir, name))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		all = append(all, got...)
		reasons = append(reasons, seg.Reason)
	}
	if len(all) != 6 || all[5]["type"] != "CALL_ENDED" || strings.Join(reasons, ",") != "rollover,call_ended" {
		t.Fatalf("decrypted %s, reasons %v", types(all), reasons)
	}
	h := health(t, dir)
	if h[0]["recipient"] == nil || h[0]["mode"] != "encrypted" {
		t.Fatalf("start record %v", h[0])
	}
}

func TestStartupRefusals(t *testing.T) {
	dir := directory(t)
	private := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key(t))})
	open := filepath.Join(t.TempDir(), "open")
	os.Mkdir(open, 0755)
	link := filepath.Join(t.TempDir(), "link")
	os.Symlink(dir, link)
	notDir := filepath.Join(t.TempDir(), "file")
	os.WriteFile(notDir, nil, 0600)
	for name, cfg := range map[string]Config{
		"plaintext with a key":        {Mode: "plaintext", Directory: dir, Recipient: publicPEM(t)},
		"encrypted without a key":     {Mode: "encrypted", Directory: dir},
		"encrypted with private key":  {Mode: "encrypted", Directory: dir, Recipient: private},
		"unknown mode":                {Mode: "verbose", Directory: dir},
		"relative directory":          {Mode: "plaintext", Directory: "audit"},
		"directory open to others":    {Mode: "plaintext", Directory: open},
		"directory behind a symlink":  {Mode: "plaintext", Directory: link},
		"directory that is not a dir": {Mode: "plaintext", Directory: notDir},
	} {
		if s, err := Open(cfg); err == nil {
			s.Close(time.Second)
			t.Errorf("%s: opened", name)
		}
	}
	// A missing directory is created private.
	fresh := filepath.Join(t.TempDir(), "new")
	s, err := Open(Config{Mode: "plaintext", Directory: fresh})
	if err != nil {
		t.Fatal(err)
	}
	closeSink(t, s)
	if info, err := os.Stat(fresh); err != nil || info.Mode().Perm() != 0700 {
		t.Fatalf("created %v, %v", info, err)
	}
}

// faults wraps call files to fail writes and syncs on demand.
type faults struct {
	writeFail, syncFail atomic.Int32 // failures still to inject
	short               atomic.Bool  // write half the data before failing
	block               chan struct{}
	// While held, health file writes wait, and with them the recovery
	// record that reopens admission. On a fast disk recovery can otherwise
	// come and go between two looks at Admit.
	held    atomic.Bool
	release chan struct{}
}

// holdRecovery holds health writes until releaseRecovery.
func (f *faults) holdRecovery() {
	f.release = make(chan struct{})
	f.held.Store(true)
}

func (f *faults) releaseRecovery() {
	f.held.Store(false)
	close(f.release)
}

type heldFile struct {
	*os.File
	f *faults
}

func (h *heldFile) Write(p []byte) (int, error) {
	if h.f.held.Load() {
		<-h.f.release
	}
	return h.File.Write(p)
}

type faultFile struct {
	*os.File
	f *faults
}

func (ff *faultFile) Write(p []byte) (int, error) {
	if ff.f.block != nil {
		<-ff.f.block
	}
	if ff.f.writeFail.Add(-1) >= 0 {
		if ff.f.short.Load() && len(p) > 1 {
			n, _ := ff.File.Write(p[:len(p)/2])
			return n, errors.New("injected short write")
		}
		return 0, errors.New("injected write failure")
	}
	return ff.File.Write(p)
}

func (ff *faultFile) Sync() error {
	if ff.f.syncFail.Add(-1) >= 0 {
		return errors.New("injected sync failure")
	}
	return ff.File.Sync()
}

func (f *faults) open(path string, flag int, perm os.FileMode) (file, error) {
	file, err := openFile(path, flag, perm)
	if err != nil {
		return file, err
	}
	if filepath.Base(path) == healthFile {
		return &heldFile{File: file.(*os.File), f: f}, nil
	}
	return &faultFile{File: file.(*os.File), f: f}, nil
}

func TestPartialPlaintextWriteRecoversAtACompleteLine(t *testing.T) {
	dir := directory(t)
	f := &faults{}
	s := open(t, Config{Mode: "plaintext", Directory: dir, open: f.open})
	s.Record(rec("call1", 1, "CALL_CREATED", ""))
	eventually(t, "first event synced", func() bool { return s.Stats().Records == 1 })
	f.short.Store(true)
	f.holdRecovery()
	f.writeFail.Store(1)
	s.Record(rec("call1", 2, "MESSAGE", "lost"))
	eventually(t, "admission closed", func() bool { return s.Admit() != nil })
	if !errors.Is(s.Admit(), calls.ErrAuditUnavailable) {
		t.Fatal("wrong refusal")
	}
	// Events during the failure become gaps; none is kept to retry.
	s.Record(rec("call1", 3, "MESSAGE", "during"))
	f.releaseRecovery()
	eventually(t, "recovered", func() bool { return s.Admit() == nil })
	s.Record(rec("call1", 4, "MESSAGE", "after"))
	s.Record(rec("call1", 5, "CALL_ENDED", ""))
	closeSink(t, s)
	// The failed segment was cut back to its last complete line.
	if got := types(events(t, filepath.Join(dir, "call-call1.jsonl"))); got != "CALL_CREATED" {
		t.Fatalf("abandoned segment holds %s", got)
	}
	// Gap records cover 2 through 3 exactly: one record, or two when the
	// lost event was reported before the next one arrived.
	next := events(t, filepath.Join(dir, "call-call1-1.jsonl"))
	gaps, want := 0, 2.0
	for _, e := range next {
		if e["type"] != "AUDIT_GAP" {
			break
		}
		if e["fromSequence"] != want || e["toSequence"].(float64) < want {
			t.Fatalf("next segment %v", next)
		}
		want = e["toSequence"].(float64) + 1
		gaps++
	}
	if want != 4 || types(next[gaps:]) != "MESSAGE,CALL_ENDED" {
		t.Fatalf("next segment %v", next)
	}
	h := health(t, dir)
	// The recovery record counts the gap records written before it.
	if r, _ := h[1]["gapRecords"].(float64); types(h) != "AUDIT_STARTED,AUDIT_RECOVERED,AUDIT_STOPPED" || r < 1 || r > float64(gaps) {
		t.Fatalf("health %v", h)
	}
	if st := s.Stats(); st.Abandoned != 1 || st.Failures != 1 || st.Gaps != uint64(gaps) {
		t.Fatalf("stats %+v", st)
	}
}

func TestEncryptedSyncFailureAbandonsTheSegment(t *testing.T) {
	dir := directory(t)
	f := &faults{}
	s := open(t, Config{Mode: "encrypted", Directory: dir, Recipient: publicPEM(t), open: f.open})
	s.Record(rec("call1", 1, "CALL_CREATED", ""))
	eventually(t, "first event synced", func() bool { return s.Stats().Records == 1 })
	f.holdRecovery()
	f.syncFail.Store(1)
	s.Record(rec("call1", 2, "MESSAGE", "unsynced"))
	eventually(t, "admission closed", func() bool { return s.Admit() != nil })
	f.releaseRecovery()
	eventually(t, "recovered", func() bool { return s.Admit() == nil })
	s.Record(rec("call1", 3, "CALL_ENDED", ""))
	closeSink(t, s)
	if got, _, err := decrypt(t, filepath.Join(dir, "audit-call1-0.vsa")); !errors.Is(err, auditenvelope.ErrIncomplete) || len(got) != 0 {
		t.Fatalf("abandoned segment: %v, %v", got, err)
	}
	// Its new segment, under a fresh key, reports the whole lost segment.
	got, seg, err := decrypt(t, filepath.Join(dir, "audit-call1-1.vsa"))
	if err != nil || types(got) != "AUDIT_GAP,CALL_ENDED" || got[0]["fromSequence"] != 1.0 || got[0]["toSequence"] != 2.0 || seg.Segment != 1 {
		t.Fatalf("next segment %v, %+v, %v", got, seg, err)
	}
}

func TestBlockedDiskCountsGapsAndRetiresEndedCalls(t *testing.T) {
	dir := directory(t)
	f := &faults{block: make(chan struct{})}
	s := open(t, Config{Mode: "encrypted", Directory: dir, Recipient: publicPEM(t), open: f.open, MaxQueueRecords: 8})
	// The disk stage is stuck on the first write; the queue fills, and
	// further events, including call2's end, become gaps.
	for i := 1; i <= 20; i++ {
		s.Record(rec("call1", uint64(i), "MESSAGE", "x"))
	}
	s.Record(rec("call2", 1, "CALL_CREATED", ""))
	s.Record(rec("call2", 2, "CALL_ENDED", ""))
	eventually(t, "admission closed", func() bool { return s.Admit() != nil })
	s.mu.Lock()
	queued := s.queued
	s.mu.Unlock()
	if queued > 8 {
		t.Fatalf("%d queued over the bound", queued)
	}
	close(f.block)
	eventually(t, "recovered", func() bool { return s.Admit() == nil })
	eventually(t, "call2 retired without its end", func() bool { return s.calls.Load() == 1 })
	s.Record(rec("call1", 21, "CALL_ENDED", ""))
	eventually(t, "call1 retired", func() bool { return s.calls.Load() == 0 })
	closeSink(t, s)
	// call2's state began with a gap, not its first event, so its segment
	// takes a serial number.
	call2, _ := filepath.Glob(filepath.Join(dir, "audit-call2-*.vsa"))
	if len(call2) != 1 {
		t.Fatalf("call2 segments %v", call2)
	}
	got, _, err := decrypt(t, call2[0])
	if err != nil || types(got) != "AUDIT_GAP" || got[0]["fromSequence"] != 1.0 || got[0]["toSequence"] != 2.0 {
		t.Fatalf("call2: %v, %v", got, err)
	}
	call1, _ := filepath.Glob(filepath.Join(dir, "audit-call1-*.vsa"))
	got = nil
	for _, path := range call1 {
		events, _, err := decrypt(t, path)
		if err != nil {
			t.Fatalf("%s: %v", filepath.Base(path), err)
		}
		got = append(got, events...)
	}
	seen := map[float64]bool{}
	var gaps int
	for _, e := range got {
		if e["type"] == "AUDIT_GAP" {
			gaps++
			for q := e["fromSequence"].(float64); q <= e["toSequence"].(float64); q++ {
				seen[q] = true
			}
		} else {
			seen[e["sequence"].(float64)] = true
		}
	}
	for q := 1.0; q <= 21; q++ {
		if !seen[q] {
			t.Fatalf("sequence %v is neither written nor in a gap: %s", q, types(got))
		}
	}
	if gaps == 0 {
		t.Fatal("no gap was recorded")
	}
}

func TestOpenSegmentsAreBounded(t *testing.T) {
	dir := directory(t)
	s := open(t, Config{Mode: "plaintext", Directory: dir, MaxOpenSegments: 2})
	for seq := uint64(1); seq <= 3; seq++ {
		for _, call := range []string{"a", "b", "c"} {
			s.Record(rec(call, seq, "MESSAGE", ""))
		}
	}
	eventually(t, "written", func() bool { return s.Stats().Records == 9 })
	if n := s.openSegments.Load(); n > 2 {
		t.Fatalf("%d segments open", n)
	}
	closeSink(t, s)
	total := 0
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "call-") {
			total += len(events(t, filepath.Join(dir, e.Name())))
		}
	}
	if total != 9 {
		t.Fatalf("%d events across segments", total)
	}
}

func TestShutdownFinishesSegments(t *testing.T) {
	dir := directory(t)
	s := open(t, Config{Mode: "encrypted", Directory: dir, Recipient: publicPEM(t)})
	s.Record(rec("call1", 1, "CALL_CREATED", ""))
	closeSink(t, s)
	if got, seg, err := decrypt(t, filepath.Join(dir, "audit-call1-0.vsa")); err != nil || len(got) != 1 || seg.Reason != "shutdown" {
		t.Fatalf("%v, %+v, %v", got, seg, err)
	}
	// Records after Close are dropped, not written.
	s.Record(rec("call1", 2, "MESSAGE", ""))
	if s.Stats().Dropped != 1 {
		t.Fatal("a record after Close was not dropped")
	}
	h := health(t, dir)
	if types(h) != "AUDIT_STARTED,AUDIT_STOPPED" {
		t.Fatalf("health %v", h)
	}
}

// Regressions from review of PR #67.

type blockingLog struct {
	entered, release chan struct{}
	once             sync.Once
}

func (l *blockingLog) Write(p []byte) (int, error) {
	if strings.Contains(string(p), "writes again") {
		l.once.Do(func() { close(l.entered) })
		<-l.release
	}
	return len(p), nil
}

func TestABlockedLogNeverBlocksRecord(t *testing.T) {
	log := &blockingLog{entered: make(chan struct{}), release: make(chan struct{})}
	s := open(t, Config{Mode: "plaintext", Directory: directory(t), Log: log})
	s.mu.Lock()
	s.fail("injected")
	s.mu.Unlock()
	wake(s.sealWake)
	select {
	case <-log.entered:
	case <-time.After(5 * time.Second):
		close(log.release)
		t.Fatal("recovery was not logged")
	}
	done := make(chan struct{})
	go func() { s.Record(rec("a", 1, "MESSAGE", "x")); close(done) }()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Error("Record blocked while the recovery notice was being logged")
	}
	close(log.release)
	<-done
	closeSink(t, s)
}

func TestRecoveryNeedsTheDirectoryToTakeNewFiles(t *testing.T) {
	cfg := Config{Mode: "plaintext", Directory: directory(t)}
	cfg.open = func(path string, flag int, perm os.FileMode) (file, error) {
		if filepath.Base(path) != healthFile {
			return nil, os.ErrPermission
		}
		return openFile(path, flag, perm)
	}
	s := open(t, cfg)
	defer closeSink(t, s)
	s.Record(rec("a", 1, "CALL_CREATED", ""))
	eventually(t, "the failed create", func() bool { return s.Stats().Failures > 0 })
	// The health file still writes, but no call file can be created.
	for deadline := time.Now().Add(300 * time.Millisecond); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
		if s.Admit() == nil {
			t.Fatal("admission reopened while no call file can be created")
		}
	}
}

func TestALostEndStillRetiresTheCall(t *testing.T) {
	f := &faults{}
	f.writeFail.Store(1)
	dir := directory(t)
	s := open(t, Config{Mode: "plaintext", Directory: dir, open: f.open})
	// Both events reach the sealing stage together, so the end is queued
	// before the first write fails.
	a, b := rec("ended", 1, "CALL_CREATED", ""), rec("ended", 2, "CALL_ENDED", "")
	s.mu.Lock()
	s.in = append(s.in, a, b)
	s.queued, s.queuedBytes = 2, len(a.Line)+len(b.Line)
	s.mu.Unlock()
	wake(s.sealWake)
	eventually(t, "the failure", func() bool { return s.Stats().Failures > 0 })
	eventually(t, "recovery", func() bool { return s.Admit() == nil })
	eventually(t, "the ended call retired", func() bool { return s.calls.Load() == 0 })
	closeSink(t, s)
	// The empty abandoned segment is removed; the gap is in a new segment.
	if _, err := os.Stat(filepath.Join(dir, "call-ended.jsonl")); !os.IsNotExist(err) {
		t.Fatalf("the empty abandoned segment remains: %v", err)
	}
	got := events(t, filepath.Join(dir, "call-ended-1.jsonl"))
	if types(got) != "AUDIT_GAP" || got[0]["fromSequence"] != 1.0 || got[0]["toSequence"] != 2.0 {
		t.Fatalf("recovery segment %v", got)
	}
}

func TestEvictedCallsNeverReuseAFileName(t *testing.T) {
	dir := directory(t)
	// Two calls of state and one open segment: c evicts a, whose segment
	// b's opening already finished.
	s := open(t, Config{Mode: "plaintext", Directory: dir, MaxCalls: 2, MaxOpenSegments: 1})
	s.Record(rec("a", 1, "CALL_CREATED", ""))
	eventually(t, "a", func() bool { return s.Stats().Records == 1 })
	s.Record(rec("b", 1, "CALL_CREATED", ""))
	eventually(t, "b", func() bool { return s.Stats().Records == 2 })
	s.Record(rec("c", 1, "CALL_CREATED", ""))
	eventually(t, "c", func() bool { return s.Stats().Records == 3 })
	s.Record(rec("a", 2, "MESSAGE", ""))
	eventually(t, "a again", func() bool { return s.Stats().Records == 4 })
	closeSink(t, s)
	if st := s.Stats(); st.Failures != 0 || st.Dropped != 0 {
		t.Fatalf("eviction lost events: %+v", st)
	}
	files, _ := filepath.Glob(filepath.Join(dir, "call-a*.jsonl"))
	if len(files) != 2 {
		t.Fatalf("a's segments %v", files)
	}
}

func TestPendingGapsStayWithinTheCallBound(t *testing.T) {
	s := &Sink{cfg: Config{MaxCalls: 2, MaxQueueRecords: 1, MaxQueueBytes: 1, MaxOpenSegments: 8, MaxSegmentBytes: 1 << 20, MaxSegmentRecords: 100, now: time.Now}}
	st := &sealer{s: s, calls: map[string]*callState{}, pending: map[string]bool{}}
	for i := 0; i < 100; i++ {
		st.noteGap(st.call(strconv.Itoa(i), false), 1, 2, true)
	}
	if len(st.pending) > 2 || len(st.calls) > 2 {
		t.Fatalf("%d pending and %d calls with MaxCalls 2", len(st.pending), len(st.calls))
	}
	// The evicted gaps had no room to be written, so they are counted.
	if s.Stats().Untracked != 98 {
		t.Fatalf("untracked %d", s.Stats().Untracked)
	}
}

func TestACallsLastEventIsOneOperation(t *testing.T) {
	r := rec("a", 2, "CALL_ENDED", "")
	s := &Sink{cfg: Config{MaxQueueRecords: 1, MaxQueueBytes: 4096, MaxSegmentBytes: 1 << 20, MaxSegmentRecords: 100}}
	s.queued, s.queuedBytes = 1, len(r.Line) // the record's own reservation
	c := &callState{id: "a", open: true}
	st := &sealer{s: s, calls: map[string]*callState{"a": c}, pending: map[string]bool{}, open: 1, credit: 1, creditBytes: len(r.Line)}
	st.record(r, false)
	if len(st.ops) != 1 || !st.ops[0].close || !st.ops[0].retire || s.queued != 1 {
		t.Fatalf("%d operations, queued %d", len(st.ops), s.queued)
	}
}

func TestConcurrentRecordsNeverExceedTheQueueBound(t *testing.T) {
	f := &faults{block: make(chan struct{})}
	s := open(t, Config{Mode: "encrypted", Directory: directory(t), Recipient: publicPEM(t), open: f.open, MaxQueueRecords: 16, MaxQueueBytes: 8 << 10})
	var wg sync.WaitGroup
	stop := make(chan struct{})
	var over atomic.Int64
	go func() {
		for {
			select {
			case <-stop:
				return
			default:
			}
			s.mu.Lock()
			if s.queued > 16 || s.queuedBytes > 8<<10 {
				over.Add(1)
			}
			s.mu.Unlock()
		}
	}()
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := 1; i <= 200; i++ {
				s.Record(rec("call"+strconv.Itoa(g), uint64(i), "MESSAGE", strings.Repeat("x", 200)))
			}
		}(g)
	}
	wg.Wait()
	close(stop)
	close(f.block)
	closeSink(t, s)
	if over.Load() != 0 {
		t.Fatalf("the queue bound was exceeded %d times", over.Load())
	}
}

func TestClosingsWaitingForTheDiskAreBounded(t *testing.T) {
	f := &faults{block: make(chan struct{})}
	s := open(t, Config{Mode: "plaintext", Directory: directory(t), open: f.open, MaxOpenSegments: 1, MaxQueueRecords: 64})
	for i := 0; i < 10; i++ {
		s.Record(rec("call"+strconv.Itoa(i), 1, "CALL_CREATED", ""))
		eventually(t, "the call consumed", func() bool { return s.calls.Load() == int64(i+1) })
	}
	s.mu.Lock()
	closings := 0
	for _, o := range s.out {
		if !o.reserved {
			closings++
		}
	}
	s.mu.Unlock()
	close(f.block)
	closeSink(t, s)
	if closings > 1 || s.finishing.Load() != 0 {
		t.Fatalf("%d closings waited with MaxOpenSegments 1; %d still counted", closings, s.finishing.Load())
	}
}

func TestAFailedFinalSyncLeavesTheSegmentIncomplete(t *testing.T) {
	dir := directory(t)
	f := &faults{}
	s := open(t, Config{Mode: "encrypted", Directory: dir, Recipient: publicPEM(t), open: f.open})
	s.Record(rec("finalsync", 1, "CALL_CREATED", ""))
	eventually(t, "the first event synced", func() bool { return s.Stats().Records == 1 })
	// The end and final frame are written, but their sync fails: the bytes
	// may still be on disk, so the segment must not read as complete.
	f.syncFail.Store(1)
	s.Record(rec("finalsync", 2, "CALL_ENDED", ""))
	eventually(t, "the failed sync", func() bool { return s.Stats().Abandoned > 0 })
	got, _, err := decrypt(t, filepath.Join(dir, "audit-finalsync-0.vsa"))
	if !errors.Is(err, auditenvelope.ErrIncomplete) || len(got) != 0 {
		t.Fatalf("the abandoned segment read %d records, err %v", len(got), err)
	}
	eventually(t, "recovery", func() bool { return s.Admit() == nil })
	eventually(t, "the ended call retired", func() bool { return s.calls.Load() == 0 })
	closeSink(t, s)
	next, _ := filepath.Glob(filepath.Join(dir, "audit-finalsync-*.vsa"))
	if len(next) != 2 {
		t.Fatalf("segments %v", next)
	}
	got, _, err = decrypt(t, next[1])
	if err != nil || types(got) != "AUDIT_GAP" || got[0]["fromSequence"] != 1.0 || got[0]["toSequence"] != 2.0 {
		t.Fatalf("the gap segment %v, %v", got, err)
	}
}
