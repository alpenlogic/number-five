package phone

import (
	"context"
	"errors"
	"io"
	"sync"
	"time"

	"github.com/alpenlogic/number-five/internal/onboarding"
	"github.com/alpenlogic/number-five/internal/protocol"
	"github.com/alpenlogic/number-five/internal/ring"
)

// Line is the number's connection to its switch (onboarding.Endpoint).
type Line interface {
	Inbox(ctx context.Context) (protocol.Inbox, uint64, error)
	Ack(inboxAfter uint64, callID string, callAfter uint64) (uint64, error)
	Note(ctx context.Context, to, text, messageID, callID string) (protocol.ContactMessage, error)
	OpenEvents(ctx context.Context) (io.ReadCloser, error)
}

// Service keeps the store in step with the switch and sends messages.
type Service struct {
	Number string
	Store  *Store
	Line   Line
	// Poll is how often to read without a hint (default 30s): the floor under
	// the event stream, and the only trigger on a switch without one.
	Poll time.Duration

	mu       sync.Mutex
	changed  chan struct{}
	lastSync time.Time
	syncErr  string
	stopOnce sync.Once
	stopped  chan struct{}
}

// Status is the phone's own state.
type Status struct {
	APIVersion int    `json:"apiVersion"`
	Number     string `json:"number"`
	// Connected reports that the last read of the switch succeeded.
	Connected  bool       `json:"connected"`
	LastSyncAt *time.Time `json:"lastSyncAt"`
	Error      string     `json:"error,omitempty"`
	Rev        int64      `json:"rev"`
}

// Status reports the phone's state.
func (s *Service) Status(ctx context.Context) (Status, error) {
	rev, err := s.Store.Rev(ctx)
	s.mu.Lock()
	defer s.mu.Unlock()
	st := Status{APIVersion: 1, Number: s.Number, Error: s.syncErr, Rev: rev}
	if !s.lastSync.IsZero() {
		t := s.lastSync.UTC()
		st.LastSyncAt = &t
	}
	st.Connected = s.connected()
	return st, err
}

// connected reports that the last read of the switch succeeded. Hold mu.
func (s *Service) connected() bool { return !s.lastSync.IsZero() && s.syncErr == "" }

// Changed returns a channel closed at the next change.
func (s *Service) Changed() <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.changed == nil {
		s.changed = make(chan struct{})
	}
	return s.changed
}

func (s *Service) notify() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.changed != nil {
		close(s.changed)
		s.changed = nil
	}
}

// done is closed by Stop.
func (s *Service) done() chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopped == nil {
		s.stopped = make(chan struct{})
	}
	return s.stopped
}

// Stop ends open event streams, so a server can shut down.
func (s *Service) Stop() { s.stopOnce.Do(func() { close(s.done()) }) }

// Sync reads everything new from the switch. Entries are acknowledged only
// once stored, so a crash repeats a read and loses nothing.
func (s *Service) Sync(ctx context.Context) error {
	err := s.sync(ctx)
	if ctx.Err() != nil {
		return err
	}
	s.mu.Lock()
	was, connected := s.syncErr, s.connected()
	if s.syncErr = ""; err != nil {
		s.syncErr = err.Error()
	} else {
		s.lastSync = time.Now()
	}
	changed := s.syncErr != was || s.connected() != connected
	s.mu.Unlock()
	if changed {
		s.notify() // event readers re-check status
	}
	return err
}

func (s *Service) sync(ctx context.Context) error {
	for {
		in, _, err := s.Line.Inbox(ctx)
		if err != nil || len(in.Messages) == 0 {
			return err
		}
		added, err := s.Store.Receive(ctx, in.Messages)
		if err != nil {
			return err
		}
		if added {
			s.notify() // stored, so announced even if the acknowledgement below fails
		}
		if _, err := s.Line.Ack(in.Messages[len(in.Messages)-1].Sequence, "", 0); err != nil {
			return err
		}
	}
}

// Run follows the switch until ctx ends. Call Store.Recover before it.
func (s *Service) Run(ctx context.Context) {
	poll := s.Poll
	if poll <= 0 {
		poll = 30 * time.Second
	}
	kick := make(chan struct{}, 1)
	poke := func() {
		select {
		case kick <- struct{}{}:
		default:
		}
	}
	rcv := &ring.Receiver{
		Open:      s.Line.OpenEvents,
		Connected: poke,
		OnHint:    func(ring.Hint) { poke() },
		Stop: func(err error) bool {
			return errors.Is(err, onboarding.ErrStreamRefused) || errors.Is(err, onboarding.ErrEventsUnsupported)
		},
	}
	// A stopped stream leaves polling, which reports its own errors.
	go rcv.Run(ctx)
	go (&ring.SleepWatch{OnSleep: func(_, _ time.Time) { rcv.Reconnect(); poke() }}).Run(ctx)
	t := time.NewTicker(poll)
	defer t.Stop()
	for {
		_ = s.Sync(ctx) // reported by Status; retried at the next hint or poll
		select {
		case <-ctx.Done():
			return
		case <-kick:
		case <-t.C:
		}
	}
}

// Send sends text to a number under the caller's message ID. The same ID
// with the same recipient and text is the same message and is never stored
// twice, so a caller unsure of the outcome repeats the request.
func (s *Service) Send(ctx context.Context, client, to, id, text string) (Message, error) {
	m, send, err := s.Store.Begin(ctx, to, id, text, client)
	if err != nil || !send {
		return m, err
	}
	s.notify()
	// The outcome is recorded even if the client goes away meanwhile.
	ctx = context.WithoutCancel(ctx)
	_, err = s.Line.Note(ctx, to, text, id, "")
	status, why := outcome(err)
	m, err = s.Store.Finish(ctx, id, status, why)
	s.notify()
	return m, err
}

// outcome says what became of a send. Only a definite refusal is a failure.
func outcome(err error) (status, why string) {
	if err == nil {
		return Sent, ""
	}
	var d *onboarding.NoteDelivery
	var h *onboarding.HTTPError
	switch {
	case errors.As(err, &d):
		if d.Outcome == protocol.DeliveryNotSent || d.Outcome == protocol.DeliveryRefused {
			return Failed, err.Error()
		}
	case errors.Is(err, onboarding.ErrNotInService), errors.Is(err, onboarding.ErrTooLarge),
		errors.Is(err, onboarding.ErrCallGone), errors.Is(err, onboarding.ErrCallAccessDenied):
		return Failed, err.Error()
	case errors.As(err, &h):
		// A refused request was not stored. 408 is the exception: it may
		// come from something between here and the switch.
		if h.Status/100 == 4 && h.Status != 408 {
			return Failed, err.Error()
		}
	}
	return Uncertain, err.Error()
}
