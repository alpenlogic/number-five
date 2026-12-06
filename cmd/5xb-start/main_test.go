package main

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestBrewPrefix(t *testing.T) {
	if got := brewPrefix("/opt/homebrew/Cellar/number-five/0.1.0-beta.5/bin/5xb-start"); got != "/opt/homebrew" {
		t.Fatalf("Cellar path: %q", got)
	}
	prefix := t.TempDir()
	os.MkdirAll(filepath.Join(prefix, "Cellar", "number-five"), 0o755)
	if got := brewPrefix(filepath.Join(prefix, "bin", "5xb-start")); got != prefix {
		t.Fatalf("linked path: %q", got)
	}
	if got := brewPrefix(filepath.Join(t.TempDir(), "bin", "5xb-start")); got != "" {
		t.Fatalf("install without Homebrew: %q", got)
	}
}

func TestRestartAgain(t *testing.T) {
	for _, c := range []struct {
		code     int
		ran      time.Duration
		stopping bool
		restart  int
		want     bool
	}{
		{75, time.Second, false, 75, true},
		{75, time.Second, true, 75, false},
		{0, time.Hour, false, 75, false},
		{1, time.Second, false, 75, false},
		{1, time.Minute, false, 75, true},
		{75, time.Second, false, 0, false},
		{0, time.Second, false, 0, true},
		{0, time.Second, true, 0, false},
	} {
		if got := restartAgain(c.code, c.ran, c.stopping, c.restart); got != c.want {
			t.Errorf("restartAgain(%d, %v, %v, %d) = %v", c.code, c.ran, c.stopping, c.restart, got)
		}
	}
}

func TestAtLoginAddsOneLineAndRemovesIt(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("SHELL", "/bin/zsh")
	rc := filepath.Join(home, ".zshrc")
	os.WriteFile(rc, []byte("export PATH=/x:$PATH"), 0o644)
	s := setup{self: "/opt/homebrew/bin/5xb-start", config: "/opt/homebrew/etc/5xb/it's.json"}
	for i := 0; i < 2; i++ {
		if code := atLogin(s, true, io.Discard); code != 0 {
			t.Fatalf("add: %d", code)
		}
	}
	data, _ := os.ReadFile(rc)
	if strings.Count(string(data), marker) != 1 || !strings.HasPrefix(string(data), "export PATH=/x:$PATH\n") {
		t.Fatalf("after adding twice:\n%s", data)
	}
	if !strings.Contains(string(data), `'/opt/homebrew/etc/5xb/it'\''s.json'`) {
		t.Fatalf("configuration not quoted for the shell:\n%s", data)
	}
	if code := atLogin(s, false, io.Discard); code != 0 {
		t.Fatalf("remove: %d", code)
	}
	if data, _ := os.ReadFile(rc); string(data) != "export PATH=/x:$PATH\n" {
		t.Fatalf("after removing:\n%q", data)
	}
}

// fakeSwitch writes a stand-in for the switch binary.
func fakeSwitch(t *testing.T, script string) setup {
	dir := t.TempDir()
	bin := filepath.Join(dir, "5xb")
	os.WriteFile(bin, []byte("#!/bin/sh\n"+script), 0o755)
	return setup{switchBin: bin, config: filepath.Join(dir, "5xb.json"), stateDir: filepath.Join(dir, "state"), pidFile: filepath.Join(dir, "state", "5xb-start.pid"), restartCode: 75}
}

func TestSuperviseRestartsAfterMaintenanceExit(t *testing.T) {
	count := filepath.Join(t.TempDir(), "runs")
	s := fakeSwitch(t, `n=$(cat "`+count+`" 2>/dev/null || echo 0); n=$((n+1)); echo $n > "`+count+`"; [ $n -eq 1 ] && exit 75; exit 0`)
	if code := supervise(s, make(chan os.Signal), t.Logf); code != 0 {
		t.Fatalf("supervise: %d", code)
	}
	if data, _ := os.ReadFile(count); strings.TrimSpace(string(data)) != "2" {
		t.Fatalf("runs: %q", data)
	}
	if _, err := os.Stat(s.pidFile); !os.IsNotExist(err) {
		t.Fatalf("PID file left behind: %v", err)
	}
}

func TestSuperviseHoldsLockAndStopsOnSignal(t *testing.T) {
	s := fakeSwitch(t, "exec sleep 30\n")
	signals := make(chan os.Signal, 1)
	done := make(chan int)
	go func() { done <- supervise(s, signals, t.Logf) }()
	deadline := time.Now().Add(5 * time.Second)
	for s.supervisor() != os.Getpid() {
		if time.Now().After(deadline) {
			t.Fatal("the supervisor never held the PID file")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if code := supervise(s, make(chan os.Signal), t.Logf); code != 0 {
		t.Fatalf("a second supervisor should leave the first alone: %d", code)
	}
	signals <- syscall.SIGTERM
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the supervisor did not stop on SIGTERM")
	}
	if s.supervisor() != 0 {
		t.Fatal("the lock outlived the supervisor")
	}
}
