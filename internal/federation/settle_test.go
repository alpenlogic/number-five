package federation

import (
	"testing"
	"time"

	"github.com/alpenlogic/number-five/internal/protocol"
)

// blockedDeposit is an engine whose deposit waits until released.
type blockedDeposit struct {
	Engine
	entered, release chan struct{}
	missed           chan string
}

func (e blockedDeposit) DepositRing(_, _ string, _ *protocol.DialMessage) *protocol.MessageDeposit {
	close(e.entered)
	<-e.release
	return &protocol.MessageDeposit{Outcome: "deposited", Sequence: 1}
}

func (e blockedDeposit) RecordMissed(_, _, callID, _ string) error {
	e.missed <- callID
	return nil
}

// A ring's storage runs outside the trunk mutex: while one deposit is
// stalled, another call is still routed, listed and settled, and a second
// settlement of the stalled ring waits for the first instead of writing.
func TestAStalledDepositHoldsUpNoOtherCall(t *testing.T) {
	engine := blockedDeposit{entered: make(chan struct{}), release: make(chan struct{}), missed: make(chan string, 4)}
	msg := &protocol.DialMessage{MessageID: "m", Message: "hi"}
	ring := &entry{callID: "settling", peer: "peer", vn: "callee", offer: Offer{Message: msg}}
	other := &entry{callID: "other", peer: "peer", vn: "another-callee"}
	tr := &Trunk{opt: Options{Engine: engine, now: time.Now}, entries: map[string]*entry{"settling": ring, "other": other}, tombs: map[string]map[string]*tomb{}, changed: make(chan struct{})}
	first := make(chan *tomb)
	go func() { tr.mu.Lock(); b := tr.unansweredLocked(ring, "no_answer"); tr.mu.Unlock(); first <- b }()
	<-engine.entered
	done := make(chan bool)
	go func() {
		ok := tr.Forwards("other", "another-callee") && len(tr.Invitations("another-callee")) == 1 && len(tr.Invitations("callee")) == 0
		tr.mu.Lock()
		tr.settledLocked(other, "test")
		tr.mu.Unlock()
		done <- ok
	}()
	select {
	case ok := <-done:
		if !ok {
			t.Fatal("the other call was not routed or listed, or the settling ring was still listed")
		}
	case <-time.After(time.Second):
		t.Fatal("a stalled deposit held up another call")
	}
	second := make(chan *tomb)
	go func() { tr.mu.Lock(); b := tr.unansweredLocked(ring, "hangup"); tr.mu.Unlock(); second <- b }()
	close(engine.release)
	a, b := <-first, <-second
	if a != b || a.deposit.Sequence != 1 || len(engine.missed) != 1 {
		t.Fatalf("two settlements of one ring: %p %p, %d missed-call writes", a, b, len(engine.missed))
	}
}

// missedWrites counts missed-call writes.
type missedWrites struct {
	Engine
	writes chan string
}

func (e missedWrites) RecordMissed(_, _, callID, _ string) error {
	e.writes <- callID
	return nil
}

// An owed missed-call write is retried only while its tombstone lives.
func TestAMissedCallRetryEndsWithItsTombstone(t *testing.T) {
	now := time.Now()
	engine := missedWrites{writes: make(chan string, 2)}
	owed := func(id string, until time.Time) *tomb {
		return &tomb{until: until, disposition: DispositionUnanswered, retryAt: now.Add(-time.Second), ring: ringFacts{"caller", "callee", id, "no_answer"}}
	}
	expired, live := owed("expired", now.Add(-time.Second)), owed("live", now.Add(time.Minute))
	tr := &Trunk{opt: Options{Engine: engine, now: func() time.Time { return now }}, peers: map[string]*peer{}, entries: map[string]*entry{}, tombs: map[string]map[string]*tomb{"peer": {"expired": expired, "live": live}}}
	tr.maintain()
	if id := <-engine.writes; id != "live" {
		t.Fatalf("retried %s", id)
	}
	expired.deposit = &protocol.MessageDeposit{Outcome: "deposited", Sequence: 7}
	tr.mu.Lock()
	got := tr.replayLocked(expired)
	gone := tr.tombLocked("peer", "expired")
	tr.mu.Unlock()
	if got.Disposition != DispositionNone || got.MessageDeposit != nil || gone != nil {
		t.Fatalf("an expired tombstone replayed %+v, still held: %v", got, gone != nil)
	}
	select {
	case id := <-engine.writes:
		t.Fatalf("retried %s after its tombstone expired", id)
	case <-time.After(500 * time.Millisecond):
	}
}
