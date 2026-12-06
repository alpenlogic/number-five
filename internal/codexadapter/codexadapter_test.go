package codexadapter

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/alpenlogic/number-five/internal/assignment"
	"github.com/alpenlogic/number-five/internal/claudeadapter"
)

func TestCheckRequiresCurrentAssignmentAndProjectWithoutEndpointState(t *testing.T) {
	root := filepath.Join(t.TempDir(), "private")
	project, _ := assignment.CanonicalProject(t.TempDir())
	st, _ := assignment.Open(root)
	a, err := st.Begin(assignment.Request{VN: "d7q2m9x4d1f8a:00000000-0000-4000-8000-000000000001", ServiceURL: "http://127.0.0.1:9", App: "codex", Project: project, Label: "dev", SessionMode: "exclusive", Ring: "waiter"})
	if err != nil {
		t.Fatal(err)
	}
	st.Apply(a.ID, a.Generation)
	st.Activate(a.ID, a.Generation)
	ref := claudeadapter.Ref(a)
	if _, err := Check(root, ref, project); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(a.StateDir); !os.IsNotExist(err) {
		t.Fatal("metadata check opened number state")
	}
	if _, err := Check(root, ref, t.TempDir()); err == nil {
		t.Fatal("outside project admitted")
	}
	a.Generation++
	if _, err := Check(root, claudeadapter.Ref(a), project); err == nil {
		t.Fatal("stale generation admitted")
	}
	if _, err := st.Unassign(a.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := Check(root, ref, project); err == nil {
		t.Fatal("revoked assignment admitted")
	}
}

func TestPlanDoesNotMixInlineAndJSONHookSources(t *testing.T) {
	project, _ := assignment.CanonicalProject(t.TempDir())
	os.MkdirAll(filepath.Dir(Config(project)), 0700)
	raw := []byte("[[hooks.SessionStart]]\nmatcher='startup'\n")
	os.WriteFile(Config(project), raw, 0600)
	a := assignment.Assignment{App: "codex", Project: project, SessionMode: "exclusive", Ring: "waiter"}
	_, err := Plan("/private/root", a, Options{Bin: claudeadapter.Binaries{MCP: "/bin/mcp", Hook: "/bin/hook"}})
	if err == nil {
		t.Fatal("silently mixed two hook sources")
	}
	got, _ := os.ReadFile(Config(project))
	if string(got) != string(raw) {
		t.Fatal("planning rewrote configuration")
	}
	if _, err := os.Stat(Hooks(project)); !os.IsNotExist(err) {
		t.Fatal("planning installed a hook")
	}
}
