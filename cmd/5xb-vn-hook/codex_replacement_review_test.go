package main

import (
	"bytes"
	"encoding/json"
	"github.com/alpenlogic/number-five/internal/assignment"
	"github.com/alpenlogic/number-five/internal/claudeadapter"
	"github.com/alpenlogic/number-five/internal/vnbind"
	"os"
	"path/filepath"
	"testing"
)

func TestCodexOldEndAfterReleaseMustNotRetireSameHostReplacement(t *testing.T) {
	root := filepath.Join(t.TempDir(), "state")
	project, _ := assignment.CanonicalProject(t.TempDir())
	st, _ := assignment.Open(root)
	a, err := st.Begin(assignment.Request{VN: "d7q2m9x4d1f8a:00000000-0000-4000-8000-000000000001", ServiceURL: "http://127.0.0.1:9", App: "claude", Project: project, Label: "dev", SessionMode: "exclusive", Ring: "waiter"})
	if err != nil {
		t.Fatal(err)
	}
	st.Apply(a.ID, a.Generation)
	st.Activate(a.ID, a.Generation)
	os.MkdirAll(a.StateDir, 0700)
	previousHost := hostID
	hostID = func() string { return "same-host-process" }
	defer func() { hostID = previousHost }()
	hook := func(event string) {
		input, _ := json.Marshal(map[string]string{"session_id": "chat", "cwd": project, "source": "resume"})
		if err := run([]string{"claude", event, "-root", root, "-assignment", claudeadapter.Ref(a)}, bytes.NewReader(input), &bytes.Buffer{}, ""); err != nil {
			t.Fatal(err)
		}
	}
	b, err := vnbind.Open(root, a.ID, a.Generation)
	if err != nil {
		t.Fatal(err)
	}
	hook("start")
	old, err := b.Load("chat")
	if err != nil {
		t.Fatal(err)
	}
	if err = b.Sessions.Retire(old.Handle); err != nil {
		t.Fatal(err)
	}
	hook("start")
	current, err := b.Load("chat")
	if err != nil {
		t.Fatal(err)
	}
	if current.Handle.Generation == old.Handle.Generation {
		t.Fatal("fixture did not replace registration")
	}
	hook("end") // queued from the old incarnation of this same host/chat
	if err = b.Guard(current, project); err != nil {
		t.Fatalf("old end retired replacement: %v", err)
	}
}
