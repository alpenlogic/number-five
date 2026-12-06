package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alpenlogic/number-five/internal/assignment"
	"github.com/alpenlogic/number-five/internal/claudeadapter"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func listing(t *testing.T, dir string) []string {
	t.Helper()
	var names []string
	filepath.Walk(dir, func(p string, info os.FileInfo, err error) error {
		if err == nil {
			names = append(names, p+" "+info.Mode().String()+" "+info.ModTime().String())
		}
		return nil
	})
	return names
}

func TestBusyRefusalExplainsOnlyForAnActiveExclusiveAssignment(t *testing.T) {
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

	before := listing(t, root)
	text, err := busyRefusal(root, ref, "/opt/v switch/bin")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{vn, `"dev"`, "owned by another 5xb MCP process", "`'/opt/v switch/bin/5xb-vn-release' -root " + root + " -label dev -number " + vn + "`", "must exit"} {
		if !strings.Contains(text, want) {
			t.Fatalf("refusal lacks %q: %s", want, text)
		}
	}
	if after := listing(t, root); strings.Join(after, "\n") != strings.Join(before, "\n") {
		t.Fatalf("refusal changed the holder's files:\n%v\n%v", before, after)
	}

	if _, err := busyRefusal(root, claudeadapter.Ref(assignment.Assignment{ID: a.ID, Generation: a.Generation + 1}), ""); err == nil {
		t.Fatal("refused under a stale generation instead of reporting the lock error")
	}
	t.Setenv("CLAUDE_PROJECT_DIR", t.TempDir())
	if _, err := busyRefusal(root, ref, ""); err == nil {
		t.Fatal("refused outside the project instead of reporting the lock error")
	}
	t.Setenv("CLAUDE_PROJECT_DIR", project)
	if _, err := st.Unassign(a.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := busyRefusal(root, ref, ""); err == nil {
		t.Fatal("refused for a revoked assignment instead of reporting the lock error")
	}
}

func TestRefusalServerHasInstructionsAndNoTools(t *testing.T) {
	ctx := context.Background()
	serverT, clientT := mcp.NewInMemoryTransports()
	go refusalServer("5XB: not here").Run(ctx, serverT)
	c := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	cs, err := c.Connect(ctx, clientT, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()
	init := cs.InitializeResult()
	if init.Instructions != "5XB: not here" || init.Capabilities.Tools != nil {
		t.Fatalf("refusal server: instructions %q, tools %v", init.Instructions, init.Capabilities.Tools)
	}
}
