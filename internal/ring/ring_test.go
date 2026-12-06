package ring

import (
	"context"
	"errors"
	"fmt"
	"io"
	"reflect"
	"sync"
	"testing"
	"time"
)

// line is a fake switch: each Open returns the next connection's pipe, or
// the next scripted error.
type line struct {
	mu      sync.Mutex
	opens   int
	writers chan *io.PipeWriter
	errs    []error
}

func newLine() *line { return &line{writers: make(chan *io.PipeWriter, 8)} }

func (l *line) open(ctx context.Context) (io.ReadCloser, error) {
	l.mu.Lock()
	l.opens++
	if len(l.errs) > 0 {
		err := l.errs[0]
		l.errs = l.errs[1:]
		l.mu.Unlock()
		return nil, err
	}
	l.mu.Unlock()
	r, w := io.Pipe()
	go func() { <-ctx.Done(); w.CloseWithError(ctx.Err()) }()
	l.writers <- w
	return r, nil
}

func (l *line) next(t *testing.T) *io.PipeWriter {
	t.Helper()
	select {
	case w := <-l.writers:
		return w
	case <-time.After(5 * time.Second):
		t.Fatal("no connection")
		return nil
	}
}

const tone = `{"at":"2026-11-08T00:00:00Z"}`

func send(w *io.PipeWriter, id int, kind, data string) {
	fmt.Fprintf(w, "id: %d\nevent: %s\ndata: %s\n\n", id, kind, data)
}

type record struct {
	mu        sync.Mutex
	hints     []Hint
	connected int
	signal    chan struct{}
}

func newRecord() *record { return &record{signal: make(chan struct{}, 64)} }
func (r *record) hint(h Hint) {
	r.mu.Lock()
	r.hints = append(r.hints, h)
	r.mu.Unlock()
	r.signal <- struct{}{}
}
func (r *record) connect() {
	r.mu.Lock()
	r.connected++
	r.mu.Unlock()
	r.signal <- struct{}{}
}
func (r *record) wait(t *testing.T, n int) {
	t.Helper()
	for range n {
		select {
		case <-r.signal:
		case <-time.After(5 * time.Second):
			t.Fatal("timed out")
		}
	}
}

func run(t *testing.T, r *Receiver) (context.CancelFunc, chan error) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- r.Run(ctx) }()
	t.Cleanup(cancel)
	return cancel, done
}

func TestHintsFollowTheFirstDialToneAndDialTonesStayHere(t *testing.T) {
	l, rec := newLine(), newRecord()
	r := &Receiver{Open: l.open, OnHint: rec.hint, Connected: rec.connect, MinBackoff: time.Millisecond, MaxBackoff: 2 * time.Millisecond}
	run(t, r)
	w := l.next(t)
	send(w, 1, "dialtone", tone)
	rec.wait(t, 1)
	if !r.Health().Contact {
		t.Fatal("no contact after a dial tone")
	}
	send(w, 2, "invitation", `{"callId":"c1","invitationId":"i1"}`)
	send(w, 2, "note", `{"sequence":9}`) // repeated id: dropped
	send(w, 3, "future-kind", `{}`)      // unknown: ignored
	send(w, 4, "dialtone", tone)
	send(w, 5, "call", `{"callId":"c1","sequence":4}`)
	send(w, 6, "resync", "")
	rec.wait(t, 3)
	want := []Hint{{Kind: Invitation, CallID: "c1", InvitationID: "i1"}, {Kind: Call, CallID: "c1", Sequence: 4}, {Kind: Resync}}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if !reflect.DeepEqual(rec.hints, want) || rec.connected != 1 {
		t.Fatalf("hints %v connected %d", rec.hints, rec.connected)
	}
}

func TestReconnectIsANewLineWithAFullRead(t *testing.T) {
	l, rec := newLine(), newRecord()
	r := &Receiver{Open: l.open, OnHint: rec.hint, Connected: rec.connect, MinBackoff: time.Millisecond, MaxBackoff: 2 * time.Millisecond}
	run(t, r)
	w := l.next(t)
	send(w, 1, "dialtone", tone)
	send(w, 2, "note", `{"sequence":1}`)
	rec.wait(t, 2)
	w.Close()
	w = l.next(t)
	send(w, 1, "dialtone", tone) // ids restart with the new stream
	send(w, 2, "note", `{"sequence":2}`)
	rec.wait(t, 2)
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if rec.connected != 2 || len(rec.hints) != 2 || rec.hints[1].Sequence != 2 {
		t.Fatalf("connected %d hints %v", rec.connected, rec.hints)
	}
	if h := r.Health(); !h.Contact || h.LastErr != "event stream closed" {
		t.Fatalf("health %+v", h)
	}
}

func TestRefusedCredentialStopsButTransientErrorsRetry(t *testing.T) {
	refused := errors.New("refused")
	l, rec := newLine(), newRecord()
	l.errs = []error{errors.New("connection failed"), errors.New("connection failed"), refused}
	r := &Receiver{Open: l.open, OnHint: rec.hint, Connected: rec.connect, MinBackoff: time.Millisecond, MaxBackoff: 2 * time.Millisecond,
		Stop: func(err error) bool { return errors.Is(err, refused) }}
	_, done := run(t, r)
	select {
	case err := <-done:
		if !errors.Is(err, refused) {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("did not stop")
	}
	if l.opens != 3 {
		t.Fatalf("opens %d", l.opens)
	}
	if h := r.Health(); h.Contact || h.LastErr != "refused" {
		t.Fatalf("health %+v", h)
	}
}

func TestSilentLineIsReplacedAndContactLapses(t *testing.T) {
	l, rec := newLine(), newRecord()
	var mu sync.Mutex
	now := time.Unix(1000, 0)
	r := &Receiver{Open: l.open, OnHint: rec.hint, Connected: rec.connect, Window: 50 * time.Millisecond, MinBackoff: time.Millisecond, MaxBackoff: 2 * time.Millisecond,
		now: func() time.Time { mu.Lock(); defer mu.Unlock(); return now }}
	run(t, r)
	w := l.next(t)
	send(w, 1, "dialtone", tone)
	rec.wait(t, 1)
	// Nothing more arrives: the watchdog replaces the connection.
	l.next(t)
	h := r.Health()
	if h.LastErr != "no dial tone within the contact window" || !h.Contact {
		t.Fatalf("a recent tone was erased or the error is wrong: %+v", h)
	}
	mu.Lock()
	now = now.Add(time.Minute)
	mu.Unlock()
	if r.Health().Contact {
		t.Fatal("contact still confirmed after the window")
	}
}

func TestCancelReturnsNil(t *testing.T) {
	l := newLine()
	r := &Receiver{Open: l.open}
	cancel, done := run(t, r)
	l.next(t)
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
