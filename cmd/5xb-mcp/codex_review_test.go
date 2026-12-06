package main

import (
	"github.com/alpenlogic/number-five/internal/assignment"
	"github.com/alpenlogic/number-five/internal/claudeadapter"
	"github.com/alpenlogic/number-five/internal/vnbind"
	"os"
	"path/filepath"
	"testing"
)

func TestCodexOldMCPMustNotAdoptReplacementRegistration(t *testing.T) {
	root := filepath.Join(t.TempDir(), "state")
	project, _ := assignment.CanonicalProject(t.TempDir())
	st, _ := assignment.Open(root)
	a, err := st.Begin(assignment.Request{VN: vn, ServiceURL: "http://127.0.0.1:9", App: "claude", Project: project, Label: "dev", SessionMode: "exclusive", Ring: "waiter"})
	if err != nil {
		t.Fatal(err)
	}
	st.Apply(a.ID, a.Generation)
	st.Activate(a.ID, a.Generation)
	os.MkdirAll(a.StateDir, 0700)
	b, err := vnbind.Open(root, a.ID, a.Generation)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("CLAUDE_PROJECT_DIR", project)
	t.Setenv("CLAUDE_CODE_SESSION_ID", "same-chat")
	attach := func() vnbind.Registration {
		h, e := b.Sessions.Attach("same-chat")
		if e != nil {
			t.Fatal(e)
		}
		l, e := b.Sessions.AcquireLease(h, 0)
		if e != nil {
			t.Fatal(e)
		}
		r := vnbind.Registration{Root: root, Handle: h, Lease: l.Generation}
		if e = b.Save(r); e != nil {
			t.Fatal(e)
		}
		return r
	}
	old := attach()
	guard, err := assignedGuard(root, claudeadapter.Ref(a))
	if err != nil {
		t.Fatal(err)
	}
	if err = guard(); err != nil {
		t.Fatal(err)
	}
	if err = b.Sessions.Retire(old.Handle); err != nil {
		t.Fatal(err)
	}
	if err = guard(); err == nil {
		t.Fatal("old MCP admitted immediately after retirement")
	}
	_ = attach()
	if err = guard(); err == nil {
		t.Fatal("old MCP adopted replacement registration and lease")
	}
}
