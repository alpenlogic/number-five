package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alpenlogic/number-five/internal/assignment"
	"github.com/alpenlogic/number-five/internal/claudeadapter"
	"github.com/alpenlogic/number-five/internal/codexadapter"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// An ordinary build keeps the configuration-only refusal for an assigned
// Codex number, even when it is given the experimental runtime's flag.
func TestOrdinaryBuildRefusesCodexEvenWithTheRuntimeFlag(t *testing.T) {
	if codexRuntimeBuilt {
		t.Skip("this test checks the ordinary build")
	}
	bin := filepath.Join(t.TempDir(), "5xb-mcp")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	home, _ := filepath.EvalSymlinks(t.TempDir())
	root := filepath.Join(home, ".5xb")
	number := filepath.Join(root, "dev")
	os.MkdirAll(number, 0o700)
	os.Chmod(root, 0o700)
	os.WriteFile(filepath.Join(number, "identity.json"), []byte(`{"vn":"`+vn+`"}`), 0o600)
	project, _ := assignment.CanonicalProject(t.TempDir())
	st, _ := assignment.Open(root)
	a, err := st.Begin(assignment.Request{VN: vn, ServiceURL: "http://127.0.0.1:9", App: "codex", Project: project, Label: "dev", SessionMode: "exclusive", Ring: "waiter", StateDir: number})
	if err != nil {
		t.Fatal(err)
	}
	st.Apply(a.ID, a.Generation)
	if err := st.Activate(a.ID, a.Generation); err != nil {
		t.Fatal(err)
	}
	before := listing(t, root)
	cmd := exec.Command(bin, "-state-dir", number, "-assignment-root", root, "-assignment", claudeadapter.Ref(a), "-codex-remote", filepath.Join(home, "host.sock"))
	cmd.Dir = project
	var stderr strings.Builder
	cmd.Stderr = &stderr
	ctx := context.Background()
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil).Connect(ctx, &mcp.CommandTransport{Command: cmd}, nil)
	if err != nil {
		t.Fatal(err)
	}
	init := cs.InitializeResult()
	cs.Close()
	if init.Capabilities.Tools != nil || !strings.Contains(init.Instructions, codexadapter.CapabilityText) {
		t.Fatalf("not refused: tools %v, instructions %q", init.Capabilities.Tools, init.Instructions)
	}
	if !strings.Contains(stderr.String(), "-codex-remote is ignored") {
		t.Fatalf("stderr: %q", stderr.String())
	}
	if after := listing(t, root); strings.Join(after, "\n") != strings.Join(before, "\n") {
		t.Fatalf("refusal changed the holder's files:\n%v\n%v", before, after)
	}
}
