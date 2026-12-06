package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alpenlogic/number-five/internal/assignment"
	"github.com/alpenlogic/number-five/internal/claudeadapter"
)

func TestCodexRefusalValidatesActualProjectGenerationAndRevocation(t *testing.T) {
	root := filepath.Join(t.TempDir(), "private")
	project, _ := assignment.CanonicalProject(t.TempDir())
	st, _ := assignment.Open(root)
	a, err := st.Begin(assignment.Request{VN: vn, ServiceURL: "http://127.0.0.1:9", App: "codex", Project: project, Label: "dev", SessionMode: "exclusive", Ring: "waiter"})
	if err != nil {
		t.Fatal(err)
	}
	st.Apply(a.ID, a.Generation)
	st.Activate(a.ID, a.Generation)
	ref := claudeadapter.Ref(a)
	t.Chdir(project)
	text, codex, err := codexRefusal(root, ref)
	if err != nil || !codex || !strings.Contains(text, "no 5XB tools") {
		t.Fatalf("refusal: %q %v %v", text, codex, err)
	}
	if _, err := os.Stat(a.StateDir); !os.IsNotExist(err) {
		t.Fatal("refusal opened endpoint state")
	}
	a.Generation++
	if _, _, err := codexRefusal(root, claudeadapter.Ref(a)); err == nil {
		t.Fatal("wrong generation used")
	}
	t.Setenv("CLAUDE_PROJECT_DIR", project)
	t.Chdir(t.TempDir())
	if _, _, err := codexRefusal(root, ref); err == nil {
		t.Fatal("inherited environment overrode actual project")
	}
	t.Chdir(project)
	st.Unassign(a.ID)
	if _, _, err := codexRefusal(root, ref); err == nil {
		t.Fatal("revoked assignment used")
	}
}
