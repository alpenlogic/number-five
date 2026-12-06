// Package calls owns ephemeral call state and ordering, with build-selected development tracing.
package calls

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/alpenlogic/number-five/internal/identity"
	"github.com/alpenlogic/number-five/internal/protocol"
)

var (
	ErrForbidden   = errors.New("forbidden")
	ErrNotFound    = errors.New("not_found")
	ErrConflict    = errors.New("conflict")
	ErrInvalid     = errors.New("invalid_request")
	ErrUnavailable = errors.New("unavailable")
	// ErrWriteUncertain is ErrUnavailable after a durable write began: the
	// record may have been stored, so a sender must not be told it was not.
	ErrWriteUncertain = fmt.Errorf("%w: the write may have been stored", ErrUnavailable)
	// ErrOverloaded refuses a new submission while recent retry receipts are
	// at capacity; nothing is committed, and the sender may try again.
	ErrOverloaded = errors.New("overloaded")
	// ErrCursorExpired reports a read from before the replay window: those
	// events were evicted from memory and are not read back from anywhere.
	ErrCursorExpired = errors.New("cursor_expired")
	// ErrBusy refuses a dial because the callee is on as many calls as its
	// active-call limit allows, like a busy signal.
	ErrBusy = errors.New("busy")
	// ErrNoInbox, from DepositDialMessage, says this switch keeps no notes:
	// the dial's message is reported unsupported, not failed.
	ErrNoInbox = errors.New("no_inbox")
	// ErrCallLimit refuses connecting a VN that is already on as many calls
	// as its own limit allows: a second dial, or answering another call.
	ErrCallLimit = errors.New("call_limit_reached")
	// ErrCallEnding refuses a remote callee's answer to a call that is
	// ending unanswered while its home is asked what became of the ring.
	ErrCallEnding = errors.New("call_ended")
	// ErrNumberLimit refuses enrolling a number beyond the license's cap.
	ErrNumberLimit = errors.New("number_limit_reached")
	// ErrTooLarge refuses an event whose encoding exceeds the whole window.
	ErrTooLarge = errors.New("too_large")
	// Multiparty refusals, each with its own machine-readable code.
	ErrInvalidInvitee         = errors.New("invalid_invitee")
	ErrNotEstablished         = errors.New("not_established")
	ErrAlreadyParticipant     = errors.New("already_participant")
	ErrPendingInvitation      = errors.New("pending_invitation")
	ErrInvitationLimit        = errors.New("invitation_limit")
	ErrInviteeInvitationLimit = errors.New("invitee_invitation_limit")
	ErrParticipantLimit       = errors.New("participant_limit")
	ErrInvitationClosed       = errors.New("invitation_closed")
	ErrNotBridger             = errors.New("not_bridger")
)

// CursorExpired is ErrCursorExpired with the earliest valid after-cursor.
type CursorExpired struct{ ResumeAfter uint64 }

func (e *CursorExpired) Error() string { return ErrCursorExpired.Error() }
func (e *CursorExpired) Unwrap() error { return ErrCursorExpired }

// TooLarge is ErrTooLarge with what was measured. Scope "message": Size is
// the message's stored size, escapes included, and Limit is maxMessageBytes.
// Scope "event": the whole encoded event, IDs and metadata included, cannot
// fit a very small replay window; Size is the event and Limit the window.
type TooLarge struct {
	Scope       string
	Size, Limit int
}

func (e *TooLarge) Error() string { return ErrTooLarge.Error() }
func (e *TooLarge) Unwrap() error { return ErrTooLarge }

// storedSize is a message's size as the switch stores and counts it: its
// JSON string encoding with escapes, without the surrounding quotes.
func storedSize(text string) int {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(text)
	return b.Len() - len(`""`+"\n")
}

// Defaults for the recent retry window; both are configurable.
const (
	DefaultReceiptTTL        = 5 * time.Minute
	DefaultMaxRecentReceipts = 200_000
	// A call rings for DefaultRingTimeout unless the dial asks for
	// MinRingTimeout to MaxRingTimeout, then ends with reason no_answer.
	DefaultRingTimeout = 30 * time.Second
	MinRingTimeout     = 5 * time.Second
	MaxRingTimeout     = 300 * time.Second
	// RemoteRingGrace is how long past the ring deadline a call to a remote
	// callee waits for its home's report before ending the ring itself: the
	// home times the ring (§11).
	RemoteRingGrace = 5 * time.Second
	// DefaultWindowBytes is a two-party call's replay window of encoded
	// events; MinWindowBytes keeps room for the call's own control events.
	DefaultWindowBytes = 64 << 10
	MinWindowBytes     = 1 << 10
	MaxWindowBytes     = 1 << 20
	// MaxMessagePercent caps a message's stored size (escapes included) at
	// this share of the window, so in windows of 32 KiB or more a maximal
	// message and a maximal reply both stay. vPhone calls are conversations,
	// not bulk transport.
	MaxMessagePercent = 40
	// Participant lease bounds: a connected participant that makes no request
	// on a call for this long is removed from it.
	DefaultParticipantLease = 10 * time.Minute
	MinParticipantLease     = time.Second
	// An ended call stays readable by its final participants until nobody
	// has accessed it for CallContextIdle (§11 Deterministic delivery item
	// 4); ended contexts share DefaultEndedContextBytes, idle-longest evicted
	// first. Each is charged its window plus endedContextOverhead.
	DefaultCallContextIdle   = 600 * time.Second
	DefaultEndedContextBytes = 64 << 20
	endedContextOverhead     = 1 << 10
	MaxParticipantLease      = 30 * time.Minute
	// Multiparty bounds: connected participants per call (configurable),
	// pending invitations per call and pending incoming invitations per VN
	// across calls, a ringing dial included.
	DefaultMaxParticipants       = 8
	MinParticipants              = 2
	MaxParticipantsLimit         = 32
	MaxPendingInvitationsPerCall = 8
	MaxPendingInvitationsPerVN   = 16
)

type Config struct {
	Directory string
	// BufferBytes is each call's replay window of encoded events, oldest
	// evicted first; zero selects DefaultWindowBytes.
	BufferBytes     int
	MaxMessageBytes int
	// Output mirrors committed public events in developer builds only.
	// Production ignores it; the display implementation is not compiled in.
	Output io.Writer
	// ObserveLifecycle receives payload-free committed transitions, including
	// restart/shutdown. It runs under the call lock and must not call the store.
	ObserveLifecycle func(LifecycleRecord)
	// Hints, when set, receives activity hints for event streams (§11).
	Hints Hints
	// MissedCall, when set, is told of each call that ended while it was
	// still ringing a callee homed on this switch, with the end's reason, so
	// a missed-call record can reach that callee's inbox. It runs on its own
	// goroutine for a local call; a trunk call's home retries a failed write
	// (RecordMissed).
	MissedCall func(caller, callee, callID, reason string) error
	// BusyCall, when set, is told of each dial refused because a callee homed
	// on this switch was busy, and returns the attempt ID it recorded ("" for
	// none). It runs outside the store's locks, before the refusal returns.
	BusyCall func(caller, callee string) string
	// DepositDialMessage, when set, stores a dial's message in a locally
	// homed callee's inbox as the caller's note and returns its inbox
	// sequence. It runs before the unanswered call's CALL_ENDED is committed
	// (under that call's lock) or before a busy refusal returns. Nil means
	// this switch keeps no notes: a dial's message is never held.
	DepositDialMessage func(caller, callee string, m protocol.DialMessage) (uint64, error)
	// AfterFunc schedules ring deadlines; nil means time.AfterFunc.
	AfterFunc func(time.Duration, func()) *time.Timer
	// Audit is a private switch's audit recorder. Only the production build
	// with the privateaudit tag accepts one; it receives every committed
	// event and gates new calls while it cannot write.
	Audit AuditRecorder
	// ReceiptTTL is how long a retry of an accepted message is acknowledged
	// rather than delivered again, counted from first acceptance.
	ReceiptTTL time.Duration
	// MaxRecentReceipts bounds unexpired receipts across the switch.
	MaxRecentReceipts int
	// ParticipantLease is how long a connected participant stays on a call
	// without making a request on it; zero selects DefaultParticipantLease.
	ParticipantLease time.Duration
	// CallContextIdle is how long a call's context lives with no participant
	// request and no parked read; a live call idle that long ends with reason
	// idle. Zero selects the larger of DefaultCallContextIdle and the
	// participant lease; less than the lease is invalid.
	CallContextIdle time.Duration
	// MaxEndedContextBytes bounds ended contexts kept for reading; zero
	// selects DefaultEndedContextBytes.
	MaxEndedContextBytes int
	// MaxParticipants bounds a call's connected participants; zero selects
	// DefaultMaxParticipants.
	MaxParticipants int
	// ActiveCallLimit returns a VN's provisioned active-call limit; nil means
	// no limit. A VN unknown to it (a fixed demonstration VN) gets the default.
	ActiveCallLimit func(context.Context, string) (int, error)
	// Accounting, when set, receives each call's metadata-only CDRs.
	// InstanceID is this process's opaque owner ID, captured by every call
	// it creates; SwitchID is the logical switch the records name.
	Accounting Accounting
	InstanceID string
	SwitchID   string
	// LicenseExpiresAt is a distributed build's license expiry: participants
	// are warned for the 15 days before it, and from it no new call is
	// admitted. Zero, in a developer build, means unlicensed: no warning.
	LicenseExpiresAt time.Time
	// RemoteDeparture, when set, is told (outside every lock) when a remote
	// callee of a call this store owns leaves, or the call ends before it
	// connected, so its home switch can release that subscriber's slot.
	RemoteDeparture func(RemoteDeparture)
	// EndRemoteRing, when set, is called outside every lock when a call this
	// store owns ends before its remote callee connected. It reports what the
	// callee's home did with the ring: its deposit, and ok if it settled the
	// ring unanswered. Without it, such a call ends at once.
	EndRemoteRing func(RemoteDeparture) (*protocol.MessageDeposit, bool)

	now func() time.Time // test clock
}

// LifecycleRecord is development timing metadata, separate from conversation
// transcripts. PersistedAt is sampled after fsync; EventTimestamp is the
// authoritative event's timestamp sampled before the append.
type LifecycleRecord struct {
	SchemaVersion     int       `json:"schemaVersion"`
	Action            string    `json:"action"`
	CallID            string    `json:"callId"`
	Sequence          uint64    `json:"sequence"`
	VN                string    `json:"vn"`
	Caller            string    `json:"caller"`
	Callee            string    `json:"callee"`
	EventTimestamp    time.Time `json:"eventTimestamp"`
	PersistedAt       time.Time `json:"persistedAt"`
	PersistDurationMs float64   `json:"persistDurationMs"`
	Reason            string    `json:"reason,omitempty"`
}
type Store struct {
	mu    sync.Mutex
	calls map[string]*call
	// ended holds ended calls still readable by their final participants,
	// and endedBytes their charge, under mu (§11 Deterministic delivery 4).
	ended      map[string]*call
	endedBytes int
	cfg        Config
	closed     bool
	changed    chan struct{}
	receipts   atomic.Int64             // unexpired receipts across calls
	active     map[string]int           // calls each VN is connected to, under mu
	pending    map[string]map[*call]int // each VN's unsettled invitations by call, under mu
	// remotePending holds local subscribers' invitations to calls owned by
	// another switch, by trunk key, under mu.
	remotePending map[string]map[string]bool
	// trunkPeers are the switch IDs whose VNs are remote, set by the trunk.
	trunkPeers atomic.Pointer[map[string]bool]
	stop       chan struct{}
	swept      sync.WaitGroup
	notice     *protocol.Maintenance // the announced restart, under mu
	// draining is a signal's irreversible shutdown, due by drainBy; stopping
	// is a committed stop. Both refuse new calls for good. Under mu.
	draining, stopping bool
	drainBy            time.Time
	// licenseExpired keeps expiry once seen; licenseReminded is the last
	// license warning slot notified (see licenseSlot). Under mu.
	licenseExpired  bool
	licenseReminded int
}
type call struct {
	mu      sync.Mutex
	status  protocol.Status
	journal *journal
	recent  receipts
	// members are the current connections, by VN. departed briefly keeps
	// ended connections, by connection ID; invitations are the pending ones
	// and, until they expire, recently settled ones, by invitation ID.
	members     map[string]*member
	departed    map[string]departure
	invitations map[string]*invitation
	// established is set at the callee's first join.
	established bool
	// ringTimer ends the call at its ring deadline unless stopped first.
	// created is closed once Create has finished with the call, so the
	// timer's callback never touches it while Create still does.
	ringTimer *time.Timer
	created   chan struct{}
	window    [][]byte             // encoded event lines, oldest first, contiguous sequences
	bytes     int                  // encoded bytes held in window
	renewed   map[string]time.Time // connected participants' last request
	waiting   map[string]int       // outstanding long-polls, which keep a lease alive
	waiters   int                  // all outstanding long-polls
	// released is set once an ended call's state is dropped; any request
	// that reaches the call afterwards gets ErrNotFound.
	released bool
	// accessed is the last participant request; final holds, by VN, the
	// connections that may still read the call once it has ended.
	accessed time.Time
	final    map[string]finalConnection
	// message is the dial's message until the callee answers (dropped) or
	// the call ends unanswered (deposited); never journaled.
	message *protocol.DialMessage
	// carriesMessage is set while an unanswered call's dial carried a
	// message, so its end reports the outcome even when none is held.
	carriesMessage bool
	// notes links notes about this call, by recipient VN, newest last and
	// bounded by maxNoteLinks.
	notes map[string][]uint64
	// lastActive is the last committed event that is not a departure or
	// the end: a connection that left before it may not read the ended call.
	lastActive uint64
	// published is set once Create adds the call to the store. slotsFreed
	// records that a failed call already gave back its participants' slots.
	published, slotsFreed bool
	changed               chan struct{}
	failed                bool
	// owner is the instance that created the call, for its whole life.
	owner      string
	acct       callAccounting
	terminated bool // its termination CDR was submitted
	// A remote callee's latest answering generation; fenced once it hung up
	// or declined, and reported once its home has been told it is gone.
	remoteGeneration             uint64
	remoteFenced, remoteReported bool
	// ending is set while an unanswered call to a remote callee waits,
	// unlocked, for its home's answer before CALL_ENDED; remoteDeposit is
	// what that home reported.
	ending        bool
	remoteDeposit *protocol.MessageDeposit
}

func ID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b[:])
}

func New(cfg Config) (*Store, error) {
	if cfg.BufferBytes == 0 {
		cfg.BufferBytes = DefaultWindowBytes
	}
	if cfg.BufferBytes < MinWindowBytes || cfg.BufferBytes > MaxWindowBytes {
		return nil, fmt.Errorf("%w: bufferBytes %d outside %d-%d", ErrInvalid, cfg.BufferBytes, MinWindowBytes, MaxWindowBytes)
	}
	if limit := cfg.BufferBytes * MaxMessagePercent / 100; cfg.MaxMessageBytes > limit {
		return nil, fmt.Errorf("%w: maxMessageBytes %d exceeds %d%% of bufferBytes %d (at most %d)", ErrInvalid, cfg.MaxMessageBytes, MaxMessagePercent, cfg.BufferBytes, limit)
	}
	if cfg.MaxMessageBytes < 1 || cfg.Directory == "" || cfg.ReceiptTTL < 0 || cfg.MaxRecentReceipts < 0 {
		return nil, ErrInvalid
	}
	if cfg.Audit != nil && !PrivateAudit {
		return nil, fmt.Errorf("%w: this build has no private audit", ErrInvalid)
	}
	if cfg.Accounting != nil && (cfg.InstanceID == "" || cfg.SwitchID == "") {
		return nil, fmt.Errorf("%w: accounting needs an instance ID and a switch ID", ErrInvalid)
	}
	if cfg.ReceiptTTL == 0 {
		cfg.ReceiptTTL = DefaultReceiptTTL
	}
	if cfg.MaxRecentReceipts == 0 {
		cfg.MaxRecentReceipts = DefaultMaxRecentReceipts
	}
	if cfg.ParticipantLease == 0 {
		cfg.ParticipantLease = DefaultParticipantLease
	}
	if cfg.ParticipantLease < MinParticipantLease || cfg.ParticipantLease > MaxParticipantLease {
		return nil, fmt.Errorf("%w: participant lease %v outside %v-%v", ErrInvalid, cfg.ParticipantLease, MinParticipantLease, MaxParticipantLease)
	}
	if cfg.CallContextIdle == 0 {
		cfg.CallContextIdle = max(DefaultCallContextIdle, cfg.ParticipantLease)
	}
	if cfg.CallContextIdle < cfg.ParticipantLease {
		return nil, fmt.Errorf("%w: call context idle %v is shorter than the participant lease %v", ErrInvalid, cfg.CallContextIdle, cfg.ParticipantLease)
	}
	if cfg.MaxEndedContextBytes == 0 {
		cfg.MaxEndedContextBytes = DefaultEndedContextBytes
	}
	if cfg.MaxEndedContextBytes < 0 {
		return nil, ErrInvalid
	}
	if cfg.MaxParticipants == 0 {
		cfg.MaxParticipants = DefaultMaxParticipants
	}
	if cfg.MaxParticipants < MinParticipants || cfg.MaxParticipants > MaxParticipantsLimit {
		return nil, fmt.Errorf("%w: maxParticipants %d outside %d-%d", ErrInvalid, cfg.MaxParticipants, MinParticipants, MaxParticipantsLimit)
	}
	if cfg.now == nil {
		cfg.now = time.Now
	}
	if err := prepareJournalDirectory(cfg.Directory); err != nil {
		return nil, err
	}
	s := &Store{calls: map[string]*call{}, ended: map[string]*call{}, active: map[string]int{}, pending: map[string]map[*call]int{}, remotePending: map[string]map[string]bool{}, cfg: cfg, changed: make(chan struct{}), stop: make(chan struct{}), licenseReminded: 16}
	// Calls live only in memory: a restart never restores them from old
	// journals, which stay on disk untouched as development evidence.
	s.swept.Add(1)
	go s.sweeper()
	return s, nil
}
func (c *call) apply(e protocol.Event) {
	c.status.LastSequence = e.Sequence
	switch e.Type {
	case "PARTICIPANT_JOINED":
		c.status.Connected[e.SourceVN] = true
	case "PARTICIPANT_LEFT":
		c.status.Connected[e.SourceVN] = false
	case "CALL_ENDED":
		c.status.Ended = true
	}
}

// cache adds a committed event line to the replay window, first evicting the
// oldest whole events until it fits and clearing their bytes. The line is the
// window's own copy; responses decode from it rather than alias it.
func (s *Store) cache(c *call, line []byte) {
	for len(c.window) > 0 && c.bytes+len(line) > s.cfg.BufferBytes {
		c.bytes -= len(c.window[0])
		clear(c.window[0])
		c.window[0] = nil
		c.window = c.window[1:]
	}
	c.window = append(c.window, line)
	c.bytes += len(line)
}

// renew extends vn's lease on c. Only a connected participant has one, so a
// departed or invited-only VN is never kept alive or brought back.
func (s *Store) renew(c *call, vn string) {
	if c.status.Connected[vn] && !c.status.Ended {
		c.renewed[vn] = s.cfg.now()
	}
}

// expireLeases removes connected participants whose lease lapsed with no
// long-poll outstanding, announcing each departure; the last ends the call.
func (s *Store) expireLeases(c *call, now time.Time) {
	if c.status.Ended || c.failed {
		return
	}
	expired := []string{}
	for vn, at := range c.renewed {
		if c.status.Connected[vn] && c.waiting[vn] == 0 && now.Sub(at) >= s.cfg.ParticipantLease {
			expired = append(expired, vn)
		}
	}
	slices.Sort(expired)
	for _, vn := range expired {
		if err := s.depart(c, protocol.Event{Type: "PARTICIPANT_LEFT", SourceVN: vn, Reason: "lease_expired"}); err != nil {
			return
		}
	}
	if len(expired) > 0 && c.over() {
		_ = s.finish(c, "lease_expired")
	}
}

// over reports whether the call has ended, as a phone call would: once
// answered, when fewer than two participants remain; while ringing, when the
// caller has gone.
func (c *call) over() bool {
	if c.established {
		return len(c.members) < 2
	}
	return len(c.members) == 0
}

// lastDeparture is vn's most recently ended connection, or "".
func (c *call) lastDeparture(vn string) string {
	connection, left := "", uint64(0)
	for id, d := range c.departed {
		if d.vn == vn && d.left >= left {
			connection, left = id, d.left
		}
	}
	return connection
}

// oldest is the first sequence still in the replay window.
func (c *call) oldest() uint64 { return c.status.LastSequence + 1 - uint64(len(c.window)) }

func (s *Store) append(c *call, e protocol.Event) (protocol.Event, error) {
	if c.failed {
		return protocol.Event{}, ErrUnavailable
	}
	started := time.Now()
	now := started.UTC()
	e.CallID = c.status.CallID
	e.RunID = c.status.RunID
	e.Sequence = c.status.LastSequence + 1
	if e.ReceivedAt.IsZero() {
		e.ReceivedAt = now
	}
	if e.StartTimestamp.IsZero() {
		e.StartTimestamp = e.ReceivedAt
	}
	if e.EndTimestamp.IsZero() {
		e.EndTimestamp = e.StartTimestamp
	}
	e.CommittedAt = now
	if e.Type == "PARTICIPANT_JOINED" && e.ConnectionID == "" {
		e.ConnectionID = ID() // committed with the join, so everyone sees it
	}
	if e.Type == "CALL_ENDED" && c.carriesMessage && !c.established && e.MessageDeposit == nil {
		// Unanswered: the caller's message goes to the callee's inbox
		// before the end is committed, so the end can say what became of it.
		if c.message == nil {
			e.MessageDeposit = &protocol.MessageDeposit{Outcome: "unsupported"}
		} else {
			e.MessageDeposit = s.deposit(c.status.Caller, c.status.Callee, c.message)
		}
		c.message, c.carriesMessage = nil, false
	}
	// No HTML escaping: <, > and & would otherwise cost six bytes each of
	// the window. Quotes and backslashes still cost two, control characters
	// up to six.
	var line bytes.Buffer
	enc := json.NewEncoder(&line)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(e); err != nil {
		return e, err
	}
	b := line.Bytes()
	if len(b) > s.cfg.BufferBytes {
		return protocol.Event{}, &TooLarge{Scope: "event", Size: len(b), Limit: s.cfg.BufferBytes}
	}
	if err := c.journal.append(b); err != nil {
		c.failed = true
		c.stopRinging() // a failed call never reaches CALL_ENDED
		s.terminate(c, now, "failed", true)
		// A failed call is unusable and can record no departures, so free its
		// participants' call slots now, once. Create frees its own caller slot
		// before the call is published (and holds s.mu, so must not take it).
		if c.published && !c.slotsFreed {
			c.slotsFreed = true
			s.mu.Lock()
			for vn, connected := range c.status.Connected {
				if connected {
					s.releaseSlot(vn)
				}
			}
			s.settleAll(c)
			s.mu.Unlock()
		}
		close(c.changed)
		c.changed = make(chan struct{})
		return protocol.Event{}, ErrUnavailable
	}
	persistedAt := time.Now()
	establishes := e.Type == "PARTICIPANT_JOINED" && e.SourceVN == c.status.Callee && !c.established
	c.apply(e)
	if e.Type != "PARTICIPANT_LEFT" && e.Type != "CALL_ENDED" {
		c.lastActive = e.Sequence // only once committed
	}
	switch e.Type {
	case "PARTICIPANT_JOINED":
		c.renewed[e.SourceVN] = s.cfg.now()
		// A new connection: the original parties see the whole call, a
		// bridged participant starts at its own join unless granted more.
		m := &member{connection: e.ConnectionID, bridgedBy: e.By, invitation: e.InvitationID, original: e.By == ""}
		if !m.original {
			m.floor, m.initial = e.Sequence-1, e.Sequence-1
		}
		c.members[e.SourceVN] = m
		if establishes {
			c.established = true
			c.message, c.carriesMessage = nil, false // said on the call instead
			c.stopRinging()
			s.mu.Lock()
			s.settlePending(c.status.Callee, c) // the dial stops ringing
			s.mu.Unlock()
		}
	case "PARTICIPANT_LEFT":
		delete(c.renewed, e.SourceVN)
		if m := c.members[e.SourceVN]; m != nil {
			c.forgetOldestDeparture()
			c.departed[m.connection] = departure{vn: e.SourceVN, bridgedBy: m.bridgedBy, floor: m.floor, left: e.Sequence, expires: s.cfg.now().Add(s.cfg.ReceiptTTL)}
			delete(c.members, e.SourceVN)
		}
		// Every departure, whatever its cause, frees that VN's call slot.
		// Callers of append hold c.mu, never s.mu, when a departure happens.
		s.mu.Lock()
		s.releaseSlot(e.SourceVN)
		s.mu.Unlock()
		s.departedRemote(c, e.SourceVN, e.Reason)
	case "CALL_ENDED":
		c.stopRinging()
		if !c.established {
			s.mu.Lock()
			s.settlePending(c.status.Callee, c) // it rang unanswered
			remote := s.remote(c.status.Callee)
			s.mu.Unlock()
			if s.cfg.MissedCall != nil && !remote {
				caller, callee, id, reason := c.status.Caller, c.status.Callee, c.status.CallID, e.Reason
				go func() { _ = s.cfg.MissedCall(caller, callee, id, reason) }()
			}
		}
		s.departedRemote(c, c.status.Callee, e.Reason)
	}
	s.account(c, e, establishes)
	if s.cfg.ObserveLifecycle != nil && e.Type != "MESSAGE" {
		action := map[string]string{"CALL_CREATED": "call.created", "PARTICIPANT_INVITED": "call.invited", "PARTICIPANT_JOINED": "call.joined", "PARTICIPANT_LEFT": "call.disconnected", "CALL_ENDED": "call.ended"}[e.Type]
		if establishes {
			action = "call.established"
		}
		if action != "" {
			s.cfg.ObserveLifecycle(LifecycleRecord{SchemaVersion: 1, Action: action, CallID: e.CallID, Sequence: e.Sequence, VN: e.SourceVN, Caller: c.status.Caller, Callee: c.status.Callee, EventTimestamp: e.CommittedAt, PersistedAt: persistedAt.UTC(), PersistDurationMs: float64(persistedAt.Sub(started)) / float64(time.Millisecond), Reason: e.Reason})
		}
	}
	s.cache(c, b)
	close(c.changed)
	c.changed = make(chan struct{})
	s.hintCall(c, e)
	s.traceEvent(c, e)
	s.auditEvent(e, b)
	if e.Type == "CALL_ENDED" {
		// Ended: unknown to new requests now, but its final participants
		// may read it until it goes idle (§11 Deterministic delivery 4).
		s.unpublish(c)
		if !s.retain(c) && c.waiters == 0 {
			s.release(c)
		}
	}
	return e, nil
}

// BusyError is ErrBusy with the attempt the switch recorded for the callee.
type BusyError struct {
	AttemptID string
	Deposit   *protocol.MessageDeposit
}

func (e *BusyError) Error() string        { return ErrBusy.Error() }
func (e *BusyError) Is(target error) bool { return target == ErrBusy }

// Create dials d.DestinationVN for vn. A dial refused as busy is reported to
// BusyCall for a callee homed here, outside the store's locks.
func (s *Store) Create(vn string, d protocol.Dial) (protocol.Status, error) {
	if err := validDialMessage(d.Message, s.cfg.MaxMessageBytes); err != nil {
		return protocol.Status{}, err
	}
	st, err := s.create(vn, d)
	if !errors.Is(err, ErrBusy) {
		return st, err
	}
	busy := &BusyError{}
	if s.cfg.BusyCall != nil && !s.remote(d.DestinationVN) {
		busy.AttemptID = s.cfg.BusyCall(vn, d.DestinationVN)
	}
	if d.Message != nil {
		busy.Deposit = s.deposit(vn, d.DestinationVN, d.Message)
	}
	if busy.AttemptID == "" && busy.Deposit == nil {
		return st, err
	}
	return st, busy
}

// validDialMessage checks a dial's message as a contact note is checked.
func validDialMessage(m *protocol.DialMessage, limit int) error {
	if m == nil {
		return nil
	}
	if m.MessageID == "" || len(m.MessageID) > 128 || strings.TrimSpace(m.Message) == "" {
		return ErrInvalid
	}
	if n := storedSize(m.Message); n > limit {
		return &TooLarge{Scope: "message", Size: n, Limit: limit}
	}
	return nil
}

// deposit stores a dial's message for callee as caller's note and reports
// the outcome; a callee homed elsewhere, or a switch without notes, is
// unsupported.
func (s *Store) deposit(caller, callee string, m *protocol.DialMessage) *protocol.MessageDeposit {
	if s.remote(callee) {
		return &protocol.MessageDeposit{Outcome: protocol.DepositUnknown} // its home's to say
	}
	if s.cfg.DepositDialMessage == nil {
		return &protocol.MessageDeposit{Outcome: "unsupported"}
	}
	seq, err := s.cfg.DepositDialMessage(caller, callee, *m)
	if errors.Is(err, ErrNoInbox) {
		return &protocol.MessageDeposit{Outcome: "unsupported"}
	}
	if errors.Is(err, ErrWriteUncertain) {
		// The write may have reached the inbox: not known, never failed.
		return &protocol.MessageDeposit{Outcome: protocol.DepositUnknown}
	}
	if err != nil {
		return &protocol.MessageDeposit{Outcome: "failed"}
	}
	return &protocol.MessageDeposit{Outcome: "deposited", Sequence: seq}
}

func (s *Store) create(vn string, d protocol.Dial) (protocol.Status, error) {
	// Bounds are checked on the integer, before any conversion can overflow.
	ring := DefaultRingTimeout
	if n := d.RingTimeoutSeconds; n != 0 {
		if n < int(MinRingTimeout/time.Second) || n > int(MaxRingTimeout/time.Second) {
			return protocol.Status{}, ErrInvalid
		}
		ring = time.Duration(n) * time.Second
	}
	if d.DestinationVN == "" || d.DestinationVN == vn || len(d.RunID) > 128 {
		return protocol.Status{}, ErrInvalid
	}
	// Look limits up before taking the store lock; admission itself is atomic
	// below.
	callerLimit, err := s.limit(vn)
	if err != nil {
		return protocol.Status{}, err
	}
	calleeLimit, err := s.limit(d.DestinationVN)
	if err != nil {
		return protocol.Status{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return protocol.Status{}, ErrUnavailable
	}
	if err := s.admitting(); err != nil {
		return protocol.Status{}, err
	}
	if err := s.licensed(); err != nil {
		return protocol.Status{}, err
	}
	if err := s.auditAdmits(); err != nil {
		return protocol.Status{}, err
	}
	if s.active[d.DestinationVN] >= calleeLimit {
		return protocol.Status{}, ErrBusy
	}
	if s.active[vn] >= callerLimit {
		return protocol.Status{}, ErrCallLimit
	}
	if s.pendingTotal(d.DestinationVN) >= MaxPendingInvitationsPerVN {
		return protocol.Status{}, ErrInviteeInvitationLimit
	}
	s.active[vn]++ // the caller connects at once; released if creation fails
	created := false
	var c *call
	defer func() {
		if !created {
			if c != nil {
				c.stopRinging()
			}
			s.releaseSlot(vn)
			if c != nil {
				s.settlePending(d.DestinationVN, c)
			}
		}
	}()
	if d.RunID == "" {
		d.RunID = ID()
	}
	id := ID()
	j, err := createJournal(s.cfg.Directory, id)
	if err != nil {
		return protocol.Status{}, ErrUnavailable
	}
	c = &call{journal: j, changed: make(chan struct{}), created: make(chan struct{}), renewed: map[string]time.Time{}, waiting: map[string]int{}, members: map[string]*member{}, departed: map[string]departure{}, invitations: map[string]*invitation{}, owner: s.cfg.InstanceID, accessed: s.cfg.now(), status: protocol.Status{CallID: id, RunID: d.RunID, Caller: vn, Callee: d.DestinationVN, Connected: map[string]bool{}}}
	// The message is held only where it can be deposited; elsewhere the end
	// still reports it unsupported. A remote callee's home deposits it.
	c.carriesMessage = d.Message != nil
	if d.Message != nil && (s.cfg.DepositDialMessage != nil || s.remote(d.DestinationVN)) {
		held := *d.Message
		c.message = &held
	}
	s.addPending(d.DestinationVN, c) // it rings until answered or ended
	for _, e := range []protocol.Event{{Type: "CALL_CREATED", SourceVN: vn, DestinationVN: d.DestinationVN}, {Type: "PARTICIPANT_INVITED", SourceVN: vn, DestinationVN: d.DestinationVN}, {Type: "PARTICIPANT_JOINED", SourceVN: vn}} {
		if _, err = s.append(c, e); err != nil {
			_ = j.close()
			return protocol.Status{}, err
		}
	}
	// Development journals sync their directory before acknowledgement.
	// The production implementation has no journal or filesystem operation.
	if err := j.syncDirectory(s.cfg.Directory); err != nil {
		_ = j.close()
		return protocol.Status{}, ErrUnavailable
	}
	deadline := s.cfg.now().Add(ring).UTC()
	c.status.RingDeadline = &deadline
	after := s.cfg.AfterFunc
	if after == nil {
		after = time.AfterFunc
	}
	// Set before the call is published, so only c.mu ever guards it after.
	// A remote callee's home times the ring; this timer is the backup.
	if s.remote(d.DestinationVN) {
		ring += RemoteRingGrace
	}
	c.ringTimer = after(ring, func() { s.ringOut(c) })
	defer close(c.created)
	s.calls[id] = c
	c.published = true
	created = true
	close(s.changed)
	s.changed = make(chan struct{})
	if !s.remote(d.DestinationVN) {
		s.hintInvitation(d.DestinationVN, id, "")
	}
	return c.view(vn), nil
}

// limit is vn's active-call limit, looked up outside any lock.
func (s *Store) limit(vn string) (int, error) {
	if s.cfg.ActiveCallLimit == nil || s.remote(vn) {
		return math.MaxInt, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	n, err := s.cfg.ActiveCallLimit(ctx, vn)
	switch {
	case errors.Is(err, ErrNotFound):
		return identity.DefaultActiveCallLimit, nil
	case err != nil:
		return 0, ErrUnavailable
	}
	return n, nil
}

// reserveSlot admits vn to one more call if its limit allows. The caller
// holds c.mu, never s.mu.
func (s *Store) reserveSlot(vn string, limit int) bool {
	if s.remote(vn) {
		return true // its home switch counts it
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.active[vn] >= limit {
		return false
	}
	s.active[vn]++
	return true
}

// releaseSlot frees one of vn's call slots. The caller holds s.mu.
func (s *Store) releaseSlot(vn string) {
	if s.remote(vn) {
		return
	}
	if s.active[vn]--; s.active[vn] <= 0 {
		delete(s.active, vn)
	}
}
func snapshot(c *call) protocol.Status {
	st := c.status
	st.Connected = map[string]bool{}
	for k, v := range c.status.Connected {
		st.Connected[k] = v
	}
	st.BufferBytes = c.bytes
	return st
}

// view is a snapshot personalized for vn: its own connection, if any.
func (c *call) view(vn string) protocol.Status {
	st := snapshot(c)
	if m := c.members[vn]; m != nil {
		st.ConnectionID, st.InitialAfter, st.HistoryFloor = m.connection, m.initial, m.floor
	}
	for _, seq := range c.notes[vn] {
		st.Notes = append(st.Notes, protocol.NoteLink{DestinationVN: vn, InboxSequence: seq})
	}
	return st
}

// maxNoteLinks bounds the note links a call keeps per recipient, and
// maxCallNoteLinks across all its recipients, so links fit in the ended
// context's fixed overhead charge.
const (
	maxNoteLinks     = 32
	maxCallNoteLinks = 64
)

// NoteLinkable reports whether a note from one VN to another may be linked
// to call id: both are on it here (connected, or, once it has ended, kept
// for), and it is still kept. A false answer reveals nothing to the sender.
func (s *Store) NoteLinkable(id, from, to string) bool {
	c := s.noteCall(id, from, to)
	if c == nil {
		return false
	}
	c.mu.Unlock()
	return true
}

// LinkNote links to's inbox note seq to call id, if still linkable.
func (s *Store) LinkNote(id, from, to string, seq uint64) {
	c := s.noteCall(id, from, to)
	if c == nil {
		return
	}
	defer c.mu.Unlock()
	if c.notes == nil {
		c.notes = map[string][]uint64{}
	}
	if slices.Contains(c.notes[to], seq) {
		return // a retried note
	}
	total := 0
	for _, links := range c.notes {
		total += len(links)
	}
	if total >= maxCallNoteLinks && len(c.notes[to]) < maxNoteLinks {
		return // the call's budget is spent; the note itself is still delivered
	}
	links := append(c.notes[to], seq)
	c.notes[to] = links[max(0, len(links)-maxNoteLinks):]
}

// noteCall is call id, locked, when a note from one VN to another may be
// linked to it; else nil.
func (s *Store) noteCall(id, from, to string) *call {
	if s.remote(from) || s.remote(to) || from == to {
		return nil
	}
	s.mu.Lock()
	c := s.calls[id]
	if c == nil {
		c = s.ended[id]
	}
	s.mu.Unlock()
	if c == nil {
		return nil
	}
	c.mu.Lock()
	on := func(vn string) bool {
		if c.status.Ended {
			return c.final[vn].connection != ""
		}
		return c.status.Connected[vn]
	}
	if c.released || c.failed || !on(from) || !on(to) {
		c.mu.Unlock()
		return nil
	}
	return c
}

// knows reports whether vn may address the call at all: a current or
// recently departed participant, the dialed party, or an invitee whose
// invitation is pending or recently settled, so its retries are answered.
// Each operation then applies its own, narrower rule. The caller holds c.mu.
func (c *call) knows(vn string) bool {
	if _, seen := c.status.Connected[vn]; seen || vn == c.status.Callee {
		return true
	}
	for _, inv := range c.invitations {
		if inv.invitee == vn {
			return true
		}
	}
	return false
}

// lookup finds a live call and locks it for vn, which must be known to it.
// On success the caller holds c.mu and must unlock it.
func (s *Store) lookup(id, vn string) (*call, error) {
	s.mu.Lock()
	c := s.calls[id]
	closed := s.closed
	s.mu.Unlock()
	if closed {
		return nil, ErrUnavailable
	}
	if c == nil {
		return nil, ErrNotFound
	}
	c.mu.Lock()
	if c.released {
		c.mu.Unlock()
		return nil, ErrNotFound
	}
	if !c.knows(vn) {
		c.mu.Unlock()
		return nil, ErrForbidden
	}
	c.accessed = s.cfg.now()
	return c, nil
}

// lookupRead is lookup for reads, which also reach an ended call that is
// still kept: only for its final participants, and as 404 for anyone else,
// so the call's existence is not revealed.
func (s *Store) lookupRead(id, vn string) (*call, error) {
	s.mu.Lock()
	c := s.calls[id]
	if c == nil {
		c = s.ended[id]
	}
	closed := s.closed
	s.mu.Unlock()
	if closed {
		return nil, ErrUnavailable
	}
	if c == nil {
		return nil, ErrNotFound
	}
	c.mu.Lock()
	if c.released || c.status.Ended && c.final[vn].connection == "" {
		c.mu.Unlock()
		return nil, ErrNotFound
	}
	if !c.status.Ended && !c.knows(vn) {
		c.mu.Unlock()
		return nil, ErrForbidden
	}
	c.accessed = s.cfg.now()
	return c, nil
}
func (s *Store) Status(id, vn string) (protocol.Status, error) {
	c, err := s.lookupRead(id, vn)
	if err != nil {
		return protocol.Status{}, err
	}
	defer c.mu.Unlock()
	s.renew(c, vn)
	return c.view(vn), nil
}

// Answer connects the dialed party. Retries are answered again.
func (s *Store) Answer(id, vn string) (protocol.Status, error) { return s.answer(id, vn, "") }

// AnswerInvitation connects vn through its bridge invitation.
func (s *Store) AnswerInvitation(id, vn, invitationID string) (protocol.Status, error) {
	if invitationID == "" {
		return protocol.Status{}, ErrInvalid
	}
	return s.answer(id, vn, invitationID)
}

func (s *Store) answer(id, vn, invitationID string) (protocol.Status, error) {
	// Look the limit up before taking any lock; admission is atomic below.
	limit, err := s.limit(vn)
	if err != nil {
		return protocol.Status{}, err
	}
	c, err := s.lookup(id, vn)
	if err != nil {
		return protocol.Status{}, err
	}
	defer c.mu.Unlock()
	if invitationID != "" {
		return s.accept(c, vn, invitationID, limit)
	}
	if vn != c.status.Callee && !c.status.Connected[vn] {
		return protocol.Status{}, ErrInvalid // a bridge invitee names its invitation
	}
	if c.status.Ended {
		return protocol.Status{}, ErrConflict
	}
	if c.ending {
		return protocol.Status{}, ErrCallEnding
	}
	// Past its ring deadline the call is over even if the timer has not run.
	if vn == c.status.Callee && s.rangOut(c) {
		_ = s.end(c, "no_answer")
		return protocol.Status{}, ErrConflict
	}
	// No rejoining: whoever left a call, by hangup or lease expiry, is gone.
	if connected, seen := c.status.Connected[vn]; seen && !connected {
		return protocol.Status{}, ErrConflict
	}
	if !c.status.Connected[vn] {
		// Rechecked at answer, not only at dial: the callee may have taken
		// another call while this one rang.
		if !s.reserveSlot(vn, limit) {
			return protocol.Status{}, ErrCallLimit
		}
		if _, err = s.append(c, protocol.Event{Type: "PARTICIPANT_JOINED", SourceVN: vn}); err != nil {
			s.mu.Lock()
			s.releaseSlot(vn)
			s.mu.Unlock()
			return protocol.Status{}, err
		}
	}
	s.renew(c, vn)
	return c.view(vn), nil
}
func (s *Store) Speak(id, vn string, m protocol.Message) (protocol.Event, error) {
	received := time.Now().UTC()
	if strings.TrimSpace(m.Message) == "" || len(m.MessageID) > 128 || m.MessageID == "" || m.StartTimestamp.IsZero() != m.EndTimestamp.IsZero() || (!m.StartTimestamp.IsZero() && m.EndTimestamp.Before(m.StartTimestamp)) {
		return protocol.Event{}, ErrInvalid
	}
	// Size is size: a message counts as stored, escapes included.
	if n := storedSize(m.Message); n > s.cfg.MaxMessageBytes {
		return protocol.Event{}, &TooLarge{Scope: "message", Size: n, Limit: s.cfg.MaxMessageBytes}
	}
	m.StartTimestamp = m.StartTimestamp.UTC()
	m.EndTimestamp = m.EndTimestamp.UTC()
	c, err := s.lookup(id, vn)
	if err != nil {
		return protocol.Event{}, err
	}
	defer c.mu.Unlock()
	now := s.cfg.now()
	s.receipts.Add(-int64(c.recent.prune(now)))
	key := receiptKeyFor(vn, m.MessageID)
	digest := sha256.Sum256([]byte(m.Message))
	// A recent retry is acknowledged, even after its sender left the call.
	if prior, ok := c.recent.find(key); ok {
		if prior.digest != digest {
			return protocol.Event{}, ErrConflict
		}
		s.renew(c, vn) // a valid retry is activity; a departed sender has no lease
		return protocol.Event{CallID: c.status.CallID, Sequence: prior.sequence, CommittedAt: prior.committed, MessageID: m.MessageID, Duplicate: true}, nil
	}
	if c.status.Ended || !c.status.Connected[vn] {
		return protocol.Event{}, ErrConflict
	}
	// Reserve capacity atomically across calls before committing, so
	// concurrent senders cannot overshoot the cap; release it on failure.
	if !s.reserveReceipt() {
		s.sweepOthers(c, now)
		if !s.reserveReceipt() {
			return protocol.Event{}, ErrOverloaded
		}
	}
	e, err := s.append(c, protocol.Event{Type: "MESSAGE", SourceVN: vn, Message: m.Message, MessageID: m.MessageID, StartTimestamp: m.StartTimestamp, EndTimestamp: m.EndTimestamp, ReceivedAt: received})
	if err != nil {
		s.receipts.Add(-1)
		return e, err
	}
	c.recent.add(key, receipt{digest: digest, sequence: e.Sequence, committed: e.CommittedAt, expires: now.Add(s.cfg.ReceiptTTL)})
	s.renew(c, vn)
	return e, nil
}

// RetryWindow is the configured recent retry window, defaults applied, which
// the service advertises so clients know how long a retry is acknowledged.
func (s *Store) RetryWindow() time.Duration { return s.cfg.ReceiptTTL }

// ReplayWindowBytes is each call's replay window, advertised by the service.
func (s *Store) ReplayWindowBytes() int { return s.cfg.BufferBytes }

// ParticipantLease is how long a connected participant may go without a
// request on a call before it is removed; the service advertises it.
func (s *Store) ParticipantLease() time.Duration { return s.cfg.ParticipantLease }

// MaxMessageBytes is the largest accepted message, advertised by the service.
func (s *Store) MaxMessageBytes() int { return s.cfg.MaxMessageBytes }

func (s *Store) reserveReceipt() bool {
	for {
		n := s.receipts.Load()
		if n >= int64(s.cfg.MaxRecentReceipts) {
			return false
		}
		if s.receipts.CompareAndSwap(n, n+1) {
			return true
		}
	}
}

// sweeper prunes expired receipts in calls nobody is writing to, so idle
// calls do not hold capacity. It takes one call lock at a time.
func (s *Store) sweeper() {
	defer s.swept.Done()
	t := time.NewTicker(max(min(s.cfg.ReceiptTTL, s.cfg.ParticipantLease)/4, 100*time.Millisecond))
	defer t.Stop()
	for {
		select {
		case <-s.stop:
			return
		case <-t.C:
			s.sweep(s.cfg.now())
		}
	}
}

// sweepOthers reclaims expired receipts at capacity while the caller holds
// own's lock. It only tries other call locks, so two calls doing this at
// once cannot deadlock; a busy call is reclaimed by its own next send.
func (s *Store) sweepOthers(own *call, now time.Time) {
	s.mu.Lock()
	calls := make([]*call, 0, len(s.calls))
	for _, c := range s.calls {
		if c != own {
			calls = append(calls, c)
		}
	}
	s.mu.Unlock()
	for _, c := range calls {
		if c.mu.TryLock() {
			s.receipts.Add(-int64(c.recent.prune(now)))
			c.mu.Unlock()
		}
	}
}

func (s *Store) sweep(now time.Time) {
	s.mu.Lock()
	calls := make([]*call, 0, len(s.calls))
	for _, c := range s.calls {
		calls = append(calls, c)
	}
	ended := make([]*call, 0, len(s.ended))
	for _, c := range s.ended {
		ended = append(ended, c)
	}
	s.mu.Unlock()
	for _, c := range calls {
		c.mu.Lock()
		s.receipts.Add(-int64(c.recent.prune(now)))
		c.prune(now)
		s.expireLeases(c, now)
		if s.idle(c, now) && !c.status.Ended && !c.failed && !c.released && !c.ending {
			if s.end(c, "idle") == nil {
				s.release(c) // nobody accessed it, so nothing is kept
			}
		}
		c.mu.Unlock()
	}
	for _, c := range ended {
		c.mu.Lock()
		if s.idle(c, now) {
			s.release(c)
		}
		c.mu.Unlock()
	}
	s.mu.Lock()
	s.evictEnded(nil)
	s.mu.Unlock()
}

// idle reports that nobody has made a request on c, or held a parked read,
// for CallContextIdle. The caller holds c.mu.
func (s *Store) idle(c *call, now time.Time) bool {
	return c.waiters == 0 && now.Sub(c.accessed) >= s.cfg.CallContextIdle
}

// stopRinging stops c's ring-deadline timer, so an answered or ended call is
// not kept until its deadline. Callers hold c.mu, or own an unpublished c.
func (c *call) stopRinging() {
	if c.ringTimer != nil {
		c.ringTimer.Stop()
		c.ringTimer = nil
	}
}

// rangOut reports that c is still ringing past its deadline, whether or not
// its timer has run yet.
func (s *Store) rangOut(c *call) bool {
	if c.established || c.status.RingDeadline == nil {
		return false
	}
	deadline := *c.status.RingDeadline
	if s.remote(c.status.Callee) {
		deadline = deadline.Add(RemoteRingGrace)
	}
	return !s.cfg.now().Before(deadline)
}

// ringOut ends c with reason no_answer if it is still ringing at its ring
// deadline, freeing the caller's slot; an answered or ended call is left as is.
func (s *Store) ringOut(c *call) {
	<-c.created
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.published || c.established || c.status.Ended || c.failed || c.released {
		return
	}
	_ = s.end(c, "no_answer")
}

func (s *Store) Leave(id, vn string) (protocol.Status, error) {
	c, err := s.lookup(id, vn)
	if err != nil {
		return protocol.Status{}, err
	}
	defer c.mu.Unlock()
	if c.status.Connected[vn] {
		if err = s.depart(c, protocol.Event{Type: "PARTICIPANT_LEFT", SourceVN: vn}); err != nil {
			return protocol.Status{}, err
		}
	}
	if c.over() && !c.status.Ended {
		if err = s.finish(c, "hangup"); err != nil {
			return protocol.Status{}, err
		}
	}
	return snapshot(c), nil
}

// Events reads the call as vn's current connection sees it: nothing at or
// below its history floor, and, once that connection has ended while the call
// goes on, nothing after its own departure. The dialed party may read before
// answering, from the start, as it always could.
func (s *Store) Events(ctx context.Context, id, vn string, after uint64, wait time.Duration) (protocol.Events, error) {
	c, err := s.lookupRead(id, vn)
	if err != nil {
		return protocol.Events{}, err
	}
	// The read is bound to the connection it started on, so a parked poll
	// never reads into a later connection's interval.
	connection := ""
	if m := c.members[vn]; m != nil {
		connection = m.connection
	} else if c.status.Ended {
		connection = c.final[vn].connection // lookupRead checked it is set
	} else if d := c.lastDeparture(vn); c.ending && d != "" {
		// Ending while its home is asked: a party that left reads to its
		// departure now, and the end once it is committed.
		connection = d
	} else if vn != c.status.Callee || c.established {
		c.mu.Unlock()
		return protocol.Events{}, ErrForbidden
	}
	c.mu.Unlock()
	timer := time.NewTimer(wait)
	defer timer.Stop()
	counted := false
	for {
		c.mu.Lock()
		if c.released {
			c.mu.Unlock()
			return protocol.Events{}, ErrNotFound
		}
		if c.failed {
			c.mu.Unlock()
			return protocol.Events{}, ErrUnavailable
		}
		last, floor, current := c.status.LastSequence, uint64(0), true
		if m := c.members[vn]; m != nil && (m.connection == connection || connection == "" && m.original) {
			floor = m.floor // the dialed party may have answered while this read waited
		} else if connection != "" {
			// That connection ended. An ended call is over for everyone, so
			// its final events are still read; otherwise stop at the
			// connection's own departure.
			current = false
			d, ok := c.departed[connection]
			if f := c.final[vn]; !ok && f.connection == connection {
				d, ok = f.departure, true
			}
			if !ok {
				c.mu.Unlock()
				return protocol.Events{}, ErrForbidden
			}
			if !c.status.Ended {
				last = d.left
			}
			floor = d.floor
		} else if c.established {
			c.mu.Unlock()
			return protocol.Events{}, ErrForbidden // the dialed party left
		}
		out := protocol.Events{Events: []protocol.Event{}, Ended: c.status.Ended}
		if after < floor {
			after, out.HistoryFloor = floor, floor
		}
		if after > c.status.LastSequence {
			c.mu.Unlock()
			return protocol.Events{}, ErrInvalid
		}
		responseBytes := 0
		if after < last {
			// Replay serves only the window; older events are gone.
			if oldest := c.oldest(); after+1 < oldest {
				c.mu.Unlock()
				return protocol.Events{}, &CursorExpired{ResumeAfter: oldest - 1}
			}
			for _, line := range c.window[after+1-c.oldest() : last+1-c.oldest()] {
				if len(out.Events) > 0 && responseBytes+len(line) > 256<<10 || len(out.Events) == 128 {
					break
				}
				var e protocol.Event
				if err = json.Unmarshal(line, &e); err != nil {
					break
				}
				out.Events = append(out.Events, e)
				responseBytes += len(line)
			}
			if err == nil && current {
				s.renew(c, vn) // only a valid read is activity
			}
			c.mu.Unlock()
			return out, err
		}
		changed := c.changed
		if !current {
			c.mu.Unlock()
			return out, nil // that connection has nothing more to read
		}
		s.renew(c, vn)
		if out.Ended {
			c.mu.Unlock()
			return out, nil
		}
		// A waiting long-poll keeps the lease alive however long it waits,
		// and keeps an ended call's state until it has read the final events.
		if !counted {
			counted = true
			c.waiting[vn]++
			c.waiters++
			defer s.doneWaiting(c, vn)
		}
		c.mu.Unlock()
		select {
		case <-ctx.Done():
			return protocol.Events{Events: []protocol.Event{}}, ctx.Err()
		case <-timer.C:
			return out, nil
		case <-changed:
		}
	}
}

// doneWaiting ends a long-poll's hold on c, releasing an ended call once its
// last poller has its final response.
func (s *Store) doneWaiting(c *call, vn string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.waiters--
	if c.released {
		return
	}
	if c.waiting[vn]--; c.waiting[vn] == 0 {
		delete(c.waiting, vn)
	}
	s.renew(c, vn)
	// A parked read pins the context; the idle clock restarts as it returns.
	c.accessed = s.cfg.now()
	if c.status.Ended && c.waiters == 0 && len(c.final) == 0 {
		s.release(c) // an ended call nobody may read
	}
}

// unpublish removes an ended call from the store, so new requests get 404.
// The caller holds c.mu; the lock order is call, then store.
func (s *Store) unpublish(c *call) {
	s.mu.Lock()
	if s.calls[c.status.CallID] == c {
		delete(s.calls, c.status.CallID)
	}
	s.mu.Unlock()
}

// finalConnection is a connection that was on a call when it ended, or left
// it earlier, and may read it to its end while it is kept.
type finalConnection struct {
	connection string
	departure  departure
}

// retain keeps an ended call readable by everyone who was connected when it
// ended, until it goes idle or is evicted, and reports whether it kept it.
// A connection that left while the call went on (anything but departures
// followed it) never reads past its own departure, so it is not kept for.
// The caller holds c.mu.
func (s *Store) retain(c *call) bool {
	final := map[string]finalConnection{}
	for connection, d := range c.departed {
		if d.left > c.lastActive {
			final[d.vn] = finalConnection{connection: connection, departure: d}
		}
	}
	// Nothing can be sent on an ended call, so its receipts and leases go now.
	s.receipts.Add(-int64(len(c.recent.byKey)))
	c.recent = receipts{}
	c.renewed = nil
	s.mu.Lock()
	defer s.mu.Unlock()
	// A production build keeps nothing once a call ends (§9 production
	// privacy); its readers get 404 as before.
	if !DevelopmentTracing || s.closed || len(final) == 0 {
		return false // not kept: freed once no parked read holds it
	}
	c.final = final
	s.ended[c.status.CallID] = c
	s.endedBytes += c.bytes + endedContextOverhead
	s.evictEnded(c)
	return true
}

// evictEnded deletes the ended contexts idle longest until the kept ones fit
// MaxEndedContextBytes. It never waits for a call lock, so it is safe under
// mu while the caller holds own's; a busy context or one with a parked read
// is skipped, and the cap is met at the next eviction or sweep.
func (s *Store) evictEnded(own *call) {
	for s.endedBytes > s.cfg.MaxEndedContextBytes {
		var victim *call
		for _, c := range s.ended {
			// accessed and waiters are read only under the call's lock.
			if c == own || !c.mu.TryLock() {
				continue
			}
			if c.waiters > 0 || victim != nil && !c.accessed.Before(victim.accessed) {
				c.mu.Unlock()
				continue
			}
			if victim != nil {
				victim.mu.Unlock()
			}
			victim = c
		}
		if victim == nil {
			return
		}
		s.forgetEnded(victim)
		s.dropState(victim)
		victim.mu.Unlock()
	}
}

// forgetEnded removes c from the kept ended contexts. The caller holds mu.
func (s *Store) forgetEnded(c *call) {
	if s.ended[c.status.CallID] == c {
		delete(s.ended, c.status.CallID)
		s.endedBytes -= c.bytes + endedContextOverhead
	}
}

// release drops an ended call's state: its window bytes are cleared, its
// receipts return to the switch-wide count and its journal file is closed
// (and kept on disk). Nobody remains to read it.
func (s *Store) release(c *call) {
	if c.released {
		return
	}
	s.unpublish(c)
	s.mu.Lock()
	s.forgetEnded(c)
	s.mu.Unlock()
	s.dropState(c)
}

// dropState is release without the store's maps, for a caller holding mu.
// The caller holds c.mu.
func (s *Store) dropState(c *call) {
	for i := range c.window {
		clear(c.window[i])
	}
	c.window, c.bytes = nil, 0
	s.receipts.Add(-int64(len(c.recent.byKey)))
	c.recent = receipts{}
	c.renewed, c.waiting = nil, nil
	c.released = true
	_ = c.journal.close()
}
func (s *Store) Invitations(ctx context.Context, vn string, wait time.Duration) ([]protocol.Status, error) {
	timer := time.NewTimer(wait)
	defer timer.Stop()
	for {
		s.mu.Lock()
		if s.closed {
			s.mu.Unlock()
			return nil, ErrUnavailable
		}
		changed := s.changed
		// Only calls inviting vn are locked, so a busy call elsewhere never
		// delays this listing.
		calls := make([]*call, 0, len(s.pending[vn]))
		for c := range s.pending[vn] {
			calls = append(calls, c)
		}
		s.mu.Unlock()
		out := []protocol.Status{}
		for _, c := range calls {
			c.mu.Lock()
			if !c.status.Ended && !c.released {
				// A ringing dial, then any bridge invitation to vn.
				if c.status.Callee == vn && !c.established {
					out = append(out, snapshot(c))
				}
				if inv := c.pendingFor(vn); inv != nil {
					st := snapshot(c)
					st.InvitationID, st.Inviter = inv.id, inv.inviter
					out = append(out, st)
				}
			}
			c.mu.Unlock()
		}
		sort.Slice(out, func(i, j int) bool {
			if out[i].CallID != out[j].CallID {
				return out[i].CallID < out[j].CallID
			}
			return out[i].InvitationID < out[j].InvitationID
		})
		if len(out) > 0 {
			return out, nil
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-timer.C:
			return out, nil
		case <-changed:
		}
	}
}

// finish ends a call that is over, like hanging up a phone: anyone still
// connected is disconnected with reason call_ended, then the call ends with
// the cause of the last departure.
func (s *Store) finish(c *call, cause string) error {
	if err := s.disconnectAll(c, "call_ended"); err != nil {
		return err
	}
	return s.closeOut(c, cause)
}

// closeOut commits CALL_ENDED. A call to a remote callee that never
// connected first asks the callee's home what became of the ring, without
// holding the call: it is marked ending, which refuses the callee's answer,
// and CALL_ENDED follows with the home's deposit (§11). The caller holds
// c.mu.
func (s *Store) closeOut(c *call, reason string) error {
	e := protocol.Event{Type: "CALL_ENDED", SourceVN: c.status.Caller, Reason: reason}
	if !c.established && s.remote(c.status.Callee) {
		if c.ending {
			return nil // CALL_ENDED follows the home's answer
		}
		if !c.remoteReported && s.cfg.EndRemoteRing != nil && reason != "server_shutdown" {
			c.ending = true
			d := RemoteDeparture{CallID: c.status.CallID, VN: c.status.Callee, Reason: reason, Generation: c.remoteGeneration}
			go s.endRemoteRing(c, d)
			return nil
		}
		if c.carriesMessage {
			e.MessageDeposit = c.remoteDeposit
			if e.MessageDeposit == nil {
				e.MessageDeposit = &protocol.MessageDeposit{Outcome: protocol.DepositUnknown}
			}
		}
		c.message, c.carriesMessage = nil, false
	}
	_, err := s.append(c, e)
	return err
}

// endRemoteRing asks the remote callee's home what became of an ending
// call's ring, then commits CALL_ENDED with its answer.
func (s *Store) endRemoteRing(c *call, d RemoteDeparture) {
	deposit, ok := s.cfg.EndRemoteRing(d)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.status.Ended || c.failed || c.released {
		return
	}
	c.remoteReported, c.ending = true, false
	if ok {
		c.remoteDeposit = deposit
	}
	_ = s.closeOut(c, d.Reason)
}

// disconnectAll withdraws every pending invitation, then disconnects every
// remaining participant with reason: the original parties first, then the
// others in VN order.
func (s *Store) disconnectAll(c *call, reason string) error {
	if err := s.withdrawAll(c, func(*invitation) bool { return true }, "call_ended"); err != nil {
		return err
	}
	order := []string{c.status.Caller, c.status.Callee}
	others := []string{}
	for vn := range c.members {
		if vn != c.status.Caller && vn != c.status.Callee {
			others = append(others, vn)
		}
	}
	slices.Sort(others)
	for _, vn := range append(order, others...) {
		if c.members[vn] != nil {
			if _, err := s.append(c, protocol.Event{Type: "PARTICIPANT_LEFT", SourceVN: vn, Reason: reason}); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *Store) end(c *call, reason string) error {
	if err := s.disconnectAll(c, reason); err != nil {
		return err
	}
	if !c.status.Ended {
		return s.closeOut(c, reason)
	}
	return nil
}
func (s *Store) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	close(s.changed)
	close(s.stop)
	s.mu.Unlock()
	// The sweeper takes the store lock, so wait for it outside that lock.
	// Closed blocks new calls, so the map no longer changes.
	s.swept.Wait()
	s.mu.Lock()
	calls := make([]*call, 0, len(s.calls))
	for _, c := range s.calls {
		calls = append(calls, c)
	}
	s.mu.Unlock()
	var errs []error
	for _, c := range calls {
		c.mu.Lock()
		errs = append(errs, s.end(c, "server_shutdown"), c.journal.close())
		c.mu.Unlock()
	}
	s.mu.Lock()
	ended := make([]*call, 0, len(s.ended))
	for _, c := range s.ended {
		ended = append(ended, c)
	}
	s.mu.Unlock()
	for _, c := range ended {
		c.mu.Lock()
		s.release(c)
		c.mu.Unlock()
	}
	return errors.Join(errs...)
}
