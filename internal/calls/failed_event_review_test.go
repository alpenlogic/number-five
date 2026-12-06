package calls

import (
	"errors"
	"github.com/alpenlogic/number-five/internal/protocol"
	"strings"
	"testing"
)

func TestCodexReviewRejectedEventDoesNotRevokeFinalReader(t *testing.T) {
	requireDevelopmentTracing(t)
	s := newStore(t, MinWindowBytes)
	st, err := s.Create("A", protocol.Dial{DestinationVN: "B"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Answer(st.CallID, "B"); err != nil {
		t.Fatal(err)
	}
	// Reject an invitation whose serialized name does not fit the window.
	if _, err := s.Invite(st.CallID, "A", protocol.Invite{DestinationVN: "C", InvitationID: "large"}, strings.Repeat("n", 2048)); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("expected event-size rejection, got %v", err)
	}
	if _, err := s.Leave(st.CallID, "A"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Status(st.CallID, "A"); err != nil {
		t.Fatalf("rejected event revoked ending caller A's retained read: %v", err)
	}
}
