package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/alpenlogic/number-five/internal/assignment"
	"github.com/alpenlogic/number-five/internal/vnbind"
)

const vn = "d7q2m9x4d1f8a:00000000-0000-4000-8000-000000000001"

// fixture is a throwaway home with one enrolled number, an existing Claude
// Code configuration, a project with its own settings, and the built commands.
type fixture struct {
	home, root, project, bin string
	claudeJSON, settings     string
	userClaude, userSettings string
}

func build(t *testing.T, bin string) {
	t.Helper()
	for _, cmd := range []string{"5xb-mcp", "5xb-vn-hook", "5xb-wait", "5xb-vn-assign", "5xb-vn-unassign", "5xb-vn-release"} {
		out, err := exec.Command("go", "build", "-o", filepath.Join(bin, cmd), "github.com/alpenlogic/number-five/cmd/"+cmd).CombinedOutput()
		if err != nil {
			t.Fatalf("build %s: %v\n%s", cmd, err, out)
		}
	}
}

func setup(t *testing.T) fixture {
	t.Helper()
	home, _ := filepath.EvalSymlinks(t.TempDir())
	f := fixture{home: home, root: filepath.Join(home, ".5xb"), bin: filepath.Join(home, "bin")}
	f.project = filepath.Join(home, "work", "proj")
	os.MkdirAll(filepath.Join(f.project, ".claude"), 0755)
	os.MkdirAll(filepath.Join(home, ".claude"), 0700)
	number := filepath.Join(f.root, "dev")
	os.MkdirAll(number, 0700)
	os.Chmod(f.root, 0700)
	os.WriteFile(filepath.Join(number, "identity.json"), []byte(`{"vn":"`+vn+`","credential":"PRIVATE-CANARY-CREDENTIAL-0000000000000000"}`), 0600)
	os.WriteFile(filepath.Join(number, "service.json"), []byte(`{"serviceURL":"http://127.0.0.1:9"}`), 0600)
	f.claudeJSON = filepath.Join(home, ".claude.json")
	f.userClaude = `{"numStartups":3,"projects":{"/other":{"mcpServers":{"mine":{"command":"x"}}}},"theme":"dark"}`
	os.WriteFile(f.claudeJSON, []byte(f.userClaude), 0600)
	f.settings = filepath.Join(f.project, ".claude", "settings.local.json")
	f.userSettings = `{"permissions":{"allow":["Bash(ls)"]},"hooks":{"SessionStart":[{"hooks":[{"type":"command","command":"echo mine"}]}]}}`
	os.WriteFile(f.settings, []byte(f.userSettings), 0644)
	build(t, f.bin)
	return f
}

func (f fixture) cmd(t *testing.T, stdin string, extraEnv []string, name string, args ...string) (string, int) {
	t.Helper()
	c := exec.Command(filepath.Join(f.bin, name), args...)
	c.Dir = f.project
	c.Env = append(append(os.Environ(), "HOME="+f.home), extraEnv...)
	c.Stdin = strings.NewReader(stdin)
	var out bytes.Buffer
	c.Stdout, c.Stderr = &out, &out
	err := c.Run()
	code := 0
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		code = exit.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	return out.String(), code
}

// hookRef reads the installed SessionStart command back out of the project's
// settings, exactly as Claude Code would run it.
func (f fixture) hookArgs(t *testing.T, event string) []string {
	t.Helper()
	var s struct {
		Hooks map[string][]struct {
			Hooks []struct{ Command string } `json:"hooks"`
		} `json:"hooks"`
	}
	b, _ := os.ReadFile(f.settings)
	if err := json.Unmarshal(b, &s); err != nil {
		t.Fatal(err)
	}
	for _, entry := range s.Hooks[event] {
		for _, h := range entry.Hooks {
			if strings.Contains(h.Command, "5xb-vn-hook") {
				return strings.Fields(h.Command)[1:]
			}
		}
	}
	t.Fatalf("no 5XB %s hook installed", event)
	return nil
}

func (f fixture) start(t *testing.T, session string) string {
	t.Helper()
	out, code := f.cmd(t, `{"session_id":"`+session+`","cwd":"`+f.project+`","source":"startup"}`, nil, "5xb-vn-hook", f.hookArgs(t, "SessionStart")...)
	if code != 0 {
		t.Fatalf("start hook exited %d: %s", code, out)
	}
	return out
}

func (f fixture) end(t *testing.T, session string) {
	t.Helper()
	if out, code := f.cmd(t, `{"session_id":"`+session+`","reason":"prompt_input_exit"}`, nil, "5xb-vn-hook", f.hookArgs(t, "SessionEnd")...); code != 0 {
		t.Fatalf("end hook exited %d: %s", code, out)
	}
}

var tokenPattern = regexp.MustCompile(`-session (\S+)`)

func (f fixture) waitCode(t *testing.T, session, token string) (string, int) {
	return f.cmd(t, "", []string{"CLAUDE_CODE_SESSION_ID=" + session}, "5xb-wait", "-session", token, "-timeout", "1s")
}

// hereCode runs 5xb-wait -here in the project as chat session would.
func (f fixture) hereCode(t *testing.T, session string) (string, int) {
	return f.cmd(t, "", []string{"CLAUDE_CODE_SESSION_ID=" + session}, "5xb-wait", "-here", "-timeout", "1s")
}

func TestAssignChatsAndUnassignEndToEnd(t *testing.T) {
	f := setup(t)
	out, code := f.cmd(t, "", nil, "5xb-vn-assign", "-label", "dev", "-yes")
	if code != 0 {
		t.Fatalf("assign: %s", out)
	}
	if strings.Contains(out, "PRIVATE-CANARY") {
		t.Fatal("assign printed the credential")
	}
	// The project's MCP server names the assignment; the user's entries stay.
	var cj map[string]any
	b, _ := os.ReadFile(f.claudeJSON)
	json.Unmarshal(b, &cj)
	server := cj["projects"].(map[string]any)[f.project].(map[string]any)["mcpServers"].(map[string]any)["5xb"].(map[string]any)
	args := strings.Join(toStrings(server["args"]), " ")
	if !strings.Contains(args, "-assignment ") || !strings.Contains(args, "-state-dir "+filepath.Join(f.root, "dev")) || server["command"] != filepath.Join(f.bin, "5xb-mcp") {
		t.Fatalf("server entry %v", server)
	}
	if !strings.Contains(string(b), `"/other"`) || !strings.Contains(string(b), `"theme"`) {
		t.Fatal("assign lost the user's Claude configuration")
	}
	if b, _ := os.ReadFile(f.settings); !strings.Contains(string(b), "echo mine") || !strings.Contains(string(b), "Bash(ls)") {
		t.Fatal("assign lost the user's project settings")
	}
	// The end-of-turn hook asks a registered chat without a listener to
	// start it again (built binaries, the installed command line).
	f.start(t, "stop-check")
	stop, code := f.cmd(t, `{"session_id":"stop-check","cwd":"`+f.project+`","stop_hook_active":false}`, nil, "5xb-vn-hook", f.hookArgs(t, "Stop")...)
	if code != 0 || !strings.Contains(stop, `"decision":"block"`) || !strings.Contains(stop, "5xb-wait") {
		t.Fatalf("stop hook: %d %s", code, stop)
	}
	f.end(t, "stop-check")
	if b, _ := os.ReadFile(filepath.Join(f.root, "assignments.json")); strings.Contains(string(b), "PRIVATE-CANARY") {
		t.Fatal("manifest holds the credential")
	}
	// The number is taken now.
	if out, code := f.cmd(t, "", nil, "5xb-vn-assign", "-label", "again", "-yes"); code == 0 {
		t.Fatalf("assigned the same number twice: %s", out)
	}

	// The first chat takes the exclusive number and is told how to listen.
	first := f.start(t, "chat-1")
	m := tokenPattern.FindStringSubmatch(first)
	if m == nil || !strings.Contains(first, "exclusive") || strings.Contains(first, "PRIVATE-CANARY") {
		t.Fatalf("start context:\n%s", first)
	}
	token1 := m[1]
	// A short reference; the fixture's root is the default, so no -root.
	if s, err := vnbind.ParseRef(token1); err != nil || s != "chat-1" || strings.Contains(first, " -root ") {
		t.Fatalf("session %q: %v\n%s", token1, err, first)
	}
	// Its waiter passes the guard and waits (the test switch is unreachable).
	if out, code := f.waitCode(t, "chat-1", token1); code != 2 {
		t.Fatalf("holder's waiter exited %d: %s", code, out)
	}
	// A token from another chat is refused.
	if _, code := f.waitCode(t, "chat-other", token1); code == 0 || code == 2 {
		t.Fatal("waiter accepted another chat's token")
	}
	// -here names the same chat from the folder and Claude Code's variable.
	if out, code := f.hereCode(t, "chat-1"); code != 2 {
		t.Fatalf("-here exited %d: %s", code, out)
	}
	if out, code := f.hereCode(t, "chat-never-started"); code != 1 || !strings.Contains(out, "start a new chat") {
		t.Fatalf("-here for an unregistered chat exited %d: %s", code, out)
	}
	if out, code := f.hereCode(t, ""); code != 1 || !strings.Contains(out, "not a Claude Code chat") {
		t.Fatalf("-here without the variable exited %d: %s", code, out)
	}

	// A second chat is refused while the first holds the number.
	second := f.start(t, "chat-2")
	if !strings.Contains(second, "held by another chat") || tokenPattern.MatchString(second) {
		t.Fatalf("second chat context:\n%s", second)
	}
	// When the first chat ends, the second takes the number on its next start.
	f.end(t, "chat-1")
	if out, code := f.waitCode(t, "chat-1", token1); code != 4 {
		t.Fatalf("ended chat's waiter exited %d: %s", code, out)
	}
	if out, code := f.hereCode(t, "chat-1"); code != 4 {
		t.Fatalf("ended chat's -here exited %d: %s", code, out)
	}
	second = f.start(t, "chat-2")
	m = tokenPattern.FindStringSubmatch(second)
	if m == nil {
		t.Fatalf("second chat did not take the number:\n%s", second)
	}
	token2 := m[1]

	// A crashed holder (no end event) is released by the account holder.
	third := f.start(t, "chat-3")
	if !strings.Contains(third, "held by another chat") || !strings.Contains(third, "last started in process") {
		t.Fatalf("third chat context:\n%s", third)
	}
	if out, code := f.cmd(t, "", nil, "5xb-vn-release", "-label", "dev"); code == 0 || !strings.Contains(out, "nothing was changed") {
		t.Fatalf("release did not ask first: %s", out)
	}
	if out, code := f.cmd(t, "", nil, "5xb-vn-release", "-label", "dev", "-dry-run"); code != 0 || !strings.Contains(out, "chat chat-2 (holds the number)") {
		t.Fatalf("dry run: %s", out)
	}
	if again := f.start(t, "chat-3"); !strings.Contains(again, "held by another chat") {
		t.Fatalf("asking or listing released the number:\n%s", again)
	}
	if out, code := f.cmd(t, "", nil, "5xb-vn-release", "-label", "dev", "-yes"); code != 0 {
		t.Fatalf("release: %s", out)
	}
	if _, code := f.waitCode(t, "chat-2", token2); code != 4 {
		t.Fatal("released holder's waiter still admitted")
	}
	third = f.start(t, "chat-3")
	m = tokenPattern.FindStringSubmatch(third)
	if m == nil {
		t.Fatalf("third chat did not take the released number:\n%s", third)
	}
	token3 := m[1]

	// Unassign restores the user's files exactly and fences the holder.
	startArgs := f.hookArgs(t, "SessionStart")
	if out, code := f.cmd(t, "", nil, "5xb-vn-unassign", "-yes"); code != 0 {
		t.Fatalf("unassign: %s", out)
	}
	if out, code := f.waitCode(t, "chat-3", token3); code != 4 || !strings.Contains(out, "no longer holds") {
		t.Fatalf("waiter after unassign exited %d: %s", code, out)
	}
	if out, code := f.hereCode(t, "chat-3"); code != 1 || !strings.Contains(out, "no claude number is assigned") {
		t.Fatalf("-here after unassign exited %d: %s", code, out)
	}
	assertSameJSON(t, f.claudeJSON, f.userClaude, `"projects"`)
	assertSameJSON(t, f.settings, f.userSettings, "")
	// A chat started from a stale copy of the hook is told the number is gone.
	if out, _ := f.cmd(t, `{"session_id":"chat-4","cwd":"`+f.project+`"}`, nil, "5xb-vn-hook", startArgs...); !strings.Contains(out, "not available") || tokenPattern.MatchString(out) {
		t.Fatalf("start after unassign:\n%s", out)
	}
	// The number can be assigned again.
	if out, code := f.cmd(t, "", nil, "5xb-vn-assign", "-label", "dev2", "-yes"); code != 0 {
		t.Fatalf("reassign: %s", out)
	}
}

func TestAssignRefusesAForeignServerEntryAndChangesNothing(t *testing.T) {
	f := setup(t)
	foreign := `{"projects":{"` + f.project + `":{"mcpServers":{"5xb":{"command":"someone-elses"}}}}}`
	os.WriteFile(f.claudeJSON, []byte(foreign), 0600)
	out, code := f.cmd(t, "", nil, "5xb-vn-assign", "-label", "dev", "-yes")
	if code == 0 || !strings.Contains(out, "server-name") {
		t.Fatalf("collision not refused: %s", out)
	}
	if b, _ := os.ReadFile(f.claudeJSON); string(b) != foreign {
		t.Fatal("foreign entry changed")
	}
	if b, _ := os.ReadFile(f.settings); string(b) != f.userSettings {
		t.Fatalf("settings not rolled back:\n%s", b)
	}
	out, code = f.cmd(t, "", nil, "5xb-vn-assign", "-label", "dev", "-server-name", "5xb-dev", "-yes")
	if code != 0 {
		t.Fatalf("alternate name: %s", out)
	}
}

func TestNonInteractiveRunWithoutChoicesExplains(t *testing.T) {
	f := setup(t)
	out, code := f.cmd(t, "", nil, "5xb-vn-assign")
	if code == 0 || !strings.Contains(out, "non-interactive") {
		t.Fatalf("missing label not explained: %s", out)
	}
	if _, err := os.Stat(filepath.Join(f.root, "assignments.json")); !os.IsNotExist(err) {
		t.Fatal("a cancelled assign wrote a manifest")
	}
}

func toStrings(v any) []string {
	var out []string
	for _, x := range v.([]any) {
		out = append(out, x.(string))
	}
	return out
}

// assertSameJSON compares a file with the user's original content as JSON
// values. emptied names a member that may remain as an empty object.
func assertSameJSON(t *testing.T, path, want, emptied string) {
	t.Helper()
	b, _ := os.ReadFile(path)
	var got, orig any
	json.Unmarshal(b, &got)
	json.Unmarshal([]byte(want), &orig)
	g, _ := json.Marshal(got)
	o, _ := json.Marshal(orig)
	if string(g) != string(o) {
		t.Errorf("%s not restored:\n got %s\nwant %s", path, g, o)
	}
}

// Found in the live test: trusted numbers reach the chat's waiter, the
// printed commands are absolute paths, and a .claude folder assign made is
// gone after unassign.
func TestTrustPathsAndCreatedFolderEndToEnd(t *testing.T) {
	f := setup(t)
	os.RemoveAll(filepath.Join(f.project, ".claude"))
	const friend = "d7q2m9x4d1f8a:00000000-0000-4000-8000-0000000000aa"
	if out, code := f.cmd(t, "", nil, "5xb-vn-assign", "-label", "dev", "-trust", "nonsense", "-yes"); code == 0 || !strings.Contains(out, "not a number") {
		t.Fatalf("an invalid -trust was accepted: %s", out)
	}
	if out, code := f.cmd(t, "", nil, "5xb-vn-assign", "-label", "dev", "-ring-transport", "udp", "-yes"); code == 0 || !strings.Contains(out, "poll, stream or auto") {
		t.Fatalf("an invalid -ring-transport was accepted: %s", out)
	}
	out, code := f.cmd(t, "", nil, "5xb-vn-assign", "-label", "dev", "-trust", friend, "-yes")
	if code != 0 {
		t.Fatalf("assign: %s", out)
	}
	for _, want := range []string{friend, filepath.Join(f.bin, "5xb-vn-unassign"), filepath.Join(f.bin, "5xb-vn-release")} {
		if !strings.Contains(out, want) {
			t.Fatalf("assign output lacks %q:\n%s", want, out)
		}
	}
	st, err := assignment.Open(f.root)
	if err != nil {
		t.Fatal(err)
	}
	m, err := st.Load()
	if err != nil || len(m.Assignments) != 1 {
		t.Fatalf("manifest: %v", err)
	}
	if tr, err := st.TrustFor(m.Assignments[0].ID); err != nil || !tr.Trusted(friend) {
		t.Fatalf("-trust did not seed the live trust list: %v", err)
	}
	started := f.start(t, "chat-1")
	if !strings.Contains(started, filepath.Join(f.bin, "5xb-wait")+" -session ") || strings.Contains(started, "-trust") {
		t.Fatalf("start hook must print the absolute waiter, which reads trust live, without -trust:\n%s", started)
	}
	if !regexp.MustCompile(`5xb-wait -session \S+ -ring-transport auto\n`).MatchString(started) {
		t.Fatalf("a new assignment's waiter must default to -ring-transport auto:\n%s", started)
	}
	if held := f.start(t, "chat-2"); !strings.Contains(held, filepath.Join(f.bin, "5xb-vn-release")+" -root "+f.root+" -label dev -number "+vn) {
		t.Fatalf("refusal lacks the absolute release command:\n%s", held)
	}
	f.end(t, "chat-2")
	f.end(t, "chat-1")
	if out, code := f.cmd(t, "", nil, "5xb-vn-unassign", "-label", "dev", "-yes"); code != 0 {
		t.Fatalf("unassign: %s", out)
	}
	if _, err := os.Lstat(filepath.Join(f.project, ".claude")); !os.IsNotExist(err) {
		t.Fatal("unassign left the .claude folder that assign created")
	}
}

func TestAssignSavesTheRingTimeout(t *testing.T) {
	f := setup(t)
	for _, bad := range []string{"4s", "301s", "2.5s"} {
		if out, code := f.cmd(t, "", nil, "5xb-vn-assign", "-label", "dev", "-ring-timeout", bad, "-yes"); code == 0 || !strings.Contains(out, "-ring-timeout") {
			t.Fatalf("-ring-timeout %s accepted: %s", bad, out)
		}
	}
	out, code := f.cmd(t, "", nil, "5xb-vn-assign", "-label", "dev", "-ring-timeout", "20s", "-yes")
	if code != 0 || !strings.Contains(out, "ring for 20s") {
		t.Fatalf("assign: %s", out)
	}
	p := filepath.Join(f.root, "dev", "settings.json")
	b, err := os.ReadFile(p)
	if err != nil || strings.TrimSpace(string(b)) != `{"ringTimeoutSeconds":20}` {
		t.Fatalf("settings.json %q %v", b, err)
	}
	if st, _ := os.Stat(p); st.Mode().Perm() != 0600 {
		t.Fatalf("settings.json mode %v", st.Mode())
	}
}
