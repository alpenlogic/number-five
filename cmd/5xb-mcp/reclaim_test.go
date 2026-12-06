package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/alpenlogic/number-five/internal/agentsession"
	"github.com/alpenlogic/number-five/internal/assignment"
	"github.com/alpenlogic/number-five/internal/claudeadapter"
	"github.com/alpenlogic/number-five/internal/vnbind"
)

// The server pins its chat as soon as the start hook registers it, without
// waiting for a tool call, and holds the mcp lock while it runs: no other chat
// can reclaim the number then. Once the server's lock is gone, it can.
func TestServerHoldsTheNumberAgainstReclaimWhileItRuns(t *testing.T) {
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
	defer func() {
		if mcpLock != nil {
			mcpLock.Close()
			mcpLock = nil
		}
	}()
	t.Setenv("CLAUDE_PROJECT_DIR", project)
	t.Setenv("CLAUDE_CODE_SESSION_ID", "chat-1")
	guard, err := assignedGuard(root, claudeadapter.Ref(a))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	pinned := make(chan struct{})
	go func() { pinEarly(ctx, guard, 10*time.Millisecond); close(pinned) }()

	// The start hook registers the chat after the server started.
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
	select {
	case <-pinned:
	case <-time.After(5 * time.Second):
		t.Fatal("the server never pinned the registered chat")
	}
	if mcpLock == nil {
		t.Fatal("the server pinned the chat without taking its mcp lock")
	}

	h2, _ := b.Sessions.Attach("chat-2")
	if _, _, err := b.Sessions.ReclaimLease(h2, 0); !errors.Is(err, agentsession.ErrInUse) {
		t.Fatalf("reclaimed a number whose server is running: %v", err)
	}
	// The server exits (the chat crashed): its lock goes with it.
	mcpLock.Close()
	mcpLock = nil
	l2, reclaimed, err := b.Sessions.ReclaimLease(h2, 0)
	if err != nil || !reclaimed {
		t.Fatalf("reclaim after the server exited: %v %v", reclaimed, err)
	}
	b.Save(vnbind.Registration{Root: root, Handle: h2, Lease: l2.Generation})
	if err := guard(); err == nil {
		t.Fatalf("the old chat's guard still admits it: %v", err)
	}
}
