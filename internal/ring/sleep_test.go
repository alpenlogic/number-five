package ring

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

func TestSleepWatchReportsAWallGapBeyondTheMonotonicOne(t *testing.T) {
	var mu sync.Mutex
	wall := time.Date(2026, 11, 14, 2, 0, 0, 0, time.UTC)
	var mono time.Duration
	step := func(w, m time.Duration) {
		mu.Lock()
		wall, mono = wall.Add(w), mono+m
		mu.Unlock()
	}
	got := make(chan [2]time.Time, 4)
	w := &SleepWatch{Every: time.Millisecond, Gap: 20 * time.Second, OnSleep: func(from, to time.Time) { got <- [2]time.Time{from, to} },
		wall: func() time.Time { mu.Lock(); defer mu.Unlock(); return wall },
		mono: func() time.Duration { mu.Lock(); defer mu.Unlock(); return mono }}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go w.Run(ctx)
	// Clocks moving together, or a wall gap within the threshold, are quiet.
	step(5*time.Second, 5*time.Second)
	step(15*time.Second, 0)
	time.Sleep(20 * time.Millisecond)
	select {
	case s := <-got:
		t.Fatalf("reported %v", s)
	default:
	}
	// Ninety minutes of wall time with no monotonic time is a possible sleep.
	mu.Lock()
	before := wall
	mu.Unlock()
	step(90*time.Minute, 0)
	select {
	case s := <-got:
		if s[1].Sub(s[0]) != 90*time.Minute || s[0].Before(before.Add(-time.Second)) {
			t.Fatalf("reported %v", s)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("sleep not reported")
	}
}

func TestReconnectDropsTheLineAndRedialsAtOnce(t *testing.T) {
	l, rec := newLine(), newRecord()
	// A long backoff: only Reconnect's skip makes the second open prompt.
	r := &Receiver{Open: l.open, OnHint: rec.hint, Connected: rec.connect, MinBackoff: time.Hour, MaxBackoff: time.Hour}
	run(t, r)
	w := l.next(t)
	send(w, 1, "dialtone", tone)
	rec.wait(t, 1)
	r.Reconnect()
	w = l.next(t)
	send(w, 1, "dialtone", tone)
	rec.wait(t, 1)
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if rec.connected != 2 {
		t.Fatalf("connected %d", rec.connected)
	}
}

func TestReconnectCutsAWaitingBackoffShort(t *testing.T) {
	l, rec := newLine(), newRecord()
	l.errs = []error{errors.New("switch unreachable")}
	// The first open fails, and Run then backs off for up to an hour.
	r := &Receiver{Open: l.open, OnHint: rec.hint, Connected: rec.connect, MinBackoff: time.Hour, MaxBackoff: time.Hour}
	run(t, r)
	deadline := time.Now().Add(5 * time.Second)
	for {
		l.mu.Lock()
		opened := l.opens
		l.mu.Unlock()
		if opened == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("no first open")
		}
		time.Sleep(time.Millisecond)
	}
	time.Sleep(20 * time.Millisecond) // now waiting in its backoff
	r.Reconnect()
	w := l.next(t)
	send(w, 1, "dialtone", tone)
	rec.wait(t, 1)
}

func TestReconnectBetweenConnectionsIsNotLost(t *testing.T) {
	l, rec := newLine(), newRecord()
	r := &Receiver{Open: l.open, OnHint: rec.hint, Connected: rec.connect, MinBackoff: time.Hour, MaxBackoff: time.Hour}
	// Requested before Run starts: the first connection satisfies it, and
	// the request must not leave a stale skip or a stale wake behind.
	r.Reconnect()
	run(t, r)
	w := l.next(t)
	send(w, 1, "dialtone", tone)
	rec.wait(t, 1)
	r.mu.Lock()
	again, pending := r.again, len(r.waker())
	r.mu.Unlock()
	if again || pending != 0 {
		t.Fatalf("stale request: again %v wake %d", again, pending)
	}
}
