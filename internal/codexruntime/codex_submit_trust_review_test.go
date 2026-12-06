package codexruntime

import (
	"context"
	"encoding/json"
	"strings"
	"sync/atomic"
	"testing"
)

func TestReviewTrustRemovalDuringThreadReadWithholdsText(t *testing.T) {
	var trusted atomic.Bool
	trusted.Store(true)
	f := &fakeAppServer{answer: host("idle", map[string]func(json.RawMessage) any{
		"thread/read": func(json.RawMessage) any {
			trusted.Store(false)
			return map[string]any{"thread": map[string]any{"id": threadA, "status": map[string]any{"type": "idle"}}}
		},
	})}
	startFake(t, f)
	q := Queue{Socket: f.socket, Thread: func() string { return threadA }, Submit: selfHost(t).Submit,
		Guard: func() error { return nil }, Trusted: func(string) (bool, error) { return trusted.Load(), nil }}
	if err := q.Deliver(context.Background(), "PRIVATE-REVIEW-MARKER", map[string]string{"kind": "note", "from": "peer"}); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	data := append([]byte(nil), f.params["thread/queue/add"]...)
	f.mu.Unlock()
	if len(data) == 0 {
		t.Fatal("fixture never submitted a hint")
	}
	if strings.Contains(string(data), "PRIVATE-REVIEW-MARKER") {
		t.Fatal("text was submitted after trust was removed during the host's blocking thread/read")
	}
}
