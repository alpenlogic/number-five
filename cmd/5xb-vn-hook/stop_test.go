package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alpenlogic/number-five/internal/assignment"
	"github.com/alpenlogic/number-five/internal/claudeadapter"
	"github.com/alpenlogic/number-five/internal/vnbind"
)

// The stop hook holds a turn once, only for a chat that holds the number and
// has no running listener, and names the exact command to start it again.
func TestStopKeepsTheListenerRunning(t *testing.T) {
	root := filepath.Join(t.TempDir(), "state")
	project, _ := assignment.CanonicalProject(t.TempDir())
	st, _ := assignment.Open(root)
	a, err := st.Begin(assignment.Request{VN: "d7q2m9x4d1f8a:00000000-0000-4000-8000-000000000001", ServiceURL: "http://127.0.0.1:9",
		App: "claude", Project: project, Label: "dev", SessionMode: "exclusive", Ring: "waiter"})
	if err != nil {
		t.Fatal(err)
	}
	st.Apply(a.ID, a.Generation)
	st.Activate(a.ID, a.Generation)
	os.MkdirAll(a.StateDir, 0700)
	hook := func(session, event string, active bool) string {
		in, _ := json.Marshal(map[string]any{"session_id": session, "cwd": project, "source": "startup", "stop_hook_active": active})
		var out bytes.Buffer
		if err := run([]string{"claude", event, "-root", root, "-assignment", claudeadapter.Ref(a), "-ring-transport", "auto"}, bytes.NewReader(in), &out, "/opt/v/bin"); err != nil {
			t.Fatalf("%s: %v", event, err)
		}
		return out.String()
	}
	if out := hook("stranger", "stop", false); out != "" {
		t.Fatalf("an unregistered chat was held: %s", out)
	}
	start := hook("chat-1", "start", false)
	if !strings.Contains(start, "Listen only with that command") || !strings.Contains(start, "MISSED CALL") ||
		!strings.Contains(start, "trusted number is already approved") || !strings.Contains(start, "untrusted true") {
		t.Fatalf("start text: %s", start)
	}
	out := hook("chat-1", "stop", false)
	var decision struct{ Decision, Reason string }
	if err := json.Unmarshal([]byte(out), &decision); err != nil || decision.Decision != "block" ||
		!strings.Contains(decision.Reason, "/opt/v/bin/5xb-wait -session ") || !strings.Contains(decision.Reason, "-ring-transport auto") {
		t.Fatalf("a chat without its listener was not asked to restart it: %v %q", err, out)
	}
	// Two short lines: a short session reference, and -root because this
	// assignment directory is not the default.
	if want := "-session " + a.ID + ".1.1.1:chat-1 -root " + root + " "; !strings.Contains(decision.Reason, want) ||
		strings.Count(decision.Reason, "\n") != 1 {
		t.Fatalf("restart request is not short (want %q): %q", want, decision.Reason)
	}
	if out := hook("chat-1", "stop", true); out != "" {
		t.Fatalf("held a second time in the same turn end: %s", out)
	}
	// While its listener holds the wait lock, the chat is never held.
	b, err := vnbind.Open(root, a.ID, a.Generation)
	if err != nil {
		t.Fatal(err)
	}
	reg, err := b.Load("chat-1")
	if err != nil {
		t.Fatal(err)
	}
	lock, err := b.Sessions.AcquireComponent(reg.Handle, "wait")
	if err != nil {
		t.Fatal(err)
	}
	if out := hook("chat-1", "stop", false); out != "" {
		t.Fatalf("held although the listener runs: %s", out)
	}
	lock.Close()
	// A second chat refused the exclusive number is never held.
	hook("chat-2", "start", false)
	if out := hook("chat-2", "stop", false); out != "" {
		t.Fatalf("a chat that does not hold the number was held: %s", out)
	}
	// After revocation nothing is held.
	if _, err := st.Unassign(a.ID); err != nil {
		t.Fatal(err)
	}
	if out := hook("chat-1", "stop", false); out != "" {
		t.Fatalf("held after revocation: %s", out)
	}
}
