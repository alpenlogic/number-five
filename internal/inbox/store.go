// Package inbox persists pre-call contact notes. It has no agent/model behavior.
package inbox

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/alpenlogic/number-five/internal/calls"
	"github.com/alpenlogic/number-five/internal/protocol"
)

type Config struct {
	Directory       string
	MaxMessageBytes int
	Output          io.Writer
}
type Store struct {
	mu             sync.Mutex
	cfg            Config
	file           *os.File
	size           int64
	sequence       uint64
	failed, closed bool
	// busy is each caller and callee pair's latest busy record, for the
	// cooldown; it lives in memory only, under busyMu, which is held across
	// a whole PostBusyCall so concurrent busy dials write one record.
	busyMu sync.Mutex
	busy   map[[2]string]busyRecord
}

type busyRecord struct {
	attempt string
	at      time.Time
}

// BusyCooldown is how long one busy record stands for a caller's repeated
// busy dials to the same callee. The switch never sees acknowledgements, so
// time, not reading, bounds the records.
const BusyCooldown = 60 * time.Second

// maxBusyPairs bounds the cooldown table. Entries stay until they expire;
// while it is full, new pairs get no record, so the per-pair cap holds.
const maxBusyPairs = 10000

func New(cfg Config) (*Store, error) {
	if cfg.Directory == "" || cfg.MaxMessageBytes < 1 || cfg.MaxMessageBytes > 1<<20 {
		return nil, calls.ErrInvalid
	}
	if err := os.MkdirAll(cfg.Directory, 0700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(cfg.Directory, "contact-inbox.jsonl"), os.O_CREATE|os.O_RDWR|os.O_APPEND, 0600)
	if err != nil {
		return nil, err
	}
	s := &Store{cfg: cfg, file: f}
	ok := false
	defer func() {
		if !ok {
			_ = f.Close()
		}
	}()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	s.size = st.Size()
	var consumed int64
	err = s.scan(func(m protocol.ContactMessage, n int) bool {
		if m.Sequence != s.sequence+1 || (m.Type != ContactNote && m.Type != MissedCall) || m.SourceVN == "" || m.DestinationVN == "" || m.SourceVN == m.DestinationVN || m.MessageID == "" || strings.TrimSpace(m.Message) == "" || m.ReceivedAt.IsZero() || m.CommittedAt.IsZero() {
			s.failed = true
			return false
		}
		s.sequence = m.Sequence
		consumed += int64(n)
		return true
	})
	if err != nil || s.failed || consumed != s.size {
		return nil, errors.New("contact inbox is corrupt or truncated; manual repair required")
	}
	if err = f.Sync(); err != nil {
		return nil, err
	}
	dir, err := os.Open(cfg.Directory)
	if err != nil {
		return nil, err
	}
	err = dir.Sync()
	_ = dir.Close()
	if err != nil {
		return nil, err
	}
	ok = true
	return s, nil
}

// scan streams disk records without retaining an unbounded in-memory index.
// Caller holds mu except during single-threaded startup.
func (s *Store) scan(fn func(protocol.ContactMessage, int) bool) error {
	scan := bufio.NewScanner(io.NewSectionReader(s.file, 0, s.size))
	scan.Buffer(make([]byte, 4096), 8<<20)
	for scan.Scan() {
		var m protocol.ContactMessage
		if err := json.Unmarshal(scan.Bytes(), &m); err != nil {
			return err
		}
		if !fn(m, len(scan.Bytes())+1) {
			return nil
		}
	}
	return scan.Err()
}

// Inbox entry types: a note a sender wrote, and the switch's own record of a
// call that rang unanswered.
const (
	ContactNote = "CONTACT_MESSAGE"
	MissedCall  = "MISSED_CALL"
)

// Post leaves source's note for r.DestinationVN.
func (s *Store) Post(source string, r protocol.ContactRequest) (protocol.ContactMessage, error) {
	return s.post(ContactNote, source, r, "")
}

// PostMissedCall records, for callee, that caller's call callID rang
// unanswered; reason is the call's end reason, no_answer when its ring timed
// out. The text is the switch's, not the caller's; a repeat for the same
// call returns the first record.
func (s *Store) PostMissedCall(caller, callee, callID, reason string) (protocol.ContactMessage, error) {
	if reason != "no_answer" {
		reason = "unanswered"
	}
	return s.post(MissedCall, caller, protocol.ContactRequest{DestinationVN: callee, MessageID: "missed-call:" + callID,
		Message: "Missed call " + callID + ": it rang unanswered. Call back, or leave a note."}, reason)
}

// PostBusyCall records, for callee, that caller dialed while callee was on
// another call, and returns the record and its attempt ID. Within
// BusyCooldown of the pair's last busy record it writes nothing and returns
// that record's attempt ID with a zero record; with the cooldown table full
// it writes nothing and returns no attempt ID.
func (s *Store) PostBusyCall(caller, callee string) (protocol.ContactMessage, string, error) {
	key := [2]string{caller, callee}
	s.busyMu.Lock()
	defer s.busyMu.Unlock()
	if b, ok := s.busy[key]; ok && time.Since(b.at) < BusyCooldown {
		return protocol.ContactMessage{}, b.attempt, nil
	}
	for k, b := range s.busy {
		if time.Since(b.at) >= BusyCooldown {
			delete(s.busy, k)
		}
	}
	if len(s.busy) >= maxBusyPairs {
		return protocol.ContactMessage{}, "", nil
	}
	attempt := calls.ID()
	m, err := s.post(MissedCall, caller, protocol.ContactRequest{DestinationVN: callee, MessageID: "missed-call:" + attempt,
		Message: "Missed call " + attempt + ": you were on another call. Call back, or leave a note."}, "busy")
	if err != nil {
		return m, "", err
	}
	if s.busy == nil {
		s.busy = map[[2]string]busyRecord{}
	}
	s.busy[key] = busyRecord{attempt: attempt, at: time.Now()}
	return m, attempt, nil
}

func (s *Store) post(typ, source string, r protocol.ContactRequest, reason string) (protocol.ContactMessage, error) {
	received := time.Now().UTC()
	if source == "" || r.DestinationVN == "" || source == r.DestinationVN || r.MessageID == "" || len(r.MessageID) > 128 || strings.TrimSpace(r.Message) == "" || len(r.Message) > s.cfg.MaxMessageBytes {
		return protocol.ContactMessage{}, calls.ErrInvalid
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failed {
		// The file can no longer be read or written reliably, so an earlier
		// attempt at this note may be in it: unknown, not refused.
		return protocol.ContactMessage{}, calls.ErrWriteUncertain
	}
	if s.closed {
		return protocol.ContactMessage{}, calls.ErrUnavailable
	}
	var prior *protocol.ContactMessage
	if err := s.scan(func(m protocol.ContactMessage, _ int) bool {
		// A sender's note IDs and the switch's missed-call IDs never collide.
		if m.SourceVN == source && m.MessageID == r.MessageID && m.Type == typ {
			copy := m
			prior = &copy
			return false
		}
		return true
	}); err != nil {
		s.failed = true
		return protocol.ContactMessage{}, calls.ErrWriteUncertain
	}
	if prior != nil {
		if prior.Message != r.Message || prior.DestinationVN != r.DestinationVN {
			return protocol.ContactMessage{}, calls.ErrConflict
		}
		return *prior, nil
	}
	m := protocol.ContactMessage{Sequence: s.sequence + 1, Type: typ, SourceVN: source, DestinationVN: r.DestinationVN, MessageID: r.MessageID, Message: r.Message, CallID: r.CallID, Reason: reason, StartTimestamp: received, EndTimestamp: received, ReceivedAt: received, CommittedAt: time.Now().UTC()}
	b, err := json.Marshal(m)
	if err != nil {
		return protocol.ContactMessage{}, err
	}
	b = append(b, '\n')
	n, err := s.file.Write(b)
	if err == nil && n != len(b) {
		err = io.ErrShortWrite
	}
	if err == nil {
		err = s.file.Sync()
	}
	if err != nil {
		// Some or all of the record may be in the file.
		s.failed = true
		return protocol.ContactMessage{}, calls.ErrWriteUncertain
	}
	s.size += int64(len(b))
	s.sequence = m.Sequence
	if s.cfg.Output != nil {
		_, _ = fmt.Fprintf(s.cfg.Output, "%s INBOX #%d %s -> %s: %q\n", m.CommittedAt.Format("15:04:05.000Z"), m.Sequence, m.SourceVN, m.DestinationVN, m.Message)
	}
	return m, nil
}

func (s *Store) List(vn string, after uint64) (protocol.Inbox, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := protocol.Inbox{Messages: []protocol.ContactMessage{}}
	if s.closed || s.failed {
		return out, calls.ErrUnavailable
	}
	if after > s.sequence {
		return out, calls.ErrInvalid
	}
	bytes := 0
	err := s.scan(func(m protocol.ContactMessage, n int) bool {
		if m.DestinationVN != vn || m.Sequence <= after {
			return true
		}
		if len(out.Messages) > 0 && bytes+n > 256<<10 {
			return false
		}
		out.Messages = append(out.Messages, m)
		bytes += n
		return len(out.Messages) < 128
	})
	if err != nil {
		s.failed = true
		return protocol.Inbox{}, calls.ErrUnavailable
	}
	return out, nil
}

func (s *Store) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil
	}
	s.closed = true
	return s.file.Close()
}
