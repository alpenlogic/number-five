package main

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alpenlogic/number-five/internal/assignment"
	"github.com/alpenlogic/number-five/internal/claudeadapter"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestCodexAssignDiagnosticsAndRemoveEndToEnd(t *testing.T) {
	f := setup(t) // built binaries, throwaway project and fake enrolled identity
	for _, flags := range [][]string{{"-mode", "shared"}, {"-ring", "channel"}} {
		args := append([]string{"-app", "codex", "-label", "dev", "-yes"}, flags...)
		if out, code := f.cmd(t, "", nil, "5xb-vn-assign", args...); code == 0 {
			t.Fatalf("unsupported mode accepted: %s", out)
		}
	}
	config := filepath.Join(f.project, ".codex", "config.toml")
	hooks := filepath.Join(f.project, ".codex", "hooks.json")
	os.MkdirAll(filepath.Dir(config), 0700)
	original := "# user comment\nmodel='example'\n[mcp_servers.mine]\ncommand='mine'\n"
	os.WriteFile(config, []byte(original), 0644)
	os.WriteFile(hooks, []byte(`{"description":"user hooks","hooks":{"SessionStart":[{"hooks":[{"type":"command","command":"echo user-hook"}]}]}}`), 0600)
	if out, code := f.cmd(t, "", nil, "5xb-vn-assign", "-app", "codex", "-label", "dev"); code == 0 {
		t.Fatalf("wrote without human confirmation: %s", out)
	}
	if raw, _ := os.ReadFile(config); string(raw) != original {
		t.Fatal("cancelled setup changed TOML")
	}
	out, code := f.cmd(t, "", nil, "5xb-vn-assign", "-app", "codex", "-label", "dev", "-yes")
	if code != 0 || !strings.Contains(out, "start Codex here with 5xb-codex") || strings.Contains(out, "PRIVATE-CANARY") {
		t.Fatalf("assign: %d %s", code, out)
	}
	raw, _ := os.ReadFile(config)
	if !strings.HasPrefix(string(raw), original) {
		t.Fatal("user TOML changed")
	}
	st, _ := assignment.Open(f.root)
	m, err := st.Load()
	if err != nil || len(m.Assignments) != 1 || m.Assignments[0].App != "codex" {
		t.Fatalf("manifest: %+v %v", m, err)
	}
	a := m.Assignments[0]
	input := `{"session_id":"same-root-for-forks","cwd":` + strconvJSON(f.project) + `,"source":"fork"}`
	for _, event := range []string{"start", "end", "start"} {
		out, code = f.cmd(t, input, nil, "5xb-vn-hook", "codex", event, "-root", f.root, "-assignment", claudeadapter.Ref(a))
		if code != 0 {
			t.Fatalf("hook: %d %s", code, out)
		}
		if event == "start" {
			var context struct {
				Hook map[string]string `json:"hookSpecificOutput"`
			}
			if json.Unmarshal([]byte(out), &context) != nil || !strings.Contains(context.Hook["additionalContext"], "no 5XB tools") {
				t.Fatalf("hook did not report limits as Codex context: %s", out)
			}
		}
	}
	if _, err := os.Stat(filepath.Join(f.root, "chats")); !os.IsNotExist(err) {
		t.Fatal("hook created chat state from a session-tree ID")
	}
	// Even spoofed host variables must not unlock tools or open endpoint state.
	// Remove the enrolled identity: a refusal handshake must still succeed.
	identity := filepath.Join(f.root, "dev", "identity.json")
	saved, _ := os.ReadFile(identity)
	os.Remove(identity)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	command := exec.Command(filepath.Join(f.bin, "5xb-mcp"), "-assignment-root", f.root, "-assignment", claudeadapter.Ref(a), "-state-dir", a.StateDir, "-channel")
	command.Dir = f.project
	command.Env = append(os.Environ(), "HOME="+f.home, "CODEX_THREAD_ID=some-thread", "CLAUDE_CODE_SESSION_ID=same-root-for-forks")
	client := mcp.NewClient(&mcp.Implementation{Name: "fixture", Version: "1"}, nil)
	cs, err := client.Connect(ctx, &mcp.CommandTransport{Command: command}, nil)
	if err != nil {
		t.Fatalf("refusal handshake: %v", err)
	}
	init := cs.InitializeResult()
	if init.Capabilities.Tools != nil || !strings.Contains(init.Instructions, "no 5XB tools") || init.Capabilities.Experimental != nil {
		t.Fatalf("refusal offered tools or channel: %+v", init)
	}
	if err := cs.Close(); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(identity, saved, 0600)
	if out, code := f.cmd(t, "", nil, "5xb-vn-release", "-label", "dev"); code != 0 || !strings.Contains(out, "Nothing to release") {
		t.Fatalf("release: %d %s", code, out)
	}
	if out, code := f.cmd(t, "", nil, "5xb-vn-unassign", "-app", "codex", "-yes"); code != 0 {
		t.Fatalf("unassign: %s", out)
	}
	raw, _ = os.ReadFile(config)
	if string(raw) != original {
		t.Fatalf("TOML did not return byte-for-byte: %q", raw)
	}
	raw, _ = os.ReadFile(hooks)
	if strings.Contains(string(raw), "5xb-vn-hook") || !strings.Contains(string(raw), "user-hook") {
		t.Fatalf("hook cleanup: %s", raw)
	}
	// A delayed hook after revocation provides no active-number instructions.
	out, _ = f.cmd(t, input, nil, "5xb-vn-hook", "codex", "start", "-root", f.root, "-assignment", claudeadapter.Ref(a))
	if !strings.Contains(out, "not available") {
		t.Fatalf("revoked hook: %s", out)
	}
}

func strconvJSON(s string) string { b, _ := json.Marshal(s); return string(b) }
