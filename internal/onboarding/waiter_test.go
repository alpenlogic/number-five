package onboarding

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestWaiterRunsBesideMCPAndWritesOnlyItsPositions(t *testing.T) {
	dir := t.TempDir()
	enroll := 0
	client := fakeClient(t, &enroll, false)
	cfg := Config{StateDir: dir, SwitchURL: "http://127.0.0.1:8087", PublicURL: "http://127.0.0.1:18087", Client: client}
	if _, err := OpenWaiter(cfg); err == nil {
		t.Fatal("a waiter opened a directory with no identity")
	}
	e := openTest(t, dir, client)
	if _, err := e.Enroll(context.Background(), testAccount, "endpoint"); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, "processed-cursors.json")); err != nil {
		t.Fatal(err)
	}
	w, err := OpenWaiter(cfg)
	if err != nil {
		t.Fatalf("waiter beside the MCP owner: %v", err)
	}
	defer w.Close()
	if _, err := OpenWaiter(cfg); err == nil {
		t.Fatal("a second waiter ran for the same number")
	}
	other := cfg
	other.PublicURL = "http://127.0.0.1:9999"
	w.Close()
	if _, err := OpenWaiter(other); err == nil {
		t.Fatal("a waiter used an identity bound to another service")
	}
	w, err = OpenWaiter(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	if _, err := w.Pending(context.Background(), time.Millisecond); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "processed-cursors.json")); !os.IsNotExist(err) {
		t.Fatal("the waiter wrote processed cursors")
	}
	if p, err := w.WaitPositions(); err != nil || p.InboxAfter != 0 || len(p.Calls) != 0 {
		t.Fatalf("fresh positions = %+v, %v", p, err)
	}
	want := WaitPositions{InboxAfter: 7, Calls: []string{"call-a"}}
	if err := w.SaveWaitPositions(want); err != nil {
		t.Fatal(err)
	}
	if p, err := w.WaitPositions(); err != nil || p.InboxAfter != 7 || len(p.Calls) != 1 || p.Calls[0] != "call-a" {
		t.Fatalf("positions = %+v, %v", p, err)
	}
	if st, err := os.Stat(filepath.Join(dir, waitPositionsFile)); err != nil || st.Mode().Perm() != 0600 {
		t.Fatalf("positions file not private: %v", err)
	}
}
