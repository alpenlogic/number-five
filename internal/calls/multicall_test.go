package calls

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/alpenlogic/number-five/internal/protocol"
)

// Two disjoint pairs, A/B and C/D, share one Store. These tests exercise the
// existing baseline's isolation between independent calls; they make no
// performance claims and do not cover multiparty membership or busy limits.

func connectPair(t *testing.T, s *Store, caller, callee string) string {
	t.Helper()
	st, err := s.Create(caller, protocol.Dial{DestinationVN: callee, RunID: "multicall"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Answer(st.CallID, callee); err != nil {
		t.Fatal(err)
	}
	return st.CallID
}

func say(s *Store, id, vn, messageID, text string) (protocol.Event, error) {
	return s.Speak(id, vn, protocol.Message{Message: text, MessageID: messageID})
}

// within runs fn in a worker and returns its error, or reports a timeout. It
// replaces arbitrary sleeps: the operation is expected to complete, not to race
// a timer. The worker never touches t, so a stuck worker cannot log after the
// test ends. unblock, if non-nil, runs on timeout so the worker can be joined.
func within(t *testing.T, what string, unblock func(), fn func() error) {
	t.Helper()
	result := make(chan error, 1)
	go func() { result <- fn() }()
	select {
	case err := <-result:
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	case <-time.After(5 * time.Second):
		if unblock != nil {
			unblock()
			<-result
		}
		t.Fatalf("%s did not complete; an unrelated call may be blocking it", what)
	}
}

// observedContext reports the first time its Done channel is requested.
type observedContext struct {
	context.Context
	once    sync.Once
	waiting chan struct{}
}

func (c *observedContext) Done() <-chan struct{} {
	c.once.Do(func() { close(c.waiting) })
	return c.Context.Done()
}

func TestDisjointCallsInterleaveWithPerCallOrderAndIsolatedMessageIDs(t *testing.T) {
	// BufferBytes 0 selects the default window; 1 MiB holds the whole call.
	for _, limit := range []int{0, 1 << 20} {
		t.Run(fmt.Sprint(limit), func(t *testing.T) {
			s := newStore(t, limit)
			calls := map[string]string{"X": connectPair(t, s, "A", "B"), "Y": connectPair(t, s, "C", "D")}
			if calls["X"] == calls["Y"] {
				t.Fatal("independent calls share a Call ID")
			}
			writers := []struct{ call, vn string }{{"X", "A"}, {"X", "B"}, {"Y", "C"}, {"Y", "D"}}
			const rounds = 20
			// Lockstep rounds guarantee every round has writes in both calls
			// before any writer proceeds, so the calls deterministically overlap.
			next := make([]chan struct{}, rounds)
			for i := range next {
				next[i] = make(chan struct{})
			}
			var round sync.WaitGroup
			errs := make(chan error, len(writers)*rounds)
			var finished sync.WaitGroup
			for _, w := range writers {
				finished.Add(1)
				go func() {
					defer finished.Done()
					for i := 0; i < rounds; i++ {
						<-next[i]
						// Every writer in both calls reuses the same message IDs.
						if _, err := say(s, calls[w.call], w.vn, fmt.Sprintf("m-%d", i), fmt.Sprintf("%s:%s:%d", w.call, w.vn, i)); err != nil {
							errs <- fmt.Errorf("%s/%s round %d: %w", w.call, w.vn, i, err)
						}
						round.Done()
					}
				}()
			}
			for i := 0; i < rounds; i++ {
				round.Add(len(writers))
				close(next[i])
				round.Wait()
			}
			finished.Wait()
			close(errs)
			for err := range errs {
				t.Fatal(err)
			}

			for name, id := range calls {
				events := all(t, s, id, map[string]string{"X": "A", "Y": "C"}[name])
				order := map[string]int{}
				messages := 0
				for i, e := range events {
					if e.CallID != id || e.Sequence != uint64(i+1) {
						t.Fatalf("call %s: event %d has call %s sequence %d", name, i, e.CallID, e.Sequence)
					}
					if e.Type != "MESSAGE" {
						continue
					}
					messages++
					var call, vn string
					var n int
					if _, err := fmt.Sscanf(e.Message, "%1s:%1s:%d", &call, &vn, &n); err != nil || call != name || vn != e.SourceVN {
						t.Fatalf("call %s delivered foreign or malformed message %q from %s", name, e.Message, e.SourceVN)
					}
					if n != order[vn] || e.MessageID != fmt.Sprintf("m-%d", n) {
						t.Fatalf("call %s: %s message %q out of order or wrong ID %q", name, vn, e.Message, e.MessageID)
					}
					order[vn]++
				}
				if messages != 2*rounds {
					t.Fatalf("call %s has %d messages, want %d", name, messages, 2*rounds)
				}
			}

			// A retry is deduplicated only within its own call and speaker.
			retry, err := say(s, calls["X"], "A", "m-0", "X:A:0")
			if err != nil {
				t.Fatal(err)
			}
			// A recent retry gets a compact duplicate acknowledgement: the
			// original position, never the payload or invented timestamps.
			if retry.CallID != calls["X"] || !retry.Duplicate || retry.MessageID != "m-0" || retry.Sequence == 0 || retry.CommittedAt.IsZero() || retry.Message != "" || !retry.ReceivedAt.IsZero() {
				t.Fatalf("retry returned %+v", retry)
			}
			if _, err = say(s, calls["Y"], "C", "m-0", "X:A:0"); !errors.Is(err, ErrConflict) {
				t.Fatalf("Y's m-0 must conflict with Y's own content, not match X's: %v", err)
			}
			if got := len(all(t, s, calls["X"], "B")); got != 4+2*rounds {
				t.Fatalf("retry appended to X: %d events", got)
			}
		})
	}
}

func TestPendingLongPollOnOneCallDoesNotBlockAnother(t *testing.T) {
	s := newStore(t, 1<<20)
	x := connectPair(t, s, "A", "B")
	y := connectPair(t, s, "C", "D")
	st, err := s.Status(x, "B")
	if err != nil {
		t.Fatal(err)
	}
	bounded, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	ctx := &observedContext{Context: bounded, waiting: make(chan struct{})}
	type result struct {
		events protocol.Events
		err    error
	}
	pending := make(chan result, 1)
	go func() {
		events, err := s.Events(ctx, x, "B", st.LastSequence, 10*time.Second)
		pending <- result{events, err}
	}()
	// Events consults Done only in its final select, after releasing c.mu, so
	// this proves X's poll is parked in its waiting path before Y proceeds.
	select {
	case <-ctx.waiting:
	case <-time.After(5 * time.Second):
		t.Fatal("X's poll never reached its waiting path")
	}

	within(t, "the unrelated call's full exchange", nil, func() error {
		if _, err := say(s, y, "C", "y-1", "hello D"); err != nil {
			return err
		}
		if _, err := say(s, y, "D", "y-1", "hello C"); err != nil {
			return err
		}
		if got, err := s.Events(context.Background(), y, "D", 0, 0); err != nil || len(got.Events) != 6 {
			return fmt.Errorf("Y has %d events, want 6: %v", len(got.Events), err)
		}
		// C hanging up ends Y for D too.
		_, err := s.Leave(y, "C")
		return err
	})
	select {
	case r := <-pending:
		t.Fatalf("X's poll returned because of Y's activity: %+v %v", r.events, r.err)
	default:
	}

	if _, err = say(s, x, "A", "x-1", "hello B"); err != nil {
		t.Fatal(err)
	}
	select {
	case r := <-pending:
		if r.err != nil || len(r.events.Events) != 1 || r.events.Events[0].Message != "hello B" || r.events.Ended {
			t.Fatalf("X's poll got %+v %v", r.events, r.err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("X's pending poll was not woken by its own call")
	}
}

func TestEndingOneCallLeavesTheOtherActive(t *testing.T) {
	s := newStore(t, 1<<20)
	x := connectPair(t, s, "A", "B")
	y := connectPair(t, s, "C", "D")
	if _, err := s.Leave(y, "C"); err != nil { // ends Y for D as well
		t.Fatal(err)
	}
	// Ended Y takes no new writes; it stays readable only to its parties.
	if !endedFor(s, y, "C") {
		t.Fatal("Y not ended")
	}
	if _, err := say(s, y, "C", "late", "after end"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("speaking into ended Y: %v", err)
	}
	if _, err := s.Answer(y, "D"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("rejoining ended Y: %v", err)
	}

	st, err := s.Status(x, "A")
	if err != nil || st.Ended || !st.Connected["A"] || !st.Connected["B"] {
		t.Fatalf("X disturbed by Y ending: %+v %v", st, err)
	}
	if _, err = say(s, x, "A", "x-1", "still here"); err != nil {
		t.Fatal(err)
	}
	events, err := s.Events(context.Background(), x, "B", st.LastSequence, 0)
	if err != nil || events.Ended || len(events.Events) != 1 || events.Events[0].Message != "still here" {
		t.Fatalf("X after Y ended: %+v %v", events, err)
	}
}

func TestNonparticipantsCannotReachAnotherPairsCall(t *testing.T) {
	s := newStore(t, 1<<20)
	x, err := s.Create("A", protocol.Dial{DestinationVN: "B"})
	if err != nil {
		t.Fatal(err)
	}
	y, err := s.Create("C", protocol.Dial{DestinationVN: "D"})
	if err != nil {
		t.Fatal(err)
	}
	for _, invited := range []struct {
		vn, call string
	}{{"B", x.CallID}, {"D", y.CallID}} {
		got, err := s.Invitations(context.Background(), invited.vn, 0)
		if err != nil || len(got) != 1 || got[0].CallID != invited.call {
			t.Fatalf("%s invitations %+v %v", invited.vn, got, err)
		}
	}

	for _, probe := range []struct{ vn, call string }{{"C", x.CallID}, {"D", x.CallID}, {"A", y.CallID}, {"B", y.CallID}} {
		ops := map[string]error{}
		_, ops["status"] = s.Status(probe.call, probe.vn)
		_, ops["answer"] = s.Answer(probe.call, probe.vn)
		_, ops["speak"] = say(s, probe.call, probe.vn, "intrude", "intrude")
		_, ops["events"] = s.Events(context.Background(), probe.call, probe.vn, 0, 0)
		_, ops["leave"] = s.Leave(probe.call, probe.vn)
		_, ops["transcript"] = s.Transcript(probe.call, probe.vn)
		for op, err := range ops {
			want := ErrForbidden
			if op == "transcript" && !DevelopmentTracing {
				want = ErrNotFound
			}
			if !errors.Is(err, want) {
				t.Fatalf("%s %s on another pair's call: %v", probe.vn, op, err)
			}
		}
	}
	for _, call := range []struct{ id, vn string }{{x.CallID, "A"}, {y.CallID, "C"}} {
		for _, e := range all(t, s, call.id, call.vn) {
			if e.Type == "MESSAGE" || e.Type == "PARTICIPANT_LEFT" {
				t.Fatalf("nonparticipant attempt changed call: %+v", e)
			}
		}
	}
}

func TestBusyCallLockDoesNotBlockAnotherCalleesInvitations(t *testing.T) {
	s := newStore(t, 1<<20)
	x := connectPair(t, s, "A", "B")
	y, err := s.Create("C", protocol.Dial{DestinationVN: "D"})
	if err != nil {
		t.Fatal(err)
	}
	// Simulate A/B holding its call lock, e.g. during a journal scan or fsync.
	s.mu.Lock()
	busy := s.calls[x]
	s.mu.Unlock()
	busy.mu.Lock()
	var once sync.Once
	release := func() { once.Do(busy.mu.Unlock) }
	defer release()
	// On timeout, within releases the foreign lock and joins the worker before
	// failing, so it cannot outlive the test or race Store cleanup.
	within(t, "D's invitation poll while A/B's call is locked", release, func() error {
		got, err := s.Invitations(context.Background(), "D", 0)
		if err != nil || len(got) != 1 || got[0].CallID != y.CallID {
			return fmt.Errorf("D invitations %+v %v", got, err)
		}
		return nil
	})
	release()
}
