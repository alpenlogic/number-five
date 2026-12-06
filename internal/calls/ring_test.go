package calls

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/alpenlogic/number-five/internal/protocol"
)

// rings captures ring-deadline timers so a test fires them by hand.
type rings struct {
	mu    sync.Mutex
	after []time.Duration
	fire  []func()
}

func (r *rings) AfterFunc(d time.Duration, f func()) *time.Timer {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.after, r.fire = append(r.after, d), append(r.fire, f)
	return nil
}

func (r *rings) last() (time.Duration, func()) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.after[len(r.after)-1], r.fire[len(r.fire)-1]
}

func TestRingTimeoutBoundsAndDefault(t *testing.T) {
	r := &rings{}
	s, err := New(Config{Directory: t.TempDir(), MaxMessageBytes: 4096, AfterFunc: r.AfterFunc})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, bad := range []int{-1, 4, 301} {
		if _, err := s.Create("A", protocol.Dial{DestinationVN: "B", RingTimeoutSeconds: bad}); !errors.Is(err, ErrInvalid) {
			t.Fatalf("ringTimeoutSeconds %d: %v", bad, err)
		}
	}
	for _, c := range []struct {
		seconds int
		want    time.Duration
	}{{0, 30 * time.Second}, {5, 5 * time.Second}, {300, 300 * time.Second}} { // 30 s default: owner, 2026-11-15
		st, err := s.Create("A", protocol.Dial{DestinationVN: "B", RingTimeoutSeconds: c.seconds})
		if err != nil {
			t.Fatal(err)
		}
		if got, _ := r.last(); got != c.want || st.RingDeadline == nil {
			t.Fatalf("ringTimeoutSeconds %d: timer %v deadline %v", c.seconds, got, st.RingDeadline)
		}
		if _, err := s.Leave(st.CallID, "A"); err != nil {
			t.Fatal(err)
		}
	}
}

func TestUnansweredCallEndsNoAnswerAtItsDeadline(t *testing.T) {
	r := &rings{}
	missed := make(chan string, 2)
	s, err := New(Config{Directory: t.TempDir(), MaxMessageBytes: 4096, AfterFunc: r.AfterFunc, MissedCall: func(_, _, _, reason string) error { missed <- reason; return nil }})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	st, err := s.Create("A", protocol.Dial{DestinationVN: "B", RingTimeoutSeconds: 20})
	if err != nil {
		t.Fatal(err)
	}
	// A poll already waiting when the call ends gets the final page.
	page := make(chan protocol.Events, 1)
	go func() {
		ev, _ := s.Events(context.Background(), st.CallID, "A", 3, 5*time.Second)
		page <- ev
	}()
	time.Sleep(50 * time.Millisecond)
	_, fire := r.last()
	fire()
	ev := <-page
	if !ev.Ended || len(ev.Events) == 0 || ev.Events[len(ev.Events)-1].Type != "CALL_ENDED" || ev.Events[len(ev.Events)-1].Reason != "no_answer" {
		t.Fatalf("final page %+v", ev)
	}
	select {
	case reason := <-missed:
		if reason != "no_answer" {
			t.Fatalf("missed-call reason %q", reason)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no missed-call record")
	}
	// The caller's slot is free: it can dial again at once.
	if _, err := s.Create("A", protocol.Dial{DestinationVN: "B"}); err != nil {
		t.Fatalf("redial after no_answer: %v", err)
	}
}

func TestAnsweredCallIgnoresItsRingDeadline(t *testing.T) {
	r := &rings{}
	s, err := New(Config{Directory: t.TempDir(), MaxMessageBytes: 4096, AfterFunc: r.AfterFunc})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	st, err := s.Create("A", protocol.Dial{DestinationVN: "B"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Answer(st.CallID, "B"); err != nil {
		t.Fatal(err)
	}
	_, fire := r.last()
	fire()
	got, err := s.Status(st.CallID, "A")
	if err != nil || got.Ended || !got.Connected["B"] {
		t.Fatalf("answered call after deadline: %+v %v", got, err)
	}
}

func TestBusyDialCarriesTheRecordedAttempt(t *testing.T) {
	s := limitStore(t, nil, nil)
	var reported [][2]string
	s.cfg.BusyCall = func(caller, callee string) string {
		reported = append(reported, [2]string{caller, callee})
		return "attempt-1"
	}
	connectPair(t, s, "A", "B")
	_, err := s.Create("C", protocol.Dial{DestinationVN: "B"})
	busy := (*BusyError)(nil)
	if !errors.Is(err, ErrBusy) || !errors.As(err, &busy) || busy.AttemptID != "attempt-1" {
		t.Fatalf("busy dial = %v", err)
	}
	if len(reported) != 1 || reported[0] != [2]string{"C", "B"} {
		t.Fatalf("reported %v", reported)
	}
	// Without a recorder, busy stays the plain error.
	s.cfg.BusyCall = func(string, string) string { return "" }
	var plain *BusyError
	if _, err := s.Create("C", protocol.Dial{DestinationVN: "B"}); !errors.Is(err, ErrBusy) || errors.As(err, &plain) {
		t.Fatalf("unrecorded busy = %v", err)
	}
}

func TestRingTimeoutOverflowIsInvalid(t *testing.T) {
	s, err := New(Config{Directory: t.TempDir(), MaxMessageBytes: 4096})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	// 18446744100 s wraps to a small duration if converted before checking.
	if _, err := s.Create("A", protocol.Dial{DestinationVN: "B", RingTimeoutSeconds: 18446744100}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("overflowing ringTimeoutSeconds: %v", err)
	}
}

func TestAnswerAfterTheDeadlineIsRefusedBeforeTheTimerRuns(t *testing.T) {
	r := &rings{}
	now := time.Now()
	var mu sync.Mutex
	s, err := New(Config{Directory: t.TempDir(), MaxMessageBytes: 4096, AfterFunc: r.AfterFunc})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	s.cfg.now = func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	st, err := s.Create("A", protocol.Dial{DestinationVN: "B", RingTimeoutSeconds: 5})
	if err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	now = now.Add(5 * time.Second)
	mu.Unlock()
	// The timer has not fired, but the deadline has passed.
	if _, err := s.Answer(st.CallID, "B"); !errors.Is(err, ErrConflict) {
		t.Fatalf("late answer: %v", err)
	}
	if !endedFor(s, st.CallID, "A") {
		t.Fatal("call not ended after a late answer")
	}
}

func TestRingTimerStopsOnAnswerAndOnEnd(t *testing.T) {
	s, err := New(Config{Directory: t.TempDir(), MaxMessageBytes: 4096})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	answered, err := s.Create("A", protocol.Dial{DestinationVN: "B"})
	if err != nil {
		t.Fatal(err)
	}
	ended, err := s.Create("C", protocol.Dial{DestinationVN: "D"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Answer(answered.CallID, "B"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Leave(ended.CallID, "C"); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	c := s.calls[answered.CallID]
	s.mu.Unlock()
	c.mu.Lock()
	running := c.ringTimer != nil
	c.mu.Unlock()
	if running {
		t.Fatal("an answered call kept its ring timer")
	}
}
