package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/alpenlogic/number-five/internal/assignment"
	"github.com/alpenlogic/number-five/internal/claudeadapter"
	"github.com/alpenlogic/number-five/internal/vnbind"
)

func TestReview161GuardRefusesAnUnprotectedMCP(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(home, ".5xb")
	number := filepath.Join(root, "dev")
	if err := os.MkdirAll(number, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(number, "identity.json"), []byte(`{"vn":"`+vn+`"}`), 0600); err != nil {
		t.Fatal(err)
	}
	project, err := assignment.CanonicalProject(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	st, err := assignment.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	a, err := st.Begin(assignment.Request{VN: vn, ServiceURL: "http://127.0.0.1:9", App: "claude", Project: project, Label: "dev", SessionMode: "exclusive", Ring: "waiter", StateDir: number})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Apply(a.ID, a.Generation); err != nil {
		t.Fatal(err)
	}
	if err := st.Activate(a.ID, a.Generation); err != nil {
		t.Fatal(err)
	}
	b, err := vnbind.Open(root, a.ID, a.Generation)
	if err != nil {
		t.Fatal(err)
	}
	h, err := b.Sessions.Attach("holder")
	if err != nil {
		t.Fatal(err)
	}
	lease, err := b.Sessions.AcquireLease(h, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := b.Save(vnbind.Registration{Root: root, Handle: h, Lease: lease.Generation}); err != nil {
		t.Fatal(err)
	}
	// An existing but unsafe marker makes AcquireComponent fail. The MCP
	// must not be admitted until it actually owns its lifetime lock.
	path := filepath.Join(h.Directory, "mcp.lock")
	if err := os.WriteFile(path, nil, 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CLAUDE_PROJECT_DIR", project)
	t.Setenv("CLAUDE_CODE_SESSION_ID", "holder")
	guard, err := assignedGuard(root, claudeadapter.Ref(a))
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if mcpLock != nil {
			mcpLock.Close()
			mcpLock = nil
		}
	}()
	if err := guard(); err == nil {
		t.Error("MCP guard admitted the holder despite a failed component-lock acquisition")
		if mcpLock != nil {
			t.Fatal("fixture unexpectedly acquired a component lock")
		}
		// Repairing the file cannot retroactively protect that admitted MCP.
		if err := os.Chmod(path, 0600); err != nil {
			t.Fatal(err)
		}
		other, err := b.Sessions.Attach("other")
		if err != nil {
			t.Fatal(err)
		}
		_, reclaimed, err := b.Sessions.ReclaimLease(other, 0)
		if err == nil && reclaimed {
			t.Error("another chat reclaimed while the admitted MCP was still alive and unprotected")
		}
	}
}
