package onboarding

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestStateBusyOnlyForLockContention(t *testing.T) {
	dir := t.TempDir()
	openTest(t, dir, nil)
	_, err := Open(Config{StateDir: dir, SwitchURL: "http://127.0.0.1:8087"})
	if !errors.Is(err, ErrStateBusy) || err.Error() != "this endpoint state is already owned by another MCP process" {
		t.Fatalf("second MCP open: %v", err)
	}
	linked := t.TempDir()
	os.Symlink(filepath.Join(dir, ".mcp.lock"), filepath.Join(linked, ".mcp.lock"))
	if _, err := Open(Config{StateDir: linked, SwitchURL: "http://127.0.0.1:8087"}); err == nil || errors.Is(err, ErrStateBusy) {
		t.Fatalf("a symlinked lock was reported as busy or accepted: %v", err)
	}
	w, err := OpenWaiter(Config{StateDir: dir, SwitchURL: "http://127.0.0.1:8087"})
	if errors.Is(err, ErrStateBusy) {
		t.Fatalf("waiter lock is separate from the MCP lock: %v", err)
	}
	if w != nil {
		w.Close()
	}
}
