package calls

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alpenlogic/number-five/internal/protocol"
)

const testLease = time.Minute

// leaseStore has a one-minute participant lease and a controllable clock;
// tests drive expiry with sweep rather than the background ticker.
func leaseStore(t *testing.T) (*Store, *testClock) {
	t.Helper()
	clock := &testClock{now: time.Date(2026, 10, 25, 3, 0, 0, 0, time.UTC)}
	s, err := observedTestStore(t, Config{Directory: t.TempDir(), MaxMessageBytes: 4096, ParticipantLease: testLease, now: clock.Now})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s, clock
}

// departures reads the call's departures from its journal, which outlives
// the released call.
func departures(t *testing.T, s *Store, id string) (left map[string]int, ended int, reasons []string) {
	t.Helper()
	if !DevelopmentTracing {
		left = map[string]int{}
		for _, e := range capturedDepartures(t, s, id) {
			if e.Type == "PARTICIPANT_LEFT" {
				left[e.SourceVN]++
			} else {
				ended++
			}
			reasons = append(reasons, e.Reason)
		}
		return
	}
	data, err := os.ReadFile(journalPath(s.cfg.Directory, id))
	if err != nil {
		t.Fatal(err)
	}
	left = map[string]int{}
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		var e protocol.Event
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			t.Fatal(err)
		}
		switch e.Type {
		case "PARTICIPANT_LEFT":
			left[e.SourceVN]++
			reasons = append(reasons, e.Reason)
		case "CALL_ENDED":
			ended++
			reasons = append(reasons, e.Reason)
		}
	}
	return left, ended, reasons
}

func TestLeaseConfigurationBounds(t *testing.T) {
	for _, c := range []struct {
		lease time.Duration
		ok    bool
	}{{0, true}, {time.Second, true}, {30 * time.Minute, true}, {999 * time.Millisecond, false}, {30*time.Minute + time.Second, false}} {
		s, err := New(Config{Directory: t.TempDir(), MaxMessageBytes: 4096, ParticipantLease: c.lease})
		if (err == nil) != c.ok {
			t.Errorf("lease %v: err = %v; want ok=%v", c.lease, err, c.ok)
		}
		if s != nil {
			if c.lease == 0 && s.ParticipantLease() != DefaultParticipantLease {
				t.Errorf("default lease = %v", s.ParticipantLease())
			}
			s.Close()
		}
	}
}

func TestAnIdleParticipantExpiringEndsTheCall(t *testing.T) {
	s, clock := leaseStore(t)
	id := connected(t, s)
	clock.Advance(testLease - time.Second)
	s.sweep(clock.Now())
	if st, _ := s.Status(id, "A"); !st.Connected["A"] || !st.Connected["B"] {
		t.Fatal("a participant expired before its lease")
	}
	// A's status read renewed A only; B's lapse ends the call, like a hangup.
	clock.Advance(2 * time.Second)
	s.sweep(clock.Now())
	if !endedFor(s, id, "A") {
		t.Fatal("call not ended after B's lease lapsed")
	}
	if got := eventsOf(t, s, id); !slices.Equal(got, []string{"PARTICIPANT_LEFT B lease_expired", "PARTICIPANT_LEFT A call_ended", "CALL_ENDED A lease_expired"}) {
		t.Fatalf("closing events %v", got)
	}
}

func TestEachOperationRenewsOnlyItsOwnLeaseOnItsOwnCall(t *testing.T) {
	s, clock := leaseStore(t)
	x := connected(t, s)
	y := connected(t, s)
	start := clock.Now()
	for _, op := range []func(){
		func() { s.Status(x, "A") },
		func() { send(s, x, "A", "renew-1", "hi") },
		func() { send(s, x, "A", "renew-1", "hi") }, // a duplicate ACK renews too
		func() { s.Events(context.Background(), x, "A", 0, 0) },
		func() { s.Answer(x, "A") },
	} {
		clock.Advance(testLease / 4)
		before := leaseOf(s, x, "A")
		op()
		if !leaseOf(s, x, "A").After(before) {
			t.Fatal("an operation did not renew its own lease")
		}
	}
	if !leaseOf(s, x, "B").Equal(start) || !leaseOf(s, y, "A").Equal(start) {
		t.Fatal("A's requests on call X renewed B or call Y")
	}
	s.sweep(clock.Now())
	if got := eventsOf(t, s, x); len(got) == 0 || got[0] != "PARTICIPANT_LEFT B lease_expired" {
		t.Fatalf("call X closing events %v; want idle B to expire first", got)
	}
	if !endedFor(s, y, "B") {
		t.Fatal("call Y not ended: A's activity on X must not keep Y alive")
	}
}

func TestRetryAfterTheCallEndedFindsItGone(t *testing.T) {
	s, _ := leaseStore(t)
	id := connected(t, s)
	if _, err := send(s, id, "A", "m", "hello"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Leave(id, "A"); err != nil {
		t.Fatal(err)
	}
	if _, err := send(s, id, "A", "m", "hello"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("retry after hanging up = %v; want the call gone", err)
	}
}

func TestInviteeHasNoLeaseUntilItConnects(t *testing.T) {
	s, clock := leaseStore(t)
	st := dial(t, s)
	polled := make(chan struct{})
	go func() {
		s.Events(context.Background(), st.CallID, "B", st.LastSequence, 200*time.Millisecond)
		close(polled)
	}()
	time.Sleep(20 * time.Millisecond)
	clock.Advance(testLease)
	s.sweep(clock.Now())
	<-polled
	if _, err := s.Status(st.CallID, "B"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("call after the idle caller expired = %v; want ended and released", err)
	}
	if left, ended, _ := departures(t, s, st.CallID); left["B"] != 0 || left["A"] != 1 || ended != 1 {
		t.Fatalf("departures %v, ended %d; the polling invitee never joined", left, ended)
	}
}

func TestLongPollLongerThanTheLeaseKeepsItAlive(t *testing.T) {
	s, clock := leaseStore(t)
	id := connected(t, s)
	last, _ := s.Status(id, "A")
	returned := make(chan protocol.Events, 1)
	go func() {
		out, _ := s.Events(context.Background(), id, "A", last.LastSequence, 2*time.Second)
		returned <- out
	}()
	time.Sleep(20 * time.Millisecond)
	clock.Advance(3 * testLease) // B is idle; A is waiting on a poll
	s.sweep(clock.Now())
	select {
	case out := <-returned:
		// The poll is woken by B's timeout, which ends the call. A was kept
		// alive by its waiting poll: it leaves only because the call ended.
		if len(out.Events) != 3 || out.Events[0].SourceVN != "B" || out.Events[0].Reason != "lease_expired" || out.Events[1].SourceVN != "A" || out.Events[1].Reason != "call_ended" || out.Events[2].Type != "CALL_ENDED" {
			t.Fatalf("woken poll = %+v", out.Events)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("lease expiry did not wake the other reader")
	}
}

func TestCanceledPollDoesNotPinTheLease(t *testing.T) {
	s, clock := leaseStore(t)
	id := connected(t, s)
	s.mu.Lock()
	c := s.calls[id]
	s.mu.Unlock()
	last, _ := s.Status(id, "A")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		s.Events(ctx, id, "A", last.LastSequence, time.Minute)
		close(done)
	}()
	time.Sleep(20 * time.Millisecond)
	cancel()
	<-done
	// An expired cursor returns before waiting and must not pin it either.
	fillPast(t, s, id, 2)
	s.Events(context.Background(), id, "A", 0, time.Minute)
	clock.Advance(testLease)
	s.sweep(clock.Now())
	if left, _, _ := departures(t, s, id); left["A"] != 1 {
		t.Fatal("a finished poll kept the lease alive")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.waiters != 0 || !c.status.Ended {
		t.Fatalf("waiters %d, ended %v; want no pinned poll and the call ended", c.waiters, c.status.Ended)
	}
}

func TestExpiryRacingLeaveDepartsOnce(t *testing.T) {
	for range 50 {
		s, clock := leaseStore(t)
		id := connected(t, s)
		clock.Advance(testLease)
		var wg sync.WaitGroup
		wg.Go(func() { s.Leave(id, "A") })
		wg.Go(func() { s.Leave(id, "B") })
		wg.Go(func() { s.sweep(clock.Now()) })
		wg.Wait()
		left, ended, _ := departures(t, s, id)
		if left["A"] != 1 || left["B"] != 1 || ended != 1 {
			t.Fatalf("departures %v, ended %d; want each once", left, ended)
		}
	}
}

// TestRejectedRequestsDoNotRenewTheLease: only valid operations are
// activity. A future cursor (400), an expired cursor (410), a conflicting
// reuse of a message ID (409), an oversize event (413) and an invalid
// message (400) leave the lease where it was.
func TestRejectedRequestsDoNotRenewTheLease(t *testing.T) {
	clock := &testClock{now: time.Date(2026, 10, 25, 3, 0, 0, 0, time.UTC)}
	// A small window so an escaped maximum message is oversize.
	s, err := New(Config{Directory: t.TempDir(), BufferBytes: 2048, MaxMessageBytes: 800, ParticipantLease: testLease, now: clock.Now})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	id := connected(t, s)
	if _, err := send(s, id, "A", "m", "original"); err != nil {
		t.Fatal(err)
	}
	fillPast(t, s, id, 2)
	s.mu.Lock()
	c := s.calls[id]
	s.mu.Unlock()
	leaseOf := func() time.Time {
		c.mu.Lock()
		defer c.mu.Unlock()
		return c.renewed["A"]
	}
	before := leaseOf()
	last, _ := s.Status(id, "B")
	clock.Advance(30 * time.Second)
	rejected := map[string]func() error{
		"future cursor":   func() error { _, err := s.Events(context.Background(), id, "A", last.LastSequence+1, 0); return err },
		"expired cursor":  func() error { _, err := s.Events(context.Background(), id, "A", 0, 0); return err },
		"conflicting ID":  func() error { _, err := send(s, id, "A", "m", "changed"); return err },
		"oversize":        func() error { _, err := send(s, id, "A", "big", strings.Repeat("\x00", 800)); return err },
		"invalid message": func() error { _, err := send(s, id, "A", "", "no id"); return err },
	}
	for name, op := range rejected {
		if err := op(); err == nil {
			t.Fatalf("%s: unexpectedly accepted", name)
		}
		if got := leaseOf(); !got.Equal(before) {
			t.Fatalf("%s renewed the lease: %v -> %v", name, before, got)
		}
	}
	// A valid same-text retry still renews.
	if ack, err := send(s, id, "A", "m", "original"); err != nil || !ack.Duplicate {
		t.Fatalf("retry = %+v, %v", ack, err)
	}
	if !leaseOf().After(before) {
		t.Fatal("a valid duplicate retry did not renew the lease")
	}
}

// leaseOf is vn's last renewal on call id.
func leaseOf(s *Store, id, vn string) time.Time {
	c := callOf(s, id)
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.renewed[vn]
}

// eventsOf lists the call's closing events from its journal as
// "TYPE VN reason".
func eventsOf(t *testing.T, s *Store, id string) []string {
	t.Helper()
	if !DevelopmentTracing {
		var out []string
		for _, e := range capturedDepartures(t, s, id) {
			out = append(out, e.Type+" "+e.SourceVN+" "+e.Reason)
		}
		return out
	}
	data, err := os.ReadFile(journalPath(s.cfg.Directory, id))
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		var e protocol.Event
		json.Unmarshal([]byte(line), &e)
		if e.Type == "PARTICIPANT_LEFT" || e.Type == "CALL_ENDED" {
			out = append(out, e.Type+" "+e.SourceVN+" "+e.Reason)
		}
	}
	return out
}

// TestHangupEndsAnAnsweredCallForBoth: like a phone, one side hanging up
// ends the call; the other side is disconnected with reason call_ended.
// While ringing, the caller hanging up ends it too.
func TestHangupEndsAnAnsweredCallForBoth(t *testing.T) {
	s, _ := leaseStore(t)
	id := connected(t, s)
	st, err := s.Leave(id, "B")
	if err != nil || !st.Ended || st.Connected["A"] {
		t.Fatalf("hangup = %+v, %v; want the call ended for both", st, err)
	}
	if got := eventsOf(t, s, id); !slices.Equal(got, []string{"PARTICIPANT_LEFT B ", "PARTICIPANT_LEFT A call_ended", "CALL_ENDED A hangup"}) {
		t.Fatalf("closing events %v", got)
	}
	ringing := dial(t, s)
	if st, err := s.Leave(ringing.CallID, "A"); err != nil || !st.Ended {
		t.Fatalf("caller hanging up while ringing = %+v, %v; want ended", st, err)
	}
}
