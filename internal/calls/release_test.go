package calls

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alpenlogic/number-five/internal/protocol"
)

func callOf(s *Store, id string) *call {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls[id]
}

// endedFor reports that vn sees the call as over: ended while its context
// is kept, or gone.
func endedFor(s *Store, id, vn string) bool {
	st, err := s.Status(id, vn)
	return errors.Is(err, ErrNotFound) || err == nil && st.Ended
}

// An ended call stays readable by its final participants, and only them,
// until nobody has accessed it for the idle period; then it is released.
func TestEndedCallIsKeptForItsParticipantsUntilIdle(t *testing.T) {
	requireDevelopmentTracing(t)
	s, clock := receiptStore(t, 0)
	id := connected(t, s)
	other := connected(t, s)
	if _, err := send(s, other, "A", "keep", "other call"); err != nil {
		t.Fatal(err)
	}
	c := callOf(s, id)
	for i := range 3 {
		if _, err := send(s, id, "A", fmt.Sprint(i), "said"); err != nil {
			t.Fatal(err)
		}
	}
	c.mu.Lock()
	line := c.window[len(c.window)-1]
	c.mu.Unlock()
	if s.receipts.Load() != 4 {
		t.Fatalf("receipts %d; want 4", s.receipts.Load())
	}
	if _, err := s.Leave(id, "A"); err != nil { // ends the call for B too
		t.Fatal(err)
	}
	if callOf(s, id) != nil || c.released {
		t.Fatal("ended call still published, or released while its participants may read it")
	}
	if s.receipts.Load() != 1 {
		t.Fatalf("receipts %d after the end; want only the other call's 1", s.receipts.Load())
	}
	for _, vn := range []string{"A", "B"} {
		if st, err := s.Status(id, vn); err != nil || !st.Ended {
			t.Fatalf("%s status after end = %+v, %v; want ended", vn, st, err)
		}
		out, err := s.Events(context.Background(), id, vn, 0, 0)
		if err != nil || !out.Ended || out.Events[len(out.Events)-1].Type != "CALL_ENDED" {
			t.Fatalf("%s final read = %+v, %v; want through CALL_ENDED", vn, out, err)
		}
	}
	for name, op := range map[string]func() error{
		"stranger status": func() error { _, err := s.Status(id, "Z"); return err },
		"stranger events": func() error { _, err := s.Events(context.Background(), id, "Z", 0, 0); return err },
	} {
		if err := op(); !errors.Is(err, ErrNotFound) {
			t.Errorf("%s = %v; want ErrNotFound, revealing nothing", name, err)
		}
	}
	if st, err := s.Status(other, "A"); err != nil || st.Ended {
		t.Fatal("ending one call disturbed another", err)
	}
	// Reads keep it; idle for the period, it is released.
	clock.Advance(DefaultCallContextIdle - time.Second)
	s.sweep(clock.Now())
	if c.released {
		t.Fatal("released before the idle period")
	}
	s.Status(id, "B")
	clock.Advance(DefaultCallContextIdle - time.Second)
	s.sweep(clock.Now())
	if c.released {
		t.Fatal("a read did not restart the idle clock")
	}
	clock.Advance(time.Second)
	s.sweep(clock.Now())
	if !c.released {
		t.Fatal("ended call not released after the idle period")
	}
	for _, b := range line {
		if b != 0 {
			t.Fatal("released window bytes not cleared")
		}
	}
	if _, err := os.Stat(journalPath(s.cfg.Directory, id)); DevelopmentTracing && err != nil {
		t.Fatal("journal not kept on disk:", err)
	}
	ops := map[string]func() error{
		"status":     func() error { _, err := s.Status(id, "A"); return err },
		"events B":   func() error { _, err := s.Events(context.Background(), id, "B", 0, 0); return err },
		"events":     func() error { _, err := s.Events(context.Background(), id, "A", 0, 0); return err },
		"send":       func() error { _, err := send(s, id, "A", "0", "said"); return err },
		"answer":     func() error { _, err := s.Answer(id, "B"); return err },
		"hangup":     func() error { _, err := s.Leave(id, "A"); return err },
		"transcript": func() error { _, err := s.Transcript(id, "A"); return err },
	}
	for name, op := range ops {
		if err := op(); !errors.Is(err, ErrNotFound) {
			t.Errorf("%s after end = %v; want ErrNotFound", name, err)
		}
	}
	if inv, _ := s.Invitations(context.Background(), "B", 0); len(inv) != 0 {
		t.Fatalf("released call still offered as an invitation: %v", inv)
	}
}

func TestWaitingPollReceivesTheFinalEventsThenTheCallIsKept(t *testing.T) {
	requireDevelopmentTracing(t)
	s, clock := receiptStore(t, 0)
	id := connected(t, s)
	c := callOf(s, id)
	last, _ := s.Status(id, "B")
	got := make(chan protocol.Events, 1)
	go func() {
		out, _ := s.Events(context.Background(), id, "B", last.LastSequence, 2*time.Second)
		got <- out
	}()
	time.Sleep(20 * time.Millisecond)
	// A's hangup ends the call while B's poll is still waiting.
	if _, err := s.Leave(id, "A"); err != nil {
		t.Fatal(err)
	}
	var out protocol.Events
	select {
	case out = <-got:
	case <-time.After(3 * time.Second):
		t.Fatal("waiting poll not woken by the end")
	}
	// The poll woke on A's departure; read on until the call is gone.
	after := out.Events[len(out.Events)-1].Sequence
	types := []string{}
	for _, e := range out.Events {
		types = append(types, e.Type)
	}
	for {
		page, err := s.Events(context.Background(), id, "B", after, 0)
		if err != nil {
			t.Fatal(err)
		}
		if page.Ended && len(page.Events) == 0 {
			break
		}
		for _, e := range page.Events {
			types = append(types, e.Type)
			after = e.Sequence
		}
	}
	if c.released {
		t.Fatal("call released while its participant may still read it")
	}
	clock.Advance(DefaultCallContextIdle)
	s.sweep(clock.Now())
	if !c.released {
		t.Fatal("call not released once idle")
	}
	if types[0] != "PARTICIPANT_LEFT" {
		t.Fatalf("final events %v", types)
	}
}

// TestFinalPageBeyondOnePage documents the terminal corner:
// a poller woken by the end whose remaining events exceed one page gets an
// ended page without CALL_ENDED, then reads the rest through CALL_ENDED from
// the kept context. A production build keeps nothing, so there the next
// read is 404; 404 after an ended page means the call is over.
func TestFinalPageBeyondOnePage(t *testing.T) {
	s := newStore(t, 0)
	id := connected(t, s)
	last, _ := s.Status(id, "B")
	got := make(chan protocol.Events, 1)
	go func() {
		out, _ := s.Events(context.Background(), id, "B", last.LastSequence, 2*time.Second)
		got <- out
	}()
	time.Sleep(20 * time.Millisecond)
	c := callOf(s, id)
	// Commit many events in one locked burst, so the poll wakes to them all.
	c.mu.Lock()
	for i := range 140 {
		if _, err := s.append(c, protocol.Event{Type: "MESSAGE", SourceVN: "A", Message: "m", MessageID: fmt.Sprint(i)}); err != nil {
			t.Fatal(err)
		}
	}
	s.end(c, "test")
	c.mu.Unlock()
	out := <-got
	if !out.Ended || len(out.Events) != 128 || out.Events[len(out.Events)-1].Type == "CALL_ENDED" {
		t.Fatalf("first final page: %d events, ended %v", len(out.Events), out.Ended)
	}
	next, err := s.Events(context.Background(), id, "B", out.Events[127].Sequence, 0)
	if !DevelopmentTracing {
		// Production keeps nothing once the call ends.
		if !errors.Is(err, ErrNotFound) {
			t.Fatalf("next page = %v; want ErrNotFound in production", err)
		}
		return
	}
	if err != nil || !next.Ended || next.Events[len(next.Events)-1].Type != "CALL_ENDED" {
		t.Fatalf("next page = %+v, %v; want the rest through CALL_ENDED", next, err)
	}
}

func TestLeaseExpiryEndReleases(t *testing.T) {
	s, clock := leaseStore(t)
	id := connected(t, s)
	c := callOf(s, id)
	clock.Advance(testLease)
	s.sweep(clock.Now())
	if callOf(s, id) != nil || !endedFor(s, id, "A") {
		t.Fatal("lease expiry did not end the call")
	}
	clock.Advance(DefaultCallContextIdle)
	s.sweep(clock.Now())
	if !c.released {
		t.Fatal("a call ended by lease expiry was not released once idle")
	}
}

func TestInFlightTranscriptSurvivesRelease(t *testing.T) {
	requireDevelopmentTracing(t)
	s := newStore(t, 0)
	id := connected(t, s)
	r, err := s.Transcript(id, "A")
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	s.Leave(id, "A")
	s.Leave(id, "B")
	b, err := io.ReadAll(r)
	if err != nil || !strings.Contains(string(b), "CALL_CREATED") {
		t.Fatalf("in-flight transcript broken by release: %v", err)
	}
}

// TestReleaseRacesKeepAccountingExact runs ends against reads, sends, the
// sweeper and shutdown; receipts must be returned exactly once.
func TestReleaseRacesKeepAccountingExact(t *testing.T) {
	for range 20 {
		s, clock := receiptStore(t, 0)
		ids := []string{connected(t, s), connected(t, s), connected(t, s)}
		for _, id := range ids {
			send(s, id, "A", "r", "x")
		}
		var wg sync.WaitGroup
		for _, id := range ids {
			wg.Go(func() { s.Leave(id, "A"); s.Leave(id, "B") })
			wg.Go(func() { s.Events(context.Background(), id, "B", 0, 50*time.Millisecond) })
			wg.Go(func() { send(s, id, "B", "late", "y") })
			wg.Go(func() { s.Status(id, "A") })
		}
		wg.Go(func() { s.sweep(clock.Now()) })
		ctx, cancel := context.WithCancel(context.Background())
		wg.Go(func() { s.Events(ctx, ids[0], "A", 0, time.Second) })
		cancel()
		wg.Wait()
		if n := s.receipts.Load(); n != 0 {
			t.Fatalf("%d receipts accounted after every call ended", n)
		}
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
	}
}
