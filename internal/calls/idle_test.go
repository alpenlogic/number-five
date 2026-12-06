package calls

import (
	"context"
	"errors"
	"testing"
	"time"
)

// The idle period may not be shorter than the participant lease; zero picks
// the larger of the default and the lease.
func TestCallContextIdleIsNeverShorterThanTheLease(t *testing.T) {
	if _, err := New(Config{Directory: t.TempDir(), MaxMessageBytes: 4096, ParticipantLease: 2 * time.Minute, CallContextIdle: time.Minute}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("idle shorter than the lease: %v; want ErrInvalid", err)
	}
	for lease, want := range map[time.Duration]time.Duration{time.Minute: DefaultCallContextIdle, 20 * time.Minute: 20 * time.Minute} {
		s, err := New(Config{Directory: t.TempDir(), MaxMessageBytes: 4096, ParticipantLease: lease})
		if err != nil {
			t.Fatal(err)
		}
		if s.cfg.CallContextIdle != want {
			t.Errorf("lease %v: idle %v; want %v", lease, s.cfg.CallContextIdle, want)
		}
		s.Close()
	}
}

// A parked read pins an ended call's context however long it waits; the idle
// clock starts again when the read returns.
func TestParkedReadPinsTheEndedContext(t *testing.T) {
	requireDevelopmentTracing(t)
	s, clock := receiptStore(t, 0)
	id := connected(t, s)
	c := callOf(s, id)
	if _, err := s.Leave(id, "A"); err != nil {
		t.Fatal(err)
	}
	c.mu.Lock()
	c.waiters++ // a parked read, as Events counts one
	c.mu.Unlock()
	clock.Advance(2 * DefaultCallContextIdle)
	s.sweep(clock.Now())
	if c.released {
		t.Fatal("a context with a parked read was released")
	}
	c.mu.Lock()
	c.waiting["B"]++
	c.mu.Unlock()
	s.doneWaiting(c, "B")
	clock.Advance(DefaultCallContextIdle - time.Second)
	s.sweep(clock.Now())
	if c.released {
		t.Fatal("the idle clock did not restart when the read returned")
	}
	clock.Advance(time.Second)
	s.sweep(clock.Now())
	if !c.released {
		t.Fatal("not released once idle after the read returned")
	}
}

// A live call nobody has accessed for the idle period ends with reason idle
// and is released at once, since nobody is reading it.
func TestIdleLiveCallEndsAndIsReleased(t *testing.T) {
	s, clock := receiptStore(t, 0)
	id := connected(t, s)
	c := callOf(s, id)
	c.mu.Lock()
	c.accessed = clock.Now().Add(-DefaultCallContextIdle)
	for vn := range c.renewed {
		c.renewed[vn] = clock.Now() // leases still current
	}
	c.mu.Unlock()
	s.sweep(clock.Now())
	if !c.released || !c.status.Ended {
		t.Fatalf("idle live call: ended %v, released %v", c.status.Ended, c.released)
	}
	if got := eventsOf(t, s, id); len(got) == 0 || got[len(got)-1] != "CALL_ENDED A idle" {
		t.Fatalf("events %v; want the call ended as idle", got)
	}
}

// Over the cap, the ended context idle longest is evicted first; one with a
// parked read is skipped, and an evicted call reads as 404.
func TestEndedContextsAreEvictedIdleLongestFirst(t *testing.T) {
	requireDevelopmentTracing(t)
	clock := &testClock{now: time.Date(2026, 11, 16, 4, 0, 0, 0, time.UTC)}
	s, err := New(Config{Directory: t.TempDir(), MaxMessageBytes: 4096, now: clock.Now})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	end := func() (string, *call) {
		id := connected(t, s)
		c := callOf(s, id)
		if _, err := s.Leave(id, "A"); err != nil {
			t.Fatal(err)
		}
		clock.Advance(time.Second)
		return id, c
	}
	oldest, a := end()
	pinned, b := end()
	_, c := end()
	b.mu.Lock()
	b.accessed = a.accessed.Add(-time.Second) // idle longest, but parked
	b.waiters++
	b.mu.Unlock()
	s.mu.Lock()
	s.cfg.MaxEndedContextBytes = s.endedBytes - 1
	s.evictEnded(nil)
	s.mu.Unlock()
	if !a.released || b.released || c.released {
		t.Fatalf("released oldest %v, pinned %v, newest %v; want only the oldest unpinned", a.released, b.released, c.released)
	}
	if _, err := s.Status(oldest, "A"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("evicted call = %v; want ErrNotFound", err)
	}
	if out, err := s.Events(context.Background(), pinned, "B", 0, 0); err != nil || !out.Ended {
		t.Fatalf("pinned call = %+v, %v; want still readable", out, err)
	}
}

// An ended call that is not kept (production, or a closing store) is freed
// when its last parked read returns, as before.
func TestUnkeptEndedCallIsFreedByItsLastParkedRead(t *testing.T) {
	s, _ := receiptStore(t, 0)
	id := connected(t, s)
	c := callOf(s, id)
	c.mu.Lock()
	c.waiters++
	c.waiting["B"]++
	if err := s.end(c, "test"); err != nil {
		t.Fatal(err)
	}
	kept := c.final != nil
	c.mu.Unlock()
	if kept != DevelopmentTracing {
		t.Fatalf("kept %v in a build with development tracing %v", kept, DevelopmentTracing)
	}
	s.doneWaiting(c, "B")
	if c.released == kept {
		t.Fatalf("released %v after the last parked read; kept %v", c.released, kept)
	}
}
