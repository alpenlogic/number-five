package calls

import (
	"testing"
)

// Only two VNs on the call (connected, or kept for after the end) may link
// a note to it; a stranger, a departed party, or a released call may not.
func TestNoteLinkableOnlyBetweenTheCallsParties(t *testing.T) {
	s, clock := receiptStore(t, 0)
	id := connectPair(t, s, "A", "B")
	for _, c := range []struct {
		from, to string
		want     bool
	}{{"A", "B", true}, {"B", "A", true}, {"A", "Z", false}, {"Z", "B", false}, {"A", "A", false}} {
		if got := s.NoteLinkable(id, c.from, c.to); got != c.want {
			t.Errorf("live %s->%s: %v; want %v", c.from, c.to, got, c.want)
		}
	}
	if s.NoteLinkable("no-such-call", "A", "B") {
		t.Error("a missing call was linkable")
	}
	s.LinkNote(id, "A", "B", 7)
	s.LinkNote(id, "A", "B", 7)
	s.LinkNote(id, "Z", "B", 8) // not a party: ignored
	if st, _ := s.Status(id, "B"); len(st.Notes) != 1 || st.Notes[0].InboxSequence != 7 {
		t.Fatalf("B's links %+v; want only #7, once", st.Notes)
	}
	if st, _ := s.Status(id, "A"); len(st.Notes) != 0 {
		t.Fatalf("A sees B's links: %+v", st.Notes)
	}
	if _, err := s.Leave(id, "A"); err != nil {
		t.Fatal(err)
	}
	if got := s.NoteLinkable(id, "B", "A"); got != DevelopmentTracing {
		t.Fatalf("ended call linkable %v; want %v (kept only with development tracing)", got, DevelopmentTracing)
	}
	clock.Advance(DefaultCallContextIdle)
	s.sweep(clock.Now())
	if s.NoteLinkable(id, "B", "A") {
		t.Fatal("a released call was linkable")
	}
}

// A call keeps at most maxCallNoteLinks links across its recipients.
func TestNoteLinksAreBoundedPerCall(t *testing.T) {
	s, _ := receiptStore(t, 0)
	id := connectPair(t, s, "A", "B")
	bridge(t, s, id, "A", "C", "invite-c", "")
	seq := uint64(0)
	for _, to := range []string{"B", "C"} {
		for range maxNoteLinks {
			seq++
			s.LinkNote(id, "A", to, seq)
		}
	}
	s.LinkNote(id, "B", "A", seq+1)
	if st, _ := s.Status(id, "A"); len(st.Notes) != 0 {
		t.Fatalf("A got %d links beyond the call's budget", len(st.Notes))
	}
	if st, _ := s.Status(id, "C"); len(st.Notes) != maxNoteLinks {
		t.Fatalf("C has %d links; want %d", len(st.Notes), maxNoteLinks)
	}
}
