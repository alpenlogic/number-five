package main

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCodexCustomConfigDoesNotInvokeDefaultBrewService(t *testing.T) {
	prefix := t.TempDir()
	exe := filepath.Join(prefix, "Cellar", "number-five", "test", "bin", "5xb-start")
	if err := os.MkdirAll(filepath.Dir(exe), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(prefix, "bin"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(exe, []byte("#!/bin/sh\nexit 0\n"), 0755); err != nil {
		t.Fatal(err)
	}
	called := filepath.Join(prefix, "brew-was-called")
	brew := "#!/bin/sh\nprintf called > " + quote(called) + "\nexit 1\n"
	if err := os.WriteFile(filepath.Join(prefix, "bin", "brew"), []byte(brew), 0755); err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(t.TempDir(), "another-switch.json")
	b, _ := json.Marshal(map[string]any{"address": "127.0.0.1:9", "logDirectory": filepath.Join(prefix, "var", "custom", "logs")})
	if err := os.WriteFile(config, b, 0600); err != nil {
		t.Fatal(err)
	}
	s, err := locate(config, exe)
	if err != nil {
		t.Fatal(err)
	}
	if code := start(s, false, true, io.Discard); code != 0 {
		t.Fatalf("fake background start: %d", code)
	}
	if _, err := os.Stat(called); !os.IsNotExist(err) {
		t.Fatal("custom-config start invoked Homebrew's unrelated default service")
	}
}

func TestCodexRemoveLoginPreservesUnownedMarkerMention(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("SHELL", "/bin/zsh")
	rc := filepath.Join(home, ".zshrc")
	original := "# Help text mentions " + marker + " as an example, not a registered command.\nexport KEEP=1\n"
	if err := os.WriteFile(rc, []byte(original), 0644); err != nil {
		t.Fatal(err)
	}
	if code := atLogin(setup{}, false, io.Discard); code != 0 {
		t.Fatalf("remove: %d", code)
	}
	got, err := os.ReadFile(rc)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != original {
		t.Fatal("unregistering deleted unrelated shell startup content that merely mentioned the marker")
	}
}

func TestCodexSupervisorRejectsSymlinkPIDFile(t *testing.T) {
	s := fakeSwitch(t, "exit 0\n")
	if err := os.MkdirAll(s.stateDir, 0700); err != nil {
		t.Fatal(err)
	}
	victim := filepath.Join(t.TempDir(), "unrelated-settings")
	if err := os.WriteFile(victim, []byte("keep me\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(victim, s.pidFile); err != nil {
		t.Fatal(err)
	}
	code := supervise(s, make(chan os.Signal), t.Logf)
	got, err := os.ReadFile(victim)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "keep me\n" {
		t.Fatal("supervisor followed PID-file symlink and truncated unrelated settings")
	}
	if code == 0 {
		t.Fatal("unsafe PID file must be refused")
	}
}

func TestCodexRelativeConfigKeepsCallerWorkingDirectory(t *testing.T) {
	caller := t.TempDir()
	t.Chdir(caller)
	output := filepath.Join(caller, "actual-working-directory")
	exe := filepath.Join(caller, "5xb-start")
	if err := os.WriteFile(filepath.Join(caller, "5xb"), []byte("#!/bin/sh\npwd > "+quote(output)+"\n"), 0755); err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(caller, "config.json")
	if err := os.WriteFile(config, []byte(`{"address":"127.0.0.1:9","logDirectory":"state/logs","restartExitCode":75}`), 0600); err != nil {
		t.Fatal(err)
	}
	s, err := locate(config, exe)
	if err != nil {
		t.Fatal(err)
	}
	if code := supervise(s, make(chan os.Signal), t.Logf); code != 0 {
		t.Fatalf("supervise: %d", code)
	}
	got, err := os.ReadFile(output)
	if err != nil {
		t.Fatal(err)
	}
	realCaller, _ := filepath.EvalSymlinks(caller)
	realGot, _ := filepath.EvalSymlinks(strings.TrimSpace(string(got)))
	if realGot != realCaller {
		t.Fatalf("relative paths now resolve under %q instead of caller %q", realGot, realCaller)
	}
}
