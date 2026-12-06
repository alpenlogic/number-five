package calls

import (
	"crypto/sha256"
	"time"
)

// Recent retry receipts: a short, server-timed window in which a repeated
// (sender, message ID) is acknowledged instead of delivered again. Receipts
// hold no payload, only a content digest for the reused-ID check, and expire
// from first acceptance; a retry never extends one. Calls have no lifetime
// message limit: memory is bounded by the window and the switch-wide cap.

type receiptKey [16]byte

type receipt struct {
	digest    [sha256.Size]byte
	sequence  uint64
	committed time.Time
	expires   time.Time
}

type receipts struct {
	byKey map[receiptKey]receipt
	order []receiptKey // acceptance order, so the oldest expire first
	peak  int          // most receipts held since byKey was allocated
}

// compactMin is the smallest peak worth compacting. Go maps never shrink and
// a re-sliced FIFO keeps its backing array, so after a burst drains the
// window is rebuilt at its live size instead of keeping the burst's memory.
const compactMin = 64

func receiptKeyFor(sender, messageID string) receiptKey {
	h := sha256.New()
	h.Write([]byte(sender))
	h.Write([]byte{0}) // VNs never contain NUL, so the split is unambiguous
	h.Write([]byte(messageID))
	var k receiptKey
	copy(k[:], h.Sum(nil))
	return k
}

func (r *receipts) find(k receiptKey) (receipt, bool) {
	got, ok := r.byKey[k]
	return got, ok
}

func (r *receipts) add(k receiptKey, v receipt) {
	if r.byKey == nil {
		r.byKey = map[receiptKey]receipt{}
	}
	r.byKey[k] = v
	r.order = append(r.order, k)
	r.peak = max(r.peak, len(r.byKey))
}

// prune drops receipts expired at now and returns how many it removed.
func (r *receipts) prune(now time.Time) int {
	n, removed := 0, 0
	for n < len(r.order) {
		k := r.order[n]
		if v, ok := r.byKey[k]; ok && v.expires.After(now) {
			break
		}
		if _, ok := r.byKey[k]; ok {
			delete(r.byKey, k)
			removed++ // count only real releases, so accounting stays exact
		}
		n++
	}
	if n > 0 {
		clear(r.order[:n])
		r.order = r.order[n:]
	}
	switch live := len(r.byKey); {
	case live == 0:
		*r = receipts{} // release a drained window entirely
	case r.peak >= compactMin && live*4 <= r.peak:
		r.compact()
	}
	return removed
}

// compact reallocates the map and FIFO at their live size. It runs only after
// at least three quarters of the peak expired, so its cost is amortized.
func (r *receipts) compact() {
	byKey := make(map[receiptKey]receipt, len(r.byKey))
	for k, v := range r.byKey {
		byKey[k] = v
	}
	r.byKey = byKey
	r.order = append([]receiptKey(nil), r.order...)
	r.peak = len(byKey)
}
