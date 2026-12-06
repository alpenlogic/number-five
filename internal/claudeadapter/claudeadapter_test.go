package claudeadapter

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alpenlogic/number-five/internal/assignment"
)

func TestHookCommandSurvivesTheShellWithAwkwardPaths(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "my tools's dir")
	os.MkdirAll(dir, 0700)
	hook := filepath.Join(dir, "5xb-vn-hook")
	os.WriteFile(hook, []byte("#!/bin/sh\nfor a; do printf '[%s]\\n' \"$a\"; done\n"), 0700)
	root := filepath.Join(t.TempDir(), `odd "root" $HOME`)
	a := assignment.Assignment{ID: "00000000-0000-4000-8000-0000000000aa", Generation: 3, App: "claude", Project: "/p", StateDir: "/s", ServiceURL: "http://127.0.0.1:8087", Ring: "channel"}
	frags, err := Plan(root, a, Options{Home: "/h", Bin: Binaries{MCP: "/bin/mcp", Hook: hook}})
	if err != nil {
		t.Fatal(err)
	}
	var start struct {
		Hooks []struct{ Command string } `json:"hooks"`
	}
	json.Unmarshal(frags[1].Value, &start)
	out, err := exec.Command("/bin/sh", "-c", start.Hooks[0].Command).CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	want := "[claude]\n[start]\n[-root]\n[" + root + "]\n[-assignment]\n[00000000-0000-4000-8000-0000000000aa:3]\n"
	if string(out) != want {
		t.Fatalf("arguments:\n%s\nwant:\n%s", out, want)
	}
	var server struct {
		Args []string `json:"args"`
	}
	json.Unmarshal(frags[0].Value, &server)
	if got := strings.Join(server.Args, " "); !strings.HasSuffix(got, "-assignment 00000000-0000-4000-8000-0000000000aa:3 -channel") {
		t.Fatalf("server args %q", got)
	}
	if frags[0].Key[1] != "/p" || frags[0].Path != "/h/.claude.json" {
		t.Fatalf("server fragment %+v", frags[0])
	}
	frags, err = Plan(root, a, Options{Home: "/h", Bin: Binaries{MCP: "/bin/mcp", Hook: hook}, Transport: "auto"})
	if err != nil {
		t.Fatal(err)
	}
	json.Unmarshal(frags[0].Value, &server)
	json.Unmarshal(frags[1].Value, &start)
	if !strings.HasSuffix(strings.Join(server.Args, " "), "-channel -ring-transport auto") || !strings.HasSuffix(start.Hooks[0].Command, " -ring-transport auto") {
		t.Fatalf("the chosen transport must reach the channel and the start hook: %q %q", server.Args, start.Hooks[0].Command)
	}
	if _, err := Plan(root, a, Options{Home: "/h", Bin: Binaries{MCP: "/bin/mcp", Hook: hook}, Transport: "udp"}); err == nil {
		t.Fatal("planned an unknown transport")
	}
	if _, err := Plan(root, assignment.Assignment{App: "codex"}, Options{}); err == nil {
		t.Fatal("planned a codex assignment")
	}
}

func TestParseRef(t *testing.T) {
	if id, gen, err := ParseRef("abc:7"); err != nil || id != "abc" || gen != 7 {
		t.Fatal(id, gen, err)
	}
	for _, bad := range []string{"abc", "abc:0", ":1", "abc:x"} {
		if _, _, err := ParseRef(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}
