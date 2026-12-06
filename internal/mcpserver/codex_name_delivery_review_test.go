package mcpserver

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/alpenlogic/number-five/internal/onboarding"
	"github.com/alpenlogic/number-five/internal/protocol"
)

func TestCodexFirstCallUsesCurrentHolderNameWithoutTrustingCaller(t *testing.T) {
	const peer = "d7q2m9x4d1f8a:00000000-0000-4000-8000-000000000001"
	for _, claimed := range []string{"", "blocked-caller-claim"} {
		t.Run(claimed, func(t *testing.T) {
			recorder := &ringRecorder{}
			r := NewRinger(nil)
			r.conn = recorder
			close(r.ready)
			r.Trust = func() (map[string]bool, map[string]string, error) {
				return nil, map[string]string{peer: "Reviewer"}, nil
			}
			g := &ringRounds{r: r}
			trusted := func(vn string) (bool, error) { set, err := g.trustNow(context.Background()); return set[vn], err }
			p := onboarding.Pending{Invitations: []protocol.Status{{CallID: "c1", Caller: peer, CallerName: claimed}}}
			var last uint64
			if err := ringPending(context.Background(), r, p, map[string]bool{}, &last, trusted); err != nil {
				t.Fatal(err)
			}
			if len(recorder.notifications) != 1 {
				t.Fatalf("got %d rings", len(recorder.notifications))
			}
			var out struct {
				Content string            `json:"content"`
				Meta    map[string]string `json:"meta"`
			}
			if err := json.Unmarshal(recorder.notifications[0], &out); err != nil {
				t.Fatal(err)
			}
			if out.Meta["from"] != peer || out.Meta["from_name"] != "Reviewer" || !strings.Contains(out.Content, "Reviewer ("+peer+")") {
				t.Fatalf("first call must use the current holder alias in both content and metadata: %s", recorder.notifications[0])
			}
			if strings.Contains(string(recorder.notifications[0]), "blocked-caller-claim") {
				t.Fatal("holder name must not trust a caller's self-claim")
			}
		})
	}
}
