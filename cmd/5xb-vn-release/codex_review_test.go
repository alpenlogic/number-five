package main

import (
	"bytes"
	"github.com/alpenlogic/number-five/internal/assignment"
	"github.com/alpenlogic/number-five/internal/vnbind"
	"os"
	"path/filepath"
	"testing"
)

func TestCodexAmbiguousLabelMustNotReleaseArbitraryProject(t *testing.T) {
	root := filepath.Join(t.TempDir(), "state")
	st, _ := assignment.Open(root)
	var bindings []*vnbind.Binding
	var regs []vnbind.Registration
	for _, vn := range []string{"d7q2m9x4d1f8a:00000000-0000-4000-8000-000000000001", "d7q2m9x4d1f8a:00000000-0000-4000-8000-000000000002"} {
		project, _ := assignment.CanonicalProject(t.TempDir())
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
		h, err := b.Sessions.Attach("chat")
		if err != nil {
			t.Fatal(err)
		}
		l, err := b.Sessions.AcquireLease(h, 0)
		if err != nil {
			t.Fatal(err)
		}
		r := vnbind.Registration{Root: root, Handle: h, Lease: l.Generation}
		b.Save(r)
		bindings = append(bindings, b)
		regs = append(regs, r)
	}
	if err := run([]string{"-root", root, "-label", "dev", "-yes"}, &bytes.Buffer{}, &bytes.Buffer{}, t.TempDir(), false); err == nil {
		t.Fatal("ambiguous label silently selected and released one project")
	}
	for i, b := range bindings {
		if err := b.Guard(regs[i], b.Record.Project); err != nil {
			t.Fatalf("changed assignment %d despite ambiguity: %v", i, err)
		}
	}
}
