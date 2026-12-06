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
	"github.com/alpenlogic/number-five/internal/codexadapter"
)

func TestCodexBoundaryInstructionsRequireLaunchAndDoNotOpenNumberState(t *testing.T) {
	root := filepath.Join(t.TempDir(), "private")
	project, _ := assignment.CanonicalProject(t.TempDir())
	st, _ := assignment.Open(root)
	a, err := st.Begin(assignment.Request{VN: "d7q2m9x4d1f8a:00000000-0000-4000-8000-000000000001", ServiceURL: "http://127.0.0.1:9", App: "codex", Project: project, Label: "dev", SessionMode: "exclusive", Ring: "waiter"})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Apply(a.ID, a.Generation); err != nil {
		t.Fatal(err)
	}
	if err := st.Activate(a.ID, a.Generation); err != nil {
		t.Fatal(err)
	}
	input := func(loop bool) []byte {
		b, _ := json.Marshal(map[string]any{"session_id": "shared-tree-id", "cwd": project, "stop_hook_active": loop})
		return b
	}
	args := []string{"codex", "prompt", "-root", root, "-assignment", claudeadapter.Ref(a)}
	var out bytes.Buffer
	t.Setenv(codexadapter.LaunchEnvironment, "")
	if err := run(args, bytes.NewReader(input(false)), &out, ""); err != nil || out.Len() != 0 {
		t.Fatalf("ordinary launch claimed working checks: %v %s", err, out.String())
	}
	t.Setenv(codexadapter.LaunchEnvironment, claudeadapter.Ref(a))
	if err := run(args, bytes.NewReader(input(false)), &out, ""); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), `"hookEventName":"UserPromptSubmit"`) || !strings.Contains(out.String(), "vphone_inbox") {
		t.Fatal(out.String())
	}
	args[1] = "stop"
	out.Reset()
	if err := run(args, bytes.NewReader(input(false)), &out, ""); err != nil || out.Len() != 0 {
		t.Fatalf("empty end check must never force an extra turn: %v %s", err, out.String())
	}
	out.Reset()
	if err := run(args, bytes.NewReader(input(true)), &out, ""); err != nil || out.Len() != 0 {
		t.Fatalf("stop loop: %v %s", err, out.String())
	}
	args[1] = "start"
	out.Reset()
	if err := run(args, bytes.NewReader(input(false)), &out, ""); err != nil || !strings.Contains(out.String(), "Call vphone_resume once") {
		t.Fatalf("runtime start: %v %s", err, out.String())
	}
	if _, err := os.Stat(a.StateDir); !os.IsNotExist(err) {
		t.Fatal("hook opened number identity, registration or cursor state")
	}
	if _, err := st.Unassign(a.ID); err != nil {
		t.Fatal(err)
	}
	args[1] = "prompt"
	out.Reset()
	if err := run(args, bytes.NewReader(input(false)), &out, ""); err == nil || out.Len() != 0 {
		t.Fatalf("revoked hook admitted: %v %s", err, out.String())
	}
}
