package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/alpenlogic/number-five/internal/assignment"
	"github.com/alpenlogic/number-five/internal/claudeadapter"
	"github.com/alpenlogic/number-five/internal/onboarding"
)

// The prompt hook says by count what waits unprocessed, with no text, and
// says nothing when nothing waits or the chat does not hold the number.
func TestPromptSaysWhatIsWaitingByCountOnly(t *testing.T) {
	var busy atomic.Bool
	sw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/invitations":
			if busy.Load() {
				io.WriteString(w, `[{"callId":"c1","caller":"x:1","connected":{},"ended":false}]`)
			} else {
				io.WriteString(w, `[]`)
			}
		case "/inbox":
			if r.URL.Query().Get("after") != "7" {
				t.Errorf("read from cursor %q", r.URL.Query().Get("after"))
			}
			if busy.Load() {
				io.WriteString(w, `{"messages":[{"sequence":8,"type":"CONTACT_MESSAGE","sourceVN":"x:1","destinationVN":"x:2","messageId":"m","message":"secret plan"},{"sequence":9,"type":"MISSED_CALL","sourceVN":"x:1","destinationVN":"x:2","messageId":"missed-call:c0","message":"Missed call"}]}`)
			} else {
				io.WriteString(w, `{"messages":[]}`)
			}
		default:
			w.WriteHeader(404)
		}
	}))
	defer sw.Close()
	root := filepath.Join(t.TempDir(), "state")
	project, _ := assignment.CanonicalProject(t.TempDir())
	st, _ := assignment.Open(root)
	a, err := st.Begin(assignment.Request{VN: "d7q2m9x4d1f8a:00000000-0000-4000-8000-000000000002", ServiceURL: sw.URL,
		App: "claude", Project: project, Label: "dev", SessionMode: "exclusive", Ring: "waiter"})
	if err != nil {
		t.Fatal(err)
	}
	st.Apply(a.ID, a.Generation)
	st.Activate(a.ID, a.Generation)
	os.MkdirAll(a.StateDir, 0700)
	os.WriteFile(filepath.Join(a.StateDir, "identity.json"), []byte(`{"vn":"d7q2m9x4d1f8a:00000000-0000-4000-8000-000000000002","credential":"prompt-hook-secret"}`), 0600)
	os.WriteFile(filepath.Join(a.StateDir, "processed-cursors.json"), []byte(`{"inboxAfter":7,"calls":{}}`), 0600)
	os.WriteFile(filepath.Join(a.StateDir, "service.json"), []byte(`{"serviceURL":"`+sw.URL+`"}`), 0600)
	hook := func(session, event string) string {
		in, _ := json.Marshal(map[string]any{"session_id": session, "cwd": project, "prompt": "do the work"})
		var out bytes.Buffer
		if err := run([]string{"claude", event, "-root", root, "-assignment", claudeadapter.Ref(a)}, bytes.NewReader(in), &out, "/opt/v/bin"); err != nil {
			t.Fatalf("%s: %v", event, err)
		}
		return out.String()
	}
	busy.Store(true)
	if out := hook("stranger", "prompt"); out != "" {
		t.Fatalf("an unregistered chat was told: %s", out)
	}
	hook("chat-1", "start")
	var got struct {
		HookSpecificOutput struct{ HookEventName, AdditionalContext string }
	}
	// A running listener holds the waiter lock; the check still works.
	waiter, err := onboarding.OpenWaiter(onboarding.Config{StateDir: a.StateDir, SwitchURL: sw.URL})
	if err != nil {
		t.Fatal(err)
	}
	defer waiter.Close()
	out := hook("chat-1", "prompt")
	if err := json.Unmarshal([]byte(out), &got); err != nil || got.HookSpecificOutput.HookEventName != "UserPromptSubmit" {
		t.Fatalf("prompt output %q: %v", out, err)
	}
	text := got.HookSpecificOutput.AdditionalContext
	if !strings.Contains(text, "1 call ringing now, 1 missed call, 1 note") || !strings.Contains(text, "vphone_inbox") {
		t.Fatalf("summary: %s", text)
	}
	if strings.Contains(out, "secret plan") || strings.Contains(out, "prompt-hook-secret") {
		t.Fatalf("content or credential leaked: %s", out)
	}
	busy.Store(false)
	if out := hook("chat-1", "prompt"); out != "" {
		t.Fatalf("nothing waiting, yet told: %s", out)
	}
	// A chat that does not hold the exclusive number is never told.
	busy.Store(true)
	hook("chat-2", "start")
	if out := hook("chat-2", "prompt"); out != "" {
		t.Fatalf("a chat without the number was told: %s", out)
	}
}
