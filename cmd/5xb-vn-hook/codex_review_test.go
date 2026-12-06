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

func TestCodexDelayedEndMustNotRetireNewerAttachment(t *testing.T) {
	root := filepath.Join(t.TempDir(), "state")
	project, _ := assignment.CanonicalProject(t.TempDir())
	st, _ := assignment.Open(root)
	a, err := st.Begin(assignment.Request{VN: "d7q2m9x4d1f8a:00000000-0000-4000-8000-000000000001", ServiceURL: "http://127.0.0.1:9", App: "claude", Project: project, Label: "dev", SessionMode: "exclusive", Ring: "waiter"})
	if err != nil {
		t.Fatal(err)
	}
	if err = st.Apply(a.ID, a.Generation); err != nil {
		t.Fatal(err)
	}
	if err = st.Activate(a.ID, a.Generation); err != nil {
		t.Fatal(err)
	}
	if err = os.MkdirAll(a.StateDir, 0700); err != nil {
		t.Fatal(err)
	}
	args := []string{"claude", "start", "-root", root, "-assignment", claudeadapter.Ref(a)}
	input, _ := json.Marshal(map[string]string{"session_id": "same-chat", "cwd": project, "source": "startup"})
	if err = run(args, bytes.NewReader(input), &bytes.Buffer{}, ""); err != nil {
		t.Fatal(err)
	}
	input, _ = json.Marshal(map[string]string{"session_id": "same-chat", "cwd": project, "source": "resume"})
	if err = run(args, bytes.NewReader(input), &bytes.Buffer{}, ""); err != nil {
		t.Fatal(err)
	}
	b, err := vnbind.Open(root, a.ID, a.Generation)
	if err != nil {
		t.Fatal(err)
	}
	current, err := b.Load("same-chat")
	if err != nil {
		t.Fatal(err)
	}
	// The first host instance's delayed end carries only this session ID.
	args[1] = "end"
	if err = run(args, strings.NewReader(`{"session_id":"same-chat","reason":"prompt_input_exit"}`), &bytes.Buffer{}, ""); err != nil {
		t.Fatal(err)
	}
	if err = b.Guard(current, project); err != nil {
		t.Fatalf("uncorrelated old end retired newer attachment: %v", err)
	}
}
