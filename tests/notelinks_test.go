package tests

import (
	"testing"

	"github.com/alpenlogic/number-five/internal/protocol"
)

// A note names its call only when sender and recipient were both on it; the
// recipient sees the link in its own view of the call, and the sender's reply
// never says whether a link was made.
func TestHTTPNoteLinksToACallOnlyBetweenItsParties(t *testing.T) {
	requireDevelopmentTracing(t)
	f := setup(t)
	const a, b = "d7q2m9x4d1f8a:00000000-0000-4000-8000-000000000001", "d7q2m9x4d1f8a:00000000-0000-4000-8000-000000000002"
	var st protocol.Status
	if status := httpJSON(t, f, "test-secret-A", "POST", "/calls", protocol.Dial{DestinationVN: b}, &st); status != 200 {
		t.Fatalf("dial: %d", status)
	}
	if status := httpJSON(t, f, "test-secret-B", "POST", "/calls/"+st.CallID+"/answer", nil, nil); status != 200 {
		t.Fatalf("answer: %d", status)
	}
	note := func(credential, to, id, callID string) protocol.ContactMessage {
		t.Helper()
		var m protocol.ContactMessage
		if status := httpJSON(t, f, credential, "POST", "/messages", protocol.ContactRequest{DestinationVN: to, MessageID: id, Message: "about our call", CallID: callID}, &m); status != 200 {
			t.Fatalf("note %s: %d", id, status)
		}
		if m.CallID != "" {
			t.Fatalf("note %s reply reveals the link: %+v", id, m)
		}
		return m
	}
	linked := note("test-secret-A", b, "n-linked", st.CallID)
	note("test-secret-A", b, "n-linked", st.CallID) // a retry links once
	unknown := note("test-secret-A", b, "n-unknown", "no-such-call")
	// B's own view shows the one link; A's view shows none.
	var bView, aView protocol.Status
	httpJSON(t, f, "test-secret-B", "GET", "/calls/"+st.CallID, nil, &bView)
	httpJSON(t, f, "test-secret-A", "GET", "/calls/"+st.CallID, nil, &aView)
	if len(bView.Notes) != 1 || bView.Notes[0] != (protocol.NoteLink{DestinationVN: b, InboxSequence: linked.Sequence}) {
		t.Fatalf("B's notes %+v; want the one linked note", bView.Notes)
	}
	if len(aView.Notes) != 0 {
		t.Fatalf("A sees B's note links: %+v", aView.Notes)
	}
	// B's inbox keeps the call ID only on the linked note.
	var box protocol.Inbox
	httpJSON(t, f, "test-secret-B", "GET", "/inbox?after=0", nil, &box)
	for _, m := range box.Messages {
		want := ""
		if m.Sequence == linked.Sequence {
			want = st.CallID
		}
		if m.Sequence == unknown.Sequence || m.Sequence == linked.Sequence {
			if m.CallID != want {
				t.Fatalf("inbox note #%d callId %q; want %q", m.Sequence, m.CallID, want)
			}
		}
	}
	// After the end, the kept call still links notes between its parties,
	// and the link outlives nothing: the note itself stays in the inbox.
	httpJSON(t, f, "test-secret-A", "DELETE", "/calls/"+st.CallID+"/participants/me", nil, nil)
	after := note("test-secret-B", a, "n-after", st.CallID)
	httpJSON(t, f, "test-secret-A", "GET", "/calls/"+st.CallID, nil, &aView)
	if !aView.Ended || len(aView.Notes) != 1 || aView.Notes[0].InboxSequence != after.Sequence {
		t.Fatalf("A's view of the ended call: %+v", aView)
	}
}
