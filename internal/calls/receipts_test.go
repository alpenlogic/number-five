package calls

import (
	"encoding/json"
	"errors"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alpenlogic/number-five/internal/protocol"
)

type testClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *testClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

// receiptStore has a 5-minute window and a controllable clock.
func receiptStore(t *testing.T, maxReceipts int) (*Store, *testClock) {
	t.Helper()
	clock := &testClock{now: time.Date(2026, 10, 25, 2, 0, 0, 0, time.UTC)}
	s, err := observedTestStore(t, Config{Directory: t.TempDir(), BufferBytes: 1 << 16, MaxMessageBytes: 4096, ReceiptTTL: 5 * time.Minute, MaxRecentReceipts: maxReceipts, now: clock.Now})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s, clock
}

func connected(t *testing.T, s *Store) string {
	t.Helper()
	st, err := s.Create("A", protocol.Dial{DestinationVN: "B"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Answer(st.CallID, "B"); err != nil {
		t.Fatal(err)
	}
	return st.CallID
}

func send(s *Store, id, vn, messageID, text string) (protocol.Event, error) {
	return s.Speak(id, vn, protocol.Message{Message: text, MessageID: messageID})
}

func messages(t *testing.T, s *Store, id string) int {
	t.Helper()
	evs, err := s.Events(t.Context(), id, "A", 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, e := range evs.Events {
		if e.Type == "MESSAGE" {
			n++
		}
	}
	return n
}

func TestRetryWithinWindowGetsCompactDuplicateAck(t *testing.T) {
	s, clock := receiptStore(t, 0)
	id := connected(t, s)
	first, err := send(s, id, "A", "u1", "hello")
	if err != nil || first.Duplicate || first.Message != "hello" {
		t.Fatalf("first send = %+v, %v; want the full event", first, err)
	}
	clock.Advance(4*time.Minute + 59*time.Second)
	ack, err := send(s, id, "A", "u1", "hello")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(ack)
	want := `{"callId":"` + id + `","sequence":` + jsonNumber(first.Sequence) + `,"committedAt":` + jsonTime(first.CommittedAt) + `,"messageId":"u1","duplicate":true}`
	if string(b) != want {
		t.Fatalf("duplicate ACK wire form\n got %s\nwant %s", b, want)
	}
	if messages(t, s, id) != 1 {
		t.Fatal("a retry within the window was delivered again")
	}
	if _, err := send(s, id, "A", "u1", "changed"); !errors.Is(err, ErrConflict) {
		t.Fatalf("changed text under a recent ID = %v; want ErrConflict", err)
	}
}

func TestRetryAfterWindowIsAcceptedAsNewAndRetriesDoNotExtendIt(t *testing.T) {
	s, clock := receiptStore(t, 0)
	id := connected(t, s)
	first, err := send(s, id, "A", "u1", "hello")
	if err != nil {
		t.Fatal(err)
	}
	clock.Advance(4 * time.Minute)
	if ack, err := send(s, id, "A", "u1", "hello"); err != nil || !ack.Duplicate {
		t.Fatalf("retry at 4m = %+v, %v", ack, err)
	}
	clock.Advance(time.Minute) // 5m after first acceptance, despite the 4m retry
	again, err := send(s, id, "A", "u1", "hello")
	if err != nil || again.Duplicate || again.Sequence <= first.Sequence {
		t.Fatalf("send after the window = %+v, %v; want a new message (documented limit)", again, err)
	}
	if messages(t, s, id) != 2 {
		t.Fatal("expired retry was not accepted as a new message")
	}
}

func TestLongCallHasNoLifetimeMessageLimit(t *testing.T) {
	s, clock := receiptStore(t, 64)
	id := connected(t, s)
	// Far more messages than the receipt capacity, spread over a simulated
	// week: receipts expire and the call never has to redial.
	for i := range 1000 {
		who := []string{"A", "B"}[i%2]
		if _, err := send(s, id, who, "m"+strings.Repeat("x", i%7)+string(rune('a'+i%26))+jsonNumber(uint64(i)), "msg"); err != nil {
			t.Fatalf("message %d: %v", i, err)
		}
		clock.Advance(10 * time.Minute)
	}
	if n := s.receipts.Load(); n > 2 {
		t.Fatalf("%d receipts retained; expired ones must be released", n)
	}
}

func TestCapacityRefusesNewSendsButKeepsUnexpiredRetries(t *testing.T) {
	s, clock := receiptStore(t, 2)
	id := connected(t, s)
	other := connected(t, s)
	if _, err := send(s, id, "A", "u1", "one"); err != nil {
		t.Fatal(err)
	}
	if _, err := send(s, other, "A", "u2", "two"); err != nil {
		t.Fatal(err)
	}
	before, _ := s.Status(id, "A")
	if _, err := send(s, id, "B", "u3", "three"); !errors.Is(err, ErrOverloaded) {
		t.Fatalf("new send at capacity = %v; want ErrOverloaded", err)
	}
	after, _ := s.Status(id, "A")
	if after.LastSequence != before.LastSequence {
		t.Fatal("a refused send advanced the sequence")
	}
	if ack, err := send(s, id, "A", "u1", "one"); err != nil || !ack.Duplicate {
		t.Fatalf("unexpired retry at capacity = %+v, %v; want a duplicate ACK", ack, err)
	}
	// Once the idle call's receipt expires, capacity is reclaimed on demand
	// rather than waiting for the background sweep.
	clock.Advance(5 * time.Minute)
	if _, err := send(s, id, "B", "u3", "three"); err != nil {
		t.Fatalf("send after expiry freed capacity = %v", err)
	}
}

func TestSweeperReleasesIdleCallReceipts(t *testing.T) {
	s, clock := receiptStore(t, 0)
	for range 3 {
		if _, err := send(s, connected(t, s), "A", "u", "x"); err != nil {
			t.Fatal(err)
		}
	}
	clock.Advance(5 * time.Minute)
	s.sweep(clock.Now())
	if n := s.receipts.Load(); n != 0 {
		t.Fatalf("%d receipts left after sweeping expired ones", n)
	}
}

func TestConcurrentRetriesCommitOnce(t *testing.T) {
	s, _ := receiptStore(t, 0)
	id := connected(t, s)
	var wg sync.WaitGroup
	seqs := make(chan uint64, 32)
	for range 32 {
		wg.Go(func() {
			e, err := send(s, id, "A", "same", "payload")
			if err != nil {
				t.Error(err)
				return
			}
			seqs <- e.Sequence
		})
	}
	wg.Wait()
	close(seqs)
	first := uint64(0)
	for seq := range seqs {
		if first == 0 {
			first = seq
		}
		if seq != first {
			t.Fatalf("concurrent retries reported sequences %d and %d", first, seq)
		}
	}
	if messages(t, s, id) != 1 {
		t.Fatal("concurrent retries committed more than once")
	}
}

func TestCommittedEventEncodingIsUnchanged(t *testing.T) {
	// The omit tags that shape the compact ACK must not change a committed
	// event's bytes, which the development journal stores.
	at := time.Date(2026, 10, 25, 2, 0, 0, 0, time.UTC)
	e := protocol.Event{CallID: "c", RunID: "r", Sequence: 4, Type: "MESSAGE", SourceVN: "A", StartTimestamp: at, EndTimestamp: at, ReceivedAt: at, CommittedAt: at, Message: "m", MessageID: "i"}
	b, _ := json.Marshal(e)
	want := `{"callId":"c","runId":"r","sequence":4,"type":"MESSAGE","sourceVN":"A","startTimestamp":"2026-10-25T02:00:00Z","endTimestamp":"2026-10-25T02:00:00Z","receivedAt":"2026-10-25T02:00:00Z","committedAt":"2026-10-25T02:00:00Z","message":"m","messageId":"i"}`
	if string(b) != want {
		t.Fatalf("committed event encoding changed\n got %s\nwant %s", b, want)
	}
}

func jsonNumber(n uint64) string  { b, _ := json.Marshal(n); return string(b) }
func jsonTime(t time.Time) string { b, _ := json.Marshal(t); return string(b) }

func TestConcurrentSendersNeverOvershootCapacity(t *testing.T) {
	const capacity = 8
	s, _ := receiptStore(t, capacity)
	ids := make([]string, 16)
	for i := range ids {
		ids[i] = connected(t, s)
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	accepted := 0
	for i, id := range ids {
		for j := range 4 {
			wg.Go(func() {
				_, err := send(s, id, "A", jsonNumber(uint64(i*10+j)), "x")
				if err == nil {
					mu.Lock()
					accepted++
					mu.Unlock()
				} else if !errors.Is(err, ErrOverloaded) {
					t.Error(err)
				}
			})
		}
	}
	wg.Wait()
	if accepted != capacity || s.receipts.Load() != capacity {
		t.Fatalf("accepted %d, accounted %d; want exactly the capacity %d", accepted, s.receipts.Load(), capacity)
	}
}

func fill(r *receipts, from, n int, expires time.Time) {
	for i := from; i < from+n; i++ {
		r.add(receiptKeyFor("d7q2m9x4d1f8a:00000000-0000-4000-8000-000000000001", jsonNumber(uint64(i))), receipt{sequence: uint64(i), expires: expires})
	}
}

func TestDrainedReceiptsReleaseTheirMemory(t *testing.T) {
	at := time.Date(2026, 10, 25, 2, 0, 0, 0, time.UTC)
	var r receipts
	fill(&r, 0, 20_000, at)
	if got := r.prune(at); got != 20_000 {
		t.Fatalf("pruned %d", got)
	}
	if r.byKey != nil || r.order != nil || r.peak != 0 {
		t.Fatalf("drained window kept map=%v order cap=%d peak=%d", r.byKey != nil, cap(r.order), r.peak)
	}
}

func TestSparseReceiptsCompactAfterABurst(t *testing.T) {
	at := time.Date(2026, 10, 25, 2, 0, 0, 0, time.UTC)
	var r receipts
	fill(&r, 0, 20_000, at)
	fill(&r, 20_000, 100, at.Add(time.Minute))
	r.prune(at)
	if len(r.byKey) != 100 || r.peak != 100 || cap(r.order) > 200 {
		t.Fatalf("after the burst expired: live %d, peak %d, FIFO cap %d; want them sized to 100", len(r.byKey), r.peak, cap(r.order))
	}
	// A churning window that stays small keeps a proportional footprint.
	for i := range 1_000 {
		at = at.Add(time.Minute)
		fill(&r, 30_000+i*10, 10, at.Add(time.Minute))
		r.prune(at)
		if cap(r.order) > 4*max(r.peak, compactMin) || r.peak > 4*max(len(r.byKey), compactMin) {
			t.Fatalf("round %d: live %d, peak %d, FIFO cap %d", i, len(r.byKey), r.peak, cap(r.order))
		}
	}
	for k := range r.byKey {
		if !slices.Contains(r.order, k) {
			t.Fatal("compaction lost FIFO order for a live receipt")
		}
	}
}

// TestExpiredReceiptsLeaveNoHeap is the review regression: two caches each
// fill 20,000 receipts, then all expire. Before compaction the empty maps
// retained about 7 MiB with no live receipt.
func TestExpiredReceiptsLeaveNoHeap(t *testing.T) {
	at := time.Date(2026, 10, 25, 2, 0, 0, 0, time.UTC)
	before := heapInUse()
	caches := make([]receipts, 2)
	for i := range caches {
		fill(&caches[i], i*20_000, 20_000, at)
	}
	full := heapInUse() - before
	for i := range caches {
		caches[i].prune(at)
	}
	left := heapInUse() - before
	t.Logf("40,000 receipts: %.1f KiB held, %.1f KiB after expiry", float64(full)/1024, float64(left)/1024)
	if left > 64<<10 {
		t.Fatalf("expired receipts kept %d of %d bytes", left, full)
	}
	runtime.KeepAlive(caches)
}
