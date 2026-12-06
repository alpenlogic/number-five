package calls

import (
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alpenlogic/number-five/internal/cdr"
	"github.com/alpenlogic/number-five/internal/protocol"
)

// capture is an Accounting sink that keeps what it is given.
type capture struct {
	mu      sync.Mutex
	records []cdr.Record
	refuse  bool
}

func (c *capture) Submit(r cdr.Record) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.records = append(c.records, r)
	return !c.refuse
}

func (c *capture) of(t *testing.T, callID string) map[cdr.Type][]cdr.Record {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	out := map[cdr.Type][]cdr.Record{}
	for _, r := range c.records {
		if err := r.Validate(); err != nil {
			t.Fatalf("emitted an invalid record %+v: %v", r, err)
		}
		if r.CallID == callID {
			out[r.Type] = append(out[r.Type], r)
		}
	}
	return out
}

func accountedStore(t *testing.T, sink *capture) *Store {
	t.Helper()
	s, _ := accountedStoreWithClock(t, sink)
	return s
}

func accountedStoreWithClock(t *testing.T, sink *capture) (*Store, *testClock) {
	t.Helper()
	clock := &testClock{now: time.Date(2026, 10, 29, 1, 0, 0, 0, time.UTC)}
	s, err := New(Config{Directory: t.TempDir(), MaxMessageBytes: 4096, Accounting: sink, InstanceID: "instance-1", SwitchID: "d7q2m9x4d1f8a", now: clock.Now})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s, clock
}

func TestAccountingNeedsItsIdentity(t *testing.T) {
	if _, err := New(Config{Directory: t.TempDir(), MaxMessageBytes: 4096, Accounting: &capture{}}); err == nil {
		t.Fatal("accounting accepted without an instance or switch ID")
	}
}

func TestATwoPartyCallIsAttemptedEstablishedOnceAndSummarized(t *testing.T) {
	sink := &capture{}
	s := accountedStore(t, sink)
	st, err := s.Create("A", protocol.Dial{DestinationVN: "B"})
	if err != nil {
		t.Fatal(err)
	}
	id := st.CallID
	say(s, id, "A", "pre", "spoken before the answer")
	s.Answer(id, "B")
	s.Answer(id, "B") // an answer retry is not a second establishment
	say(s, id, "B", "m1", "hello")
	say(s, id, "B", "m1", "hello") // a retry is not a second message
	say(s, id, "A", "m2", "bye")
	s.Leave(id, "A")
	got := sink.of(t, id)
	if len(got[cdr.Attempt]) != 1 || len(got[cdr.Establishment]) != 1 || len(got[cdr.Termination]) != 1 {
		t.Fatalf("records %v", got)
	}
	end := got[cdr.Termination][0]
	if end.Owner != "instance-1" || end.Outcome != "hangup" || end.Completeness != cdr.Complete ||
		end.SetupAt.IsZero() || end.EstablishedAt != got[cdr.Establishment][0].OccurredAt || !end.EndedAt.After(end.EstablishedAt) {
		t.Fatalf("termination %+v", end)
	}
	want := int64(len("spoken before the answer") + len("hello") + len("bye"))
	if end.Totals.Messages != 3 || end.Totals.PayloadBytes != want {
		t.Fatalf("totals %+v; want 3 messages, %d bytes", end.Totals, want)
	}
	if len(end.Connections) != 2 || end.Connections[0].VN != "A" || end.Connections[1].VN != "B" ||
		end.Connections[0].LeftAt.IsZero() || end.Connections[0].Reason != "hangup" || end.Connections[1].Reason != "call_ended" {
		t.Fatalf("intervals %+v", end.Connections)
	}
}

func TestAnUnansweredCallHasNoEstablishment(t *testing.T) {
	sink := &capture{}
	s := accountedStore(t, sink)
	st, _ := s.Create("A", protocol.Dial{DestinationVN: "B"})
	s.Leave(st.CallID, "A")
	got := sink.of(t, st.CallID)
	if len(got[cdr.Attempt]) != 1 || len(got[cdr.Establishment]) != 0 || len(got[cdr.Termination]) != 1 {
		t.Fatalf("records %v", got)
	}
	if end := got[cdr.Termination][0]; !end.EstablishedAt.IsZero() || len(end.Connections) != 1 {
		t.Fatalf("termination %+v", end)
	}
}

func TestBridgedConnectionsAreSeparateIntervals(t *testing.T) {
	sink := &capture{}
	s := accountedStore(t, sink)
	id := connectPair(t, s, "A", "B")
	first := bridge(t, s, id, "A", "C", "c-1", "")
	s.AnswerInvitation(id, "C", "c-1") // a retry is no new interval
	s.Disconnect(id, "A", first.ConnectionID)
	second := bridge(t, s, id, "A", "C", "c-2", "")
	s.Leave(id, "C")
	s.Leave(id, "B")
	got := sink.of(t, id)
	if len(got[cdr.Establishment]) != 1 {
		t.Fatalf("bridging was counted as establishment: %v", got[cdr.Establishment])
	}
	var c []cdr.Connection
	for _, conn := range got[cdr.Termination][0].Connections {
		if conn.VN == "C" {
			c = append(c, conn)
		}
	}
	if len(c) != 2 || c[0].ConnectionID != first.ConnectionID || c[0].BridgedBy != "A" || c[0].Reason != "disconnected" ||
		c[1].ConnectionID != second.ConnectionID || c[1].Reason != "hangup" || c[1].LeftAt.IsZero() {
		t.Fatalf("C's intervals %+v", c)
	}
}

func TestTheIntervalCapMarksAccountingPartialOnly(t *testing.T) {
	sink := &capture{}
	s, clock := accountedStoreWithClock(t, sink)
	id := connectPair(t, s, "A", "B")
	for i := range cdr.MaxConnections {
		if i%32 == 31 {
			// Settled invitations are retry identities until the window ends.
			clock.Advance(DefaultReceiptTTL)
			s.Status(id, "A")
			s.Status(id, "B")
			s.sweep(clock.Now())
		}
		st := bridge(t, s, id, "A", "C", fmt.Sprintf("c-%d", i), "")
		if _, err := s.Disconnect(id, "A", st.ConnectionID); err != nil {
			t.Fatal(err)
		}
	}
	// The call goes on past the cap.
	if _, err := say(s, id, "B", "after", "still talking"); err != nil {
		t.Fatalf("the call stopped at the accounting cap: %v", err)
	}
	s.Leave(id, "A")
	end := sink.of(t, id)[cdr.Termination][0]
	if end.Completeness != cdr.Partial || len(end.Connections) != cdr.MaxConnections || end.Totals.Messages != 1 {
		t.Fatalf("termination completeness %s, %d intervals, totals %+v", end.Completeness, len(end.Connections), end.Totals)
	}
}

func TestAFailedCallIsTerminatedPartially(t *testing.T) {
	sink := &capture{}
	s := accountedStore(t, sink)
	id := connectPair(t, s, "A", "B")
	callOf(s, id).journal.close()
	say(s, id, "A", "m", "x")
	say(s, id, "A", "m2", "y")
	ends := sink.of(t, id)[cdr.Termination]
	if len(ends) != 1 || ends[0].Outcome != "failed" || ends[0].Completeness != cdr.Partial {
		t.Fatalf("terminations %+v", ends)
	}
}

func TestARefusingSinkNeverAffectsTheCall(t *testing.T) {
	s := accountedStore(t, &capture{refuse: true})
	id := connectPair(t, s, "A", "B")
	if _, err := say(s, id, "A", "m", "x"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Leave(id, "A"); err != nil {
		t.Fatal(err)
	}
}

func TestRecordsCarryNoContent(t *testing.T) {
	sink := &capture{}
	s := accountedStore(t, sink)
	id := connectPair(t, s, "A", "B")
	say(s, id, "A", "secret-message-id", "secret payload text")
	s.Leave(id, "A")
	dump := fmt.Sprintf("%+v", sink.of(t, id))
	if strings.Contains(dump, "secret") {
		t.Fatalf("a record carried content: %s", dump)
	}
}
