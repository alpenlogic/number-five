package main

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/alpenlogic/number-five/internal/assignment"
	"github.com/alpenlogic/number-five/internal/claudeadapter"
	"github.com/alpenlogic/number-five/internal/vnbind"
)

const vn = "d7q2m9x4d1f8a:00000000-0000-4000-8000-000000000001"

func TestAssignedGuardFollowsTheChatAndTheAssignment(t *testing.T) {
	home, _ := filepath.EvalSymlinks(t.TempDir())
	root := filepath.Join(home, ".5xb")
	number := filepath.Join(root, "dev")
	os.MkdirAll(number, 0700)
	os.Chmod(root, 0700)
	os.WriteFile(filepath.Join(number, "identity.json"), []byte(`{"vn":"`+vn+`"}`), 0600)
	project, _ := assignment.CanonicalProject(t.TempDir())
	st, _ := assignment.Open(root)
	a, err := st.Begin(assignment.Request{VN: vn, ServiceURL: "http://127.0.0.1:9", App: "claude", Project: project, Label: "dev",
		SessionMode: "exclusive", Ring: "waiter", StateDir: number})
	if err != nil {
		t.Fatal(err)
	}
	st.Apply(a.ID, a.Generation)
	if err := st.Activate(a.ID, a.Generation); err != nil {
		t.Fatal(err)
	}
	ref := claudeadapter.Ref(a)
	t.Setenv("CLAUDE_PROJECT_DIR", project)
	guard, err := assignedGuard(root, ref)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("CLAUDE_CODE_SESSION_ID", "chat-1")
	if err := guard(); !errors.Is(err, vnbind.ErrNotRegistered) {
		t.Fatalf("unregistered chat admitted: %v", err)
	}
	b, _ := vnbind.Open(root, a.ID, a.Generation)
	h, err := b.Sessions.Attach("chat-1")
	if err != nil {
		t.Fatal(err)
	}
	l, err := b.Sessions.AcquireLease(h, 0)
	if err != nil {
		t.Fatal(err)
	}
	b.Save(vnbind.Registration{Root: root, Handle: h, Lease: l.Generation})
	if err := guard(); err != nil {
		t.Fatalf("holder refused: %v", err)
	}
	h2, _ := b.Sessions.Attach("chat-2")
	b.Save(vnbind.Registration{Root: root, Handle: h2})
	// Each chat's server is its own process with its own chat ID.
	t.Setenv("CLAUDE_CODE_SESSION_ID", "chat-2")
	other, err := assignedGuard(root, ref)
	if err != nil {
		t.Fatal(err)
	}
	if err := other(); !errors.Is(err, vnbind.ErrNotHolder) {
		t.Fatalf("non-holder admitted: %v", err)
	}
	t.Setenv("CLAUDE_CODE_SESSION_ID", "chat-1")
	if _, err := st.Unassign(a.ID); err != nil {
		t.Fatal(err)
	}
	if err := guard(); !errors.Is(err, assignment.ErrRevoked) {
		t.Fatalf("revoked assignment admitted: %v", err)
	}
	t.Setenv("CLAUDE_CODE_SESSION_ID", "")
	if _, err := assignedGuard(root, ref); err == nil {
		t.Fatal("opened a revoked assignment")
	}
}
