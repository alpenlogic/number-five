package calls

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/alpenlogic/number-five/internal/protocol"
)

// deposits records each dial message the store hands over, failing on demand.
type deposits struct {
	mu   sync.Mutex
	got  []protocol.DialMessage
	err  error
	next uint64
}

func (d *deposits) deposit(caller, callee string, m protocol.DialMessage) (uint64, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.err != nil {
		return 0, d.err
	}
	d.got = append(d.got, m)
	d.next++
	return d.next, nil
}

func dialMessageStore(t *testing.T, d *deposits) (*Store, *rings) {
	t.Helper()
	r := &rings{}
	// Every VN gets the default limit of one call, so a VN on a call is busy.
	cfg := Config{Directory: t.TempDir(), MaxMessageBytes: 4096, AfterFunc: r.AfterFunc, ActiveCallLimit: func(context.Context, string) (int, error) { return 0, ErrNotFound }}
	if d != nil {
		cfg.DepositDialMessage = d.deposit
	}
	s, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s, r
}

// endOf is the caller's view of the call's CALL_ENDED.
func endOf(t *testing.T, s *Store, id string) protocol.Event {
	t.Helper()
	out, err := s.Events(context.Background(), id, "A", 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range out.Events {
		if e.Type == "CALL_ENDED" {
			return e
		}
	}
	t.Fatalf("no CALL_ENDED in %+v", out.Events)
	return protocol.Event{}
}

var hello = &protocol.DialMessage{MessageID: "m-1", Message: "PR 130 is ready for review"}

// Unanswered at the deadline, the message is deposited before the end is
// committed, and the end says so; its text never enters the call's events.
func TestUnansweredDialDepositsItsMessage(t *testing.T) {
	requireDevelopmentTracing(t) // the caller reads the kept ended call
	d := &deposits{}
	s, r := dialMessageStore(t, d)
	st, err := s.Create("A", protocol.Dial{DestinationVN: "B", Message: hello})
	if err != nil {
		t.Fatal(err)
	}
	_, fire := r.last()
	fire()
	end := endOf(t, s, st.CallID)
	if end.Reason != "no_answer" || end.MessageDeposit == nil || end.MessageDeposit.Outcome != "deposited" || end.MessageDeposit.Sequence != 1 {
		t.Fatalf("end %+v; want no_answer with the message deposited as #1", end)
	}
	if len(d.got) != 1 || d.got[0] != *hello {
		t.Fatalf("deposited %+v; want the dial's message once", d.got)
	}
	out, _ := s.Events(context.Background(), st.CallID, "A", 0, 0)
	for _, e := range out.Events {
		if strings.Contains(e.Message, hello.Message) {
			t.Fatalf("the dial's message entered the call: %+v", e)
		}
	}
}

// Answered, the message is dropped unread: nothing is deposited and the end
// carries no outcome.
func TestAnsweredDialDropsItsMessage(t *testing.T) {
	requireDevelopmentTracing(t)
	d := &deposits{}
	s, _ := dialMessageStore(t, d)
	st, err := s.Create("A", protocol.Dial{DestinationVN: "B", Message: hello})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Answer(st.CallID, "B"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Leave(st.CallID, "A"); err != nil {
		t.Fatal(err)
	}
	if end := endOf(t, s, st.CallID); end.MessageDeposit != nil || len(d.got) != 0 {
		t.Fatalf("answered call deposited: end %+v, deposits %+v", end, d.got)
	}
}

// A caller that gives up before an answer still leaves its message.
func TestCallerHangupBeforeAnswerDepositsItsMessage(t *testing.T) {
	requireDevelopmentTracing(t)
	d := &deposits{}
	s, _ := dialMessageStore(t, d)
	st, _ := s.Create("A", protocol.Dial{DestinationVN: "B", Message: hello})
	if _, err := s.Leave(st.CallID, "A"); err != nil {
		t.Fatal(err)
	}
	if end := endOf(t, s, st.CallID); end.MessageDeposit == nil || end.MessageDeposit.Outcome != "deposited" {
		t.Fatalf("end %+v; want the message deposited", end)
	}
}

// Busy deposits at once, whether or not a missed-call attempt is recorded,
// and the refusal carries the outcome.
func TestBusyDialDepositsItsMessage(t *testing.T) {
	d := &deposits{}
	s, _ := dialMessageStore(t, d)
	connectPair(t, s, "B", "C")
	for range 2 { // the second refusal records no new attempt
		_, err := s.Create("A", protocol.Dial{DestinationVN: "B", Message: hello})
		var busy *BusyError
		if !errors.As(err, &busy) || busy.Deposit == nil || busy.Deposit.Outcome != "deposited" {
			t.Fatalf("busy dial: %v %+v; want the deposit outcome", err, busy)
		}
	}
	if len(d.got) != 2 || d.got[0] != *hello {
		t.Fatalf("deposited %+v", d.got)
	}
}

// Without an inbox the message is never held and the end says unsupported;
// a failing inbox says failed. Neither promises receipt.
func TestDialMessageWithoutOrWithAFailingInbox(t *testing.T) {
	requireDevelopmentTracing(t)
	s, r := dialMessageStore(t, nil)
	st, _ := s.Create("A", protocol.Dial{DestinationVN: "B", Message: hello})
	if c := callOf(s, st.CallID); c.message != nil || !c.carriesMessage {
		t.Fatal("a switch without notes held the message text")
	}
	_, fire := r.last()
	fire()
	if end := endOf(t, s, st.CallID); end.MessageDeposit == nil || end.MessageDeposit.Outcome != "unsupported" {
		t.Fatalf("end %+v; want unsupported", end)
	}
	for err, want := range map[error]string{ErrNoInbox: "unsupported", ErrUnavailable: "failed", ErrConflict: "failed"} {
		d := &deposits{err: err}
		s, r := dialMessageStore(t, d)
		st, _ := s.Create("A", protocol.Dial{DestinationVN: "B", Message: hello})
		_, fire := r.last()
		fire()
		if end := endOf(t, s, st.CallID); end.MessageDeposit == nil || end.MessageDeposit.Outcome != want {
			t.Fatalf("inbox error %v: end %+v; want %s", err, end, want)
		}
	}
}

// A dial's message is checked like a note before any call is created.
func TestDialMessageIsValidatedLikeANote(t *testing.T) {
	s, _ := dialMessageStore(t, &deposits{})
	for _, m := range []*protocol.DialMessage{{MessageID: "", Message: "x"}, {MessageID: "m", Message: "  "}, {MessageID: strings.Repeat("i", 129), Message: "x"}} {
		if _, err := s.Create("A", protocol.Dial{DestinationVN: "B", Message: m}); !errors.Is(err, ErrInvalid) {
			t.Errorf("message %+v: %v; want ErrInvalid", m, err)
		}
	}
	var large *TooLarge
	if _, err := s.Create("A", protocol.Dial{DestinationVN: "B", Message: &protocol.DialMessage{MessageID: "m", Message: strings.Repeat("x", 4097)}}); !errors.As(err, &large) {
		t.Fatalf("oversized message: %v; want TooLarge", err)
	}
	if n := s.ActiveCalls(); n != 0 {
		t.Fatalf("%d calls created by invalid dials", n)
	}
}
