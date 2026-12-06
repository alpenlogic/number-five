package tests

import (
	"fmt"
	"testing"
	"time"

	"github.com/alpenlogic/number-five/internal/calls"
	"github.com/alpenlogic/number-five/internal/inbox"
	"github.com/alpenlogic/number-five/internal/protocol"
	"github.com/alpenlogic/number-five/internal/transport/rest"
)

// Over plain HTTP: an unanswered dial's message reaches the callee's inbox as
// the caller's note, the end reports it, and a retried dial with the same
// messageId (a lost response, so a new call) deposits once.
func TestHTTPDialMessageReachesTheInboxOnce(t *testing.T) {
	requireDevelopmentTracing(t)
	const a, b = "d7q2m9x4d1f8a:00000000-0000-4000-8000-000000000001", "d7q2m9x4d1f8a:00000000-0000-4000-8000-000000000002"
	dir := t.TempDir()
	contacts, err := inbox.New(inbox.Config{Directory: dir, MaxMessageBytes: 16384})
	if err != nil {
		t.Fatal(err)
	}
	s, err := calls.New(calls.Config{Directory: dir, MaxMessageBytes: 16384, DepositDialMessage: func(caller, callee string, m protocol.DialMessage) (uint64, error) {
		note, err := contacts.Post(caller, protocol.ContactRequest{DestinationVN: callee, MessageID: m.MessageID, Message: m.Message})
		return note.Sequence, err
	}})
	if err != nil {
		t.Fatal(err)
	}
	h := (&rest.Server{Store: s, Inbox: contacts, Credentials: map[string]string{a: "test-secret-A", b: "test-secret-B"}, MaxWait: time.Second, MaxBody: 100000}).Handler()
	server := startHTTP(t, h)
	t.Cleanup(func() { _ = s.Close(); server.Close(); _ = contacts.Close() })
	f := &fixture{server: server}

	dial := protocol.Dial{DestinationVN: b, Message: &protocol.DialMessage{MessageID: "review-130", Message: "PR 130 is ready for review"}}
	sequences := []uint64{}
	for attempt := range 2 {
		var st protocol.Status
		if status := httpJSON(t, f, "test-secret-A", "POST", "/calls", dial, &st); status != 200 {
			t.Fatalf("dial %d: %d", attempt, status)
		}
		if status := httpJSON(t, f, "test-secret-A", "DELETE", "/calls/"+st.CallID+"/participants/me", nil, nil); status != 200 {
			t.Fatalf("hangup %d: %d", attempt, status)
		}
		var evs protocol.Events
		if status := httpJSON(t, f, "test-secret-A", "GET", fmt.Sprintf("/calls/%s/events?after=0&waitMs=0", st.CallID), nil, &evs); status != 200 || !evs.Ended {
			t.Fatalf("caller's read of the ended call %d: %d %+v", attempt, status, evs)
		}
		end := evs.Events[len(evs.Events)-1]
		if end.Type != "CALL_ENDED" || end.MessageDeposit == nil || end.MessageDeposit.Outcome != "deposited" {
			t.Fatalf("end %d: %+v; want the message deposited", attempt, end)
		}
		sequences = append(sequences, end.MessageDeposit.Sequence)
	}
	var box protocol.Inbox
	if status := httpJSON(t, f, "test-secret-B", "GET", "/inbox?after=0", nil, &box); status != 200 {
		t.Fatalf("inbox: %d", status)
	}
	notes := 0
	for _, m := range box.Messages {
		if m.Type == "CONTACT_MESSAGE" {
			notes++
			if m.SourceVN != a || m.MessageID != "review-130" || m.Message != "PR 130 is ready for review" {
				t.Fatalf("deposited note %+v", m)
			}
		}
	}
	if notes != 1 || sequences[0] != sequences[1] {
		t.Fatalf("%d notes, sequences %v; want one note reported twice", notes, sequences)
	}
}
