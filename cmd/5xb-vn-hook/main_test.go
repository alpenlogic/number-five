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

// An end hook retires its chat only when it comes from the host process that
// started it; a delayed end from an earlier process leaves the resumed chat.
func TestEndCorrelatesByHostProcess(t *testing.T) {
	root := filepath.Join(t.TempDir(), "state")
	project, _ := assignment.CanonicalProject(t.TempDir())
	st, _ := assignment.Open(root)
	a, err := st.Begin(assignment.Request{VN: "d7q2m9x4d1f8a:00000000-0000-4000-8000-000000000001", ServiceURL: "http://127.0.0.1:9",
		App: "claude", Project: project, Label: "dev", SessionMode: "exclusive", Ring: "waiter"})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Apply(a.ID, a.Generation); err != nil {
		t.Fatal(err)
	}
	if err := st.Activate(a.ID, a.Generation); err != nil {
		t.Fatal(err)
	}
	os.MkdirAll(a.StateDir, 0700)
	defer func(f func() string) { hostID = f }(hostID)
	hook := func(host, event, source string) {
		hostID = func() string { return host }
		in, _ := json.Marshal(map[string]string{"session_id": "chat", "cwd": project, "source": source})
		args := []string{"claude", event, "-root", root, "-assignment", claudeadapter.Ref(a)}
		if err := run(args, bytes.NewReader(in), &bytes.Buffer{}, ""); err != nil {
			t.Fatal(err)
		}
	}
	b, err := vnbind.Open(root, a.ID, a.Generation)
	if err != nil {
		t.Fatal(err)
	}
	hook("A", "start", "startup")
	first, err := b.Load("chat")
	if err != nil {
		t.Fatal(err)
	}
	hook("B", "end", "")
	if err := b.Guard(first, project); err != nil {
		t.Fatalf("another process's end retired the chat: %v", err)
	}
	// That uncorrelated end made the chat ambiguous for good.
	hook("A", "end", "")
	if err := b.Guard(first, project); err != nil {
		t.Fatalf("an end after an uncorrelated one retired the chat: %v", err)
	}
	if r, _ := b.Load("chat"); !r.Ambiguous {
		t.Fatal("the chat was not marked ambiguous")
	}
}

// A chat started once ends cleanly; once resumed elsewhere, its ends retire
// nothing, whichever process sends them.
func TestEndRetiresOnlyAChatStartedOnce(t *testing.T) {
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
	defer func(f func() string) { hostID = f }(hostID)
	hook := func(session, host, event string) {
		hostID = func() string { return host }
		in, _ := json.Marshal(map[string]string{"session_id": session, "cwd": project, "source": "startup"})
		if err := run([]string{"claude", event, "-root", root, "-assignment", claudeadapter.Ref(a)}, bytes.NewReader(in), &bytes.Buffer{}, ""); err != nil {
			t.Fatal(err)
		}
	}
	b, _ := vnbind.Open(root, a.ID, a.Generation)
	hook("one", "A", "start")
	r, _ := b.Load("one")
	hook("one", "A", "end")
	if err := b.Guard(r, project); err == nil {
		t.Fatal("a chat started once was not retired by its end")
	}
	hook("two", "A", "start")
	hook("two", "B", "start")
	r, _ = b.Load("two")
	hook("two", "B", "end")
	hook("two", "A", "end")
	if err := b.Guard(r, project); err != nil {
		t.Fatalf("a resumed chat's end retired it: %v", err)
	}
}

// A hook installed before -ring-transport existed keeps a polling waiter; a
// new one passes the transport assign chose to the waiter it prints.
func TestStartPassesTheAssignedRingTransport(t *testing.T) {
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
	hook := func(session, event string, extra ...string) (string, error) {
		in, _ := json.Marshal(map[string]string{"session_id": session, "cwd": project, "source": "startup"})
		var out bytes.Buffer
		err := run(append([]string{"claude", event, "-root", root, "-assignment", claudeadapter.Ref(a)}, extra...), bytes.NewReader(in), &out, "")
		return out.String(), err
	}
	old, err := hook("old", "start")
	if err != nil || !strings.Contains(old, "5xb-wait -session ") || strings.Contains(old, "-ring-transport") {
		t.Fatalf("an older hook's waiter must stay unset (poll): %v\n%s", err, old)
	}
	hook("old", "end")
	if out, err := hook("new", "start", "-ring-transport", "auto"); err != nil || !strings.Contains(out, " -ring-transport auto\n") {
		t.Fatalf("the waiter must carry the assigned transport: %v\n%s", err, out)
	}
	if _, err := hook("bad", "start", "-ring-transport", "udp"); err == nil {
		t.Fatal("an unknown transport must be refused")
	}
}
