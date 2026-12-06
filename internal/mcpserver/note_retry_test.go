package mcpserver

import (
	"strings"
	"testing"

	"github.com/alpenlogic/number-five/internal/onboarding"
)

func TestATrunkNoteFailureKeepsItsMessageID(t *testing.T) {
	for _, d := range []*onboarding.NoteDelivery{
		{Code: "too_large", Outcome: "refused", Err: &onboarding.TooLarge{}},
		{Code: "trunk_unavailable", Outcome: "not_sent", Text: "Not sent."},
		{Code: "trunk_delivery_unknown", Outcome: "unknown", Text: "Delivery unknown."},
	} {
		err := retryable(d, "note-1")
		if err == nil || !strings.Contains(err.Error(), "note-1") || strings.Contains(err.Error(), "outcome uncertain") {
			t.Fatalf("%s: %v", d.Outcome, err)
		}
	}
}
