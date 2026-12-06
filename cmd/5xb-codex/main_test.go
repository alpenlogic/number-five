package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/alpenlogic/number-five/internal/assignment"
	"github.com/alpenlogic/number-five/internal/claudeadapter"
	"github.com/alpenlogic/number-five/internal/codexadapter"
)

func fixtureAssignment(t *testing.T, root, project, vn, label string) assignment.Assignment {
	t.Helper()
	st, err := assignment.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	a, err := st.Begin(assignment.Request{VN: vn, ServiceURL: "http://127.0.0.1:9", App: "codex", Project: project, Label: label, SessionMode: "exclusive", Ring: "waiter", PlanFor: func(a assignment.Assignment) ([]assignment.Fragment, error) {
		return codexadapter.Plan(st.Root(), a, codexadapter.Options{ServerName: label, Bin: claudeadapter.Binaries{MCP: "/example/5xb-mcp", Hook: "/example/5xb-vn-hook"}})
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err = st.Apply(a.ID, a.Generation); err != nil {
		t.Fatal(err)
	}
	if err = st.Activate(a.ID, a.Generation); err != nil {
		t.Fatal(err)
	}
	a, err = st.Get(a.ID)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func TestSelectionPreservesScopeRevocationAndUserEdits(t *testing.T) {
	root := filepath.Join(t.TempDir(), "private")
	project, _ := assignment.CanonicalProject(t.TempDir())
	a := fixtureAssignment(t, root, project, "d7q2m9x4d1f8a:00000000-0000-4000-8000-000000000001", "outer")
	if _, err := selectBinding(root, project, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(a.StateDir); !os.IsNotExist(err) {
		t.Fatal("selection opened private number state")
	}
	if _, err := selectBinding(root, t.TempDir(), ""); err == nil {
		t.Fatal("outside project admitted")
	}
	nested := filepath.Join(project, "nested")
	if err := os.Mkdir(nested, 0700); err != nil {
		t.Fatal(err)
	}
	n := fixtureAssignment(t, root, nested, "d7q2m9x4d1f8a:00000000-0000-4000-8000-000000000002", "inner")
	b, err := selectBinding(root, nested, "")
	if err != nil || b.a.ID != n.ID {
		t.Fatalf("nearest assignment: %v %+v", err, b)
	}
	if _, err := selectBinding(root, nested, claudeadapter.Ref(a)); err == nil {
		t.Fatal("explicit outer reference bypassed nested scope")
	}
	st, _ := assignment.Open(root)
	if _, err := st.Unassign(n.ID); err != nil {
		t.Fatal(err)
	}
	if err := b.guard(nested); err == nil {
		t.Fatal("selected binding survived revocation")
	}
	raw, _ := os.ReadFile(codexadapter.Config(project))
	changed := bytes.Replace(raw, []byte("/example/5xb-mcp"), []byte("/user/edited-mcp"), 1)
	if err := os.WriteFile(codexadapter.Config(project), changed, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := selectBinding(root, project, ""); err == nil {
		t.Fatal("edited managed command silently overridden")
	}
	got, _ := os.ReadFile(codexadapter.Config(project))
	if !bytes.Equal(got, changed) {
		t.Fatal("selection rewrote user configuration")
	}
}

func TestHostAndTerminalLaunchTogetherThenCleanUp(t *testing.T) {
	root := filepath.Join(t.TempDir(), "private")
	project, _ := assignment.CanonicalProject(t.TempDir())
	a := fixtureAssignment(t, root, project, "d7q2m9x4d1f8a:00000000-0000-4000-8000-000000000001", "v_switch")
	folder := t.TempDir()
	program := filepath.Join(folder, "fake codex")
	quoted := "'" + strings.ReplaceAll(os.Args[0], "'", "'\"'\"'") + "'"
	if err := os.WriteFile(program, []byte("#!/bin/sh\nexec "+quoted+" -test.run=TestCodexProcessFixture -- \"$@\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("NUMBER_FIVE_TEST_LAUNCH", folder)
	mcp := filepath.Join(folder, "5xb-mcp-codex")
	if err := os.WriteFile(mcp, []byte("unused test binary"), 0700); err != nil {
		t.Fatal(err)
	}
	configBefore, _ := os.ReadFile(codexadapter.Config(project))
	var out, diagnostic bytes.Buffer
	err := launch([]string{"-root", root, "-project", project, "-codex", program, "--", "a literal prompt $(never-execute)"}, strings.NewReader(""), &out, &diagnostic, mcp)
	if err != nil {
		t.Fatalf("launch: %v\n%s", err, diagnostic.String())
	}
	var receipt struct {
		Args   []string
		Marker string
		Cwd    string
	}
	if err := json.Unmarshal(out.Bytes(), &receipt); err != nil {
		t.Fatalf("terminal receipt: %v %q", err, out.String())
	}
	if receipt.Marker != claudeadapter.Ref(a) || receipt.Cwd != project || receipt.Args[len(receipt.Args)-1] != "a literal prompt $(never-execute)" {
		t.Fatalf("wrong terminal: %+v", receipt)
	}
	if receipt.Args[0] != "--remote" || !strings.Contains(strings.Join(receipt.Args, " "), "5xb-mcp-codex") {
		t.Fatalf("wrong host/config: %+v", receipt.Args)
	}
	socket := strings.TrimPrefix(receipt.Args[1], "unix://")
	if _, err := os.Stat(filepath.Dir(socket)); !os.IsNotExist(err) {
		t.Fatal("private host directory left behind")
	}
	if _, err := os.Stat(filepath.Join(folder, "host-stopped")); err != nil {
		t.Fatal("owned host was not stopped")
	}
	configAfter, _ := os.ReadFile(codexadapter.Config(project))
	if !bytes.Equal(configBefore, configAfter) {
		t.Fatal("launch changed project configuration")
	}

	t.Setenv("NUMBER_FIVE_TEST_HOST_FAIL", "1")
	if err := os.Remove(filepath.Join(folder, "terminal-started")); err != nil {
		t.Fatal(err)
	}
	if err := launch([]string{"-root", root, "-project", project, "-codex", program}, nil, &bytes.Buffer{}, &bytes.Buffer{}, mcp); err == nil {
		t.Fatal("failed host reported success")
	}
	if _, err := os.Stat(filepath.Join(folder, "terminal-started")); !os.IsNotExist(err) {
		t.Fatal("terminal started after host failure")
	}
	t.Setenv("NUMBER_FIVE_TEST_HOST_FAIL", "")
	t.Setenv("NUMBER_FIVE_TEST_VERSION", "codex-cli 0.168.0")
	if err := launch([]string{"-root", root, "-project", project, "-codex", program}, nil, &bytes.Buffer{}, &bytes.Buffer{}, mcp); err == nil {
		t.Fatal("unqualified host version accepted")
	}
}

func TestLaunchAcceptsOwnedSocketSymlink(t *testing.T) {
	root := filepath.Join(t.TempDir(), "private")
	project, _ := assignment.CanonicalProject(t.TempDir())
	fixtureAssignment(t, root, project, "d7q2m9x4d1f8a:00000000-0000-4000-8000-000000000001", "5xb")
	folder := t.TempDir()
	program := filepath.Join(folder, "fake-codex")
	quoted := "'" + strings.ReplaceAll(os.Args[0], "'", "'\"'\"'") + "'"
	if err := os.WriteFile(program, []byte("#!/bin/sh\nexec "+quoted+" -test.run=TestCodexProcessFixture -- \"$@\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("NUMBER_FIVE_TEST_LAUNCH", folder)
	t.Setenv("NUMBER_FIVE_TEST_HOST_SYMLINK", "socket")
	mcp := filepath.Join(folder, "5xb-mcp-codex")
	if err := os.WriteFile(mcp, nil, 0700); err != nil {
		t.Fatal(err)
	}
	var out, diagnostic bytes.Buffer
	if err := launch([]string{"-root", root, "-project", project, "-codex", program}, nil, &out, &diagnostic, mcp); err != nil {
		t.Fatalf("owned socket link: %v\n%s", err, diagnostic.String())
	}
	var receipt struct{ Args []string }
	if err := json.Unmarshal(out.Bytes(), &receipt); err != nil {
		t.Fatal(err)
	}
	if len(receipt.Args) < 2 || !strings.HasSuffix(receipt.Args[1], ".target") {
		t.Fatalf("terminal did not receive resolved socket: %+v", receipt.Args)
	}
	if _, err := os.Stat(filepath.Dir(strings.TrimPrefix(receipt.Args[1], "unix://"))); !os.IsNotExist(err) {
		t.Fatal("owned private directory left behind")
	}
	if _, err := os.Stat(filepath.Join(folder, "host-stopped")); err != nil {
		t.Fatal("owned host was not stopped")
	}

	// A symlink to a plain file must never start a terminal.
	t.Setenv("NUMBER_FIVE_TEST_HOST_SYMLINK", "file")
	if err := os.Remove(filepath.Join(folder, "terminal-started")); err != nil {
		t.Fatal(err)
	}
	if err := launch([]string{"-root", root, "-project", project, "-codex", program}, nil, &bytes.Buffer{}, &bytes.Buffer{}, mcp); err == nil {
		t.Fatal("link to a non-socket accepted")
	}
	if _, err := os.Stat(filepath.Join(folder, "terminal-started")); !os.IsNotExist(err) {
		t.Fatal("terminal started for a non-socket target")
	}
}

// A fake Codex executable: no model, real Codex host, switch or credential.
func TestCodexProcessFixture(t *testing.T) {
	folder := os.Getenv("NUMBER_FIVE_TEST_LAUNCH")
	if folder == "" {
		return
	}
	var args []string
	for i, s := range os.Args {
		if s == "--" {
			args = os.Args[i+1:]
			break
		}
	}
	if len(args) == 1 && args[0] == "--version" {
		version := os.Getenv("NUMBER_FIVE_TEST_VERSION")
		if version == "" {
			version = qualifiedVersion
		}
		fmt.Println(version)
		os.Exit(0)
	}
	for i, s := range args {
		if s == "app-server" {
			if os.Getenv("NUMBER_FIVE_TEST_HOST_FAIL") != "" {
				os.Exit(4)
			}
			address := strings.TrimPrefix(args[i+2], "unix://")
			target := address
			link := os.Getenv("NUMBER_FIVE_TEST_HOST_SYMLINK")
			if link != "" {
				target += ".target"
			}
			var ln net.Listener
			var err error
			if link == "file" {
				err = os.WriteFile(target, nil, 0600)
			} else {
				ln, err = net.Listen("unix", target)
			}
			if err != nil {
				os.Exit(5)
			}
			if link != "" {
				if err := os.Symlink(target, address); err != nil {
					os.Exit(6)
				}
			}
			ch := make(chan os.Signal, 1)
			signal.Notify(ch, syscall.SIGTERM)
			<-ch
			if ln != nil {
				ln.Close()
			}
			_ = os.WriteFile(filepath.Join(folder, "host-stopped"), []byte("stopped"), 0600)
			os.Exit(0)
		}
	}
	_ = os.WriteFile(filepath.Join(folder, "terminal-started"), []byte("started"), 0600)
	cwd, _ := os.Getwd()
	_ = json.NewEncoder(os.Stdout).Encode(map[string]any{"args": args, "marker": os.Getenv(codexadapter.LaunchEnvironment), "cwd": cwd})
	os.Exit(0)
}

func TestPassthroughCannotSelectAnotherHostOrProject(t *testing.T) {
	for _, s := range []string{"--remote", "--remote=unix:///other", "-C/other", "--cd=/other", "-cfoo=bar", "--config=x=1", "-pother", "exec", "app-server", "fork", "delete"} {
		if terminalArgs([]string{s}) == nil {
			t.Fatalf("accepted %q", s)
		}
	}
	if err := terminalArgs([]string{"resume", "explicit-thread", "--model", "model"}); err != nil {
		t.Fatal(err)
	}
	if err := terminalArgs([]string{"--", "--remote", "delete"}); err != nil {
		t.Fatal("literal prompt rejected:", err)
	}
}
