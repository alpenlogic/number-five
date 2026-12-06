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

// A chat that crashed after its MCP pinned it leaves the number to the next
// chat that starts, with a line saying so; one whose MCP still runs keeps it,
// and the refused chat is told how a closed chat gives the number up.
func TestStartTakesTheNumberFromAChatWithNoProcessLeft(t *testing.T) {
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
	start := func(session string) string {
		in, _ := json.Marshal(map[string]string{"session_id": session, "cwd": project, "source": "startup"})
		var out bytes.Buffer
		if err := run([]string{"claude", "start", "-root", root, "-assignment", claudeadapter.Ref(a)}, bytes.NewReader(in), &out, ""); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	b, _ := vnbind.Open(root, a.ID, a.Generation)
	start("one")
	one, _ := b.Load("one")
	mcp, err := b.Sessions.AcquireComponent(one.Handle, "mcp")
	if err != nil {
		t.Fatal(err)
	}
	if out := start("two"); !strings.Contains(out, "is held by another chat") || !strings.Contains(out, "gives the number up by itself") {
		t.Fatalf("a chat whose MCP runs lost the number, or the refusal does not explain:\n%s", out)
	}
	mcp.Close() // chat one crashed
	out := start("three")
	if !strings.Contains(out, "this chat is the phone for") || !strings.Contains(out, "took the number from an earlier chat") {
		t.Fatalf("the number was not taken from a chat with no process left:\n%s", out)
	}
	three, _ := b.Load("three")
	if err := b.Guard(three, project); err != nil {
		t.Fatalf("the new holder is refused: %v", err)
	}
	if err := b.Guard(one, project); err == nil {
		t.Fatal("the crashed chat still holds the number")
	}
}
