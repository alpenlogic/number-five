package codexruntime

import (
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestResolveSocketOwnershipAndType(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "codex-socket-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	target := filepath.Join(dir, "socket")
	ln, err := net.Listen("unix", target)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	link := filepath.Join(dir, "link")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{target, link} {
		got, err := ResolveSocket(path)
		if err != nil {
			t.Fatalf("resolve %s: %s, %v", path, got, err)
		}
		info, err := os.Lstat(got)
		want, statErr := os.Stat(target)
		if err != nil || statErr != nil || info.Mode()&os.ModeSocket == 0 || !os.SameFile(info, want) {
			t.Fatalf("resolved path is not the target socket: %s, %v, %v", got, err, statErr)
		}
	}
	// Exercise foreign ownership without requiring root/chown: these real
	// files belong to our UID, so they are foreign to a different expected UID.
	if _, _, err := resolveSocket(link, os.Getuid()+1); err == nil || !strings.Contains(err.Error(), "link not of this user's") {
		t.Fatalf("foreign link accepted: %v", err)
	}
	if _, _, err := resolveSocket(target, os.Getuid()+1); err == nil || !strings.Contains(err.Error(), "not a socket of this user's") {
		t.Fatalf("foreign socket accepted: %v", err)
	}
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	plain := filepath.Join(dir, "plain")
	if err := os.WriteFile(plain, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(plain, link); err != nil {
		t.Fatal(err)
	}
	if _, err := ResolveSocket(link); err == nil {
		t.Fatal("non-socket target accepted")
	}
	if err := os.Remove(plain); err != nil {
		t.Fatal(err)
	}
	if _, err := ResolveSocket(link); !os.IsNotExist(err) {
		t.Fatalf("dangling link: %v", err)
	}
}
