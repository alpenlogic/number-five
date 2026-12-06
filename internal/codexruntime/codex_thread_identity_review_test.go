package codexruntime

import (
	"encoding/json"
	"strings"
	"testing"
)

// Review regression (Codex, PR #115): a thread/read answer for another
// thread must not qualify the bound one.
func TestReviewLoadedCheckRequiresMatchingThreadIdentity(t *testing.T) {
	f := &fakeAppServer{answer: host("idle", map[string]func(json.RawMessage) any{"thread/read": func(json.RawMessage) any {
		return map[string]any{"thread": map[string]any{"id": threadB, "status": map[string]any{"type": "idle"}}}
	}})}
	startFake(t, f)
	if sent, err := submit(t, selfHost(t), f, nil); sent || err == nil || strings.Contains(f.sent(), "thread/queue/add") {
		t.Fatalf("host response for a different thread qualified the target: %v %v", sent, err)
	}
}
