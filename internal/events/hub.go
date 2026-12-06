// Package events fans best-effort activity hints out to the event streams
// numbers hold open (§11, "Switch event stream and dial tone"). A hint names
// what to read next, never what happened: it carries no text, names or source
// numbers. Nothing is persisted, retried or replayed; a hint for a number with
// no open stream is dropped.
package events

import (
	"errors"
	"sync"
)

// Hint kinds sent on a stream.
const (
	Invitation  = "invitation"
	Note        = "note"
	Call        = "call"
	Maintenance = "maintenance"
	Resync      = "resync"
)

// Hint is one queued activity hint.
type Hint struct {
	Kind         string
	CallID       string
	InvitationID string
	Sequence     uint64
}

// ErrLimit refuses a stream beyond the per-number or switch-wide cap.
var ErrLimit = errors.New("stream_limit")

// ErrClosed refuses a stream while the switch shuts down.
var ErrClosed = errors.New("unavailable")

// Hub tracks open streams by number. Publish never blocks: it is called
// while the call store holds its locks.
type Hub struct {
	perNumber, total, queue int

	mu      sync.Mutex
	streams map[string]map[*Stream]struct{}
	open    int
	done    chan struct{}
	closed  bool
}

// New returns a hub allowing perNumber streams for each number, total
// streams in all, and queue hints waiting on each stream.
func New(perNumber, total, queue int) *Hub {
	return &Hub{perNumber: perNumber, total: total, queue: queue, streams: map[string]map[*Stream]struct{}{}, done: make(chan struct{})}
}

// PerNumber is the per-number stream cap, as advertised in discovery.
func (h *Hub) PerNumber() int { return h.perNumber }

// Done is closed when the switch shuts down; streams end then.
func (h *Hub) Done() <-chan struct{} { return h.done }

// Close ends every stream and refuses new ones. It is idempotent.
func (h *Hub) Close() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.closed {
		h.closed = true
		close(h.done)
	}
}

// Stream is one open event stream. Ready is signalled when hints are waiting.
type Stream struct {
	hub   *Hub
	vn    string
	ready chan struct{}

	mu      sync.Mutex
	pending []Hint
	resync  bool
	closed  bool
}

// Open registers a stream for vn, or refuses it with ErrLimit. It never
// evicts an existing stream.
func (h *Hub) Open(vn string) (*Stream, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return nil, ErrClosed
	}
	if h.open >= h.total || len(h.streams[vn]) >= h.perNumber {
		return nil, ErrLimit
	}
	s := &Stream{hub: h, vn: vn, ready: make(chan struct{}, 1)}
	if h.streams[vn] == nil {
		h.streams[vn] = map[*Stream]struct{}{}
	}
	h.streams[vn][s] = struct{}{}
	h.open++
	return s, nil
}

// Close unregisters s; later hints for it are dropped. It is idempotent.
func (s *Stream) Close() {
	h := s.hub
	h.mu.Lock()
	if _, ok := h.streams[s.vn][s]; ok {
		delete(h.streams[s.vn], s)
		if len(h.streams[s.vn]) == 0 {
			delete(h.streams, s.vn)
		}
		h.open--
	}
	h.mu.Unlock()
	s.mu.Lock()
	s.closed, s.pending = true, nil
	s.mu.Unlock()
}

// Publish queues hint for every open stream of vn.
func (h *Hub) Publish(vn string, hint Hint) {
	h.mu.Lock()
	targets := make([]*Stream, 0, len(h.streams[vn]))
	for s := range h.streams[vn] {
		targets = append(targets, s)
	}
	h.mu.Unlock()
	for _, s := range targets {
		s.add(hint)
	}
}

// Broadcast queues hint for every open stream.
func (h *Hub) Broadcast(hint Hint) {
	h.mu.Lock()
	targets := make([]*Stream, 0, h.open)
	for _, set := range h.streams {
		for s := range set {
			targets = append(targets, s)
		}
	}
	h.mu.Unlock()
	for _, s := range targets {
		s.add(hint)
	}
}

// add coalesces hint with a waiting one for the same call, the inbox or the
// maintenance notice, keeping the newest. On overflow the stream's waiting
// hints are discarded in favour of one resync.
func (s *Stream) add(hint Hint) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.resync {
		return
	}
	for i, p := range s.pending {
		if p.Kind == hint.Kind && (hint.Kind == Note || hint.Kind == Maintenance || hint.Kind == Call && p.CallID == hint.CallID) {
			s.pending[i] = hint
			s.signal()
			return
		}
	}
	if len(s.pending) >= s.hub.queue {
		s.pending, s.resync = nil, true
	} else {
		s.pending = append(s.pending, hint)
	}
	s.signal()
}

func (s *Stream) signal() {
	select {
	case s.ready <- struct{}{}:
	default:
	}
}

// Ready is signalled when Take has hints to return.
func (s *Stream) Ready() <-chan struct{} { return s.ready }

// Take returns and clears the waiting hints: a single resync after an
// overflow, otherwise the queued hints in order.
func (s *Stream) Take() []Hint {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.resync {
		s.resync = false
		return []Hint{{Kind: Resync}}
	}
	out := s.pending
	s.pending = nil
	return out
}
