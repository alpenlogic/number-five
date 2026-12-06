package agentsession

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestReview161ReclaimRejectsSymlinkedIncarnationParent(t *testing.T) {
	f := setup(t, 8)
	a, _ := activated(t, f.store, "holder")
	live, err := f.store.AcquireComponent(a, "mcp")
	if err != nil {
		t.Fatal(err)
	}
	defer live.Close()
	parent := filepath.Dir(a.Directory)
	if err := os.Rename(parent, parent+"-saved"); err != nil {
		t.Fatal(err)
	}
	fake := parent + "-replacement"
	fakeGeneration := filepath.Join(fake, filepath.Base(a.Directory))
	if err := os.MkdirAll(fakeGeneration, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fakeGeneration, "mcp.lock"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(fake, parent); err != nil {
		t.Fatal(err)
	}
	other := attach(t, f.store, "other")
	_, reclaimed, err := f.store.ReclaimLease(other, 0)
	if !errors.Is(err, ErrInUse) || reclaimed {
		t.Fatalf("reclaim followed a symlinked incarnation parent past a live component: reclaimed=%v err=%v", reclaimed, err)
	}
}
