package calls

import (
	"fmt"
	"testing"
	"time"
)

func TestCodexReviewNoteLinksForgetExpiredParticipants(t *testing.T) {
	s, clock := receiptStore(t, 0)
	id := connectPair(t, s, "A", "B")
	for i := 0; i < 40; i++ {
		guest := fmt.Sprintf("guest-%d", i)
		bridge(t, s, id, "A", guest, fmt.Sprintf("invite-%d", i), "")
		s.LinkNote(id, "A", guest, uint64(i+1))
		if _, err := s.Leave(id, guest); err != nil {
			t.Fatal(err)
		}
	}
	clock.Advance(6 * time.Minute) // old memberships expire; A/B leases still live
	s.sweep(clock.Now())
	c := callOf(s, id)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.knows("guest-0") {
		t.Fatal("fixture did not expire the old membership")
	}
	if len(c.notes["guest-0"]) != 0 {
		t.Fatalf("forgotten guest still has note links: %d recipient buckets retained with only %d live members", len(c.notes), len(c.members))
	}
}
