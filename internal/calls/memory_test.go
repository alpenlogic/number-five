package calls

import (
	"crypto/sha256"
	"fmt"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/alpenlogic/number-five/internal/protocol"
)

// Heap measurements for phase 2 sizing. They inform owner decisions; they are
// not capacity claims. Run with NUMBER_FIVE_MEASURE=1 go test -run Measure -v.

func heapInUse() int64 {
	runtime.GC()
	runtime.GC()
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return int64(m.HeapAlloc)
}

// retained reports a signed heap delta; a non-positive one is noise, not a
// result, so it fails the measurement rather than printing a wrapped value.
func retained(t *testing.T, before, after int64) float64 {
	t.Helper()
	if after <= before {
		t.Fatalf("inconclusive sample: heap delta %d bytes", after-before)
	}
	return float64(after - before)
}

func measureOnly(t *testing.T) {
	if os.Getenv("NUMBER_FIVE_MEASURE") != "1" {
		t.Skip("measurement; set NUMBER_FIVE_MEASURE=1")
	}
}

// candidateReceipt is the proposed whole-call retry receipt: a digest of the
// message plus the original response metadata, no payload copy.
type candidateReceipt struct {
	digest               [sha256.Size]byte
	sequence             uint64
	received, committed  time.Time
	startStamp, endStamp time.Time
}

func TestMeasureReceiptHeap(t *testing.T) {
	measureOnly(t)
	for _, c := range []struct{ n, idLen int }{
		{32, 36}, {256, 36}, {1024, 36}, {4096, 36}, // UUID IDs
		{32, 128}, {256, 128}, {1024, 128}, {4096, 128}, // protocol maximum
	} {
		n, idLen := c.n, c.idLen
		before := heapInUse()
		receipts := make(map[string]candidateReceipt)
		for i := range n {
			id := fmt.Sprintf("%0*d", idLen, i) // retained as the map key
			receipts[id] = candidateReceipt{digest: sha256.Sum256([]byte(id)), sequence: uint64(i)}
		}
		d := retained(t, before, heapInUse())
		t.Logf("receipts: %4d with %3d-byte IDs, keys included -> %7.1f KiB, %.0f B each", n, idLen, d/1024, d/float64(n))
		runtime.KeepAlive(receipts)
	}
}

// TestMeasureCallHeap measures today's engine holding synthetic calls shaped
// after the day's live traffic (about 5.5 messages of ~935 B; the largest call
// had 11 messages, the largest message 4.8 KB). It uses the deployed settings:
// a 64 KiB replay buffer and 16 KiB maximum message. These are synthetic
// approximations, not heap profiles of real calls.
const (
	deployedBufferBytes     = 64 << 10
	deployedMaxMessageBytes = 16 << 10
)

func TestMeasureCallHeap(t *testing.T) {
	measureOnly(t)
	for _, shape := range []struct {
		name     string
		calls    int
		messages int
		size     int
	}{
		{"typical (6 x 1 KB)", 200, 6, 1000},
		{"synthetic large (12 x 2 KB)", 200, 12, 2000},
		{"long (100 x 1 KB)", 50, 100, 1000},
	} {
		s, err := New(Config{Directory: t.TempDir(), BufferBytes: deployedBufferBytes, MaxMessageBytes: deployedMaxMessageBytes})
		if err != nil {
			t.Fatal(err)
		}
		before := heapInUse()
		for c := range shape.calls {
			st, err := s.Create("d7q2m9x4d1f8a:00000000-0000-4000-8000-000000000001", protocol.Dial{DestinationVN: "d7q2m9x4d1f8a:00000000-0000-4000-8000-000000000002"})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.Answer(st.CallID, "d7q2m9x4d1f8a:00000000-0000-4000-8000-000000000002"); err != nil {
				t.Fatal(err)
			}
			for m := range shape.messages {
				who := []string{"d7q2m9x4d1f8a:00000000-0000-4000-8000-000000000001", "d7q2m9x4d1f8a:00000000-0000-4000-8000-000000000002"}[m%2]
				// A fresh string per message, as decoding a request allocates one.
				text := strings.Repeat(string(rune('a'+m%26)), shape.size)
				if _, err := s.Speak(st.CallID, who, protocol.Message{Message: text, MessageID: fmt.Sprintf("%d-%d", c, m)}); err != nil {
					t.Fatal(err)
				}
			}
		}
		perCall := retained(t, before, heapInUse()) / float64(shape.calls)
		payload := float64(shape.messages * shape.size)
		t.Logf("calls %-28s %4d calls, buffer %d KiB, max message %d KiB -> %.1f KiB per call (payload %.1f KiB, %.1fx)", shape.name, shape.calls, deployedBufferBytes>>10, deployedMaxMessageBytes>>10, perCall/1024, payload/1024, perCall/payload)
		s.Close()
	}
}

// TestMeasureRecentReceipts measures the implemented receipt cache (map plus
// expiry FIFO, at allocated capacity), not just its record size.
func TestMeasureRecentReceipts(t *testing.T) {
	measureOnly(t)
	for _, n := range []int{1_000, 20_000, DefaultMaxRecentReceipts} {
		before := heapInUse()
		var r receipts
		now := time.Now()
		for i := range n {
			r.add(receiptKeyFor("d7q2m9x4d1f8a:00000000-0000-4000-8000-000000000001", fmt.Sprintf("%036d", i)), receipt{sequence: uint64(i), committed: now, expires: now})
		}
		d := retained(t, before, heapInUse())
		t.Logf("recent receipts: %7d -> %8.1f KiB total, %.0f B each (map + FIFO)", n, d/1024, d/float64(n))
		runtime.KeepAlive(&r)
	}
}
