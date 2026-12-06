package dataroot

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func mkdir(t *testing.T, p string) {
	t.Helper()
	if err := os.MkdirAll(p, 0700); err != nil {
		t.Fatal(err)
	}
}

func TestDefaultRootRefusesUnmigratedData(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	if err := CheckRoot(Home(home)); err != nil {
		t.Fatalf("a fresh install refused: %v", err)
	}
	mkdir(t, OldHome(home))
	var p *PendingError
	if err := CheckRoot(Home(home)); !errors.As(err, &p) || p.Old != OldHome(home) {
		t.Fatalf("unmigrated data not refused: %v", err)
	}
	if err := CheckRoot(filepath.Join(home, "elsewhere")); err != nil {
		t.Fatalf("an explicit folder was refused: %v", err)
	}

	// A complete migration: marker and stamp from the same run.
	mkdir(t, Home(home))
	os.WriteFile(filepath.Join(Home(home), Stamp), []byte(`{"migration":"m1","from":"`+OldHome(home)+`"}`), 0600)
	os.WriteFile(filepath.Join(OldHome(home), Marker), []byte(`{"migration":"m1","movedTo":"`+Home(home)+`"}`), 0600)
	if err := CheckRoot(Home(home)); err != nil {
		t.Fatalf("a completed migration refused: %v", err)
	}
	os.WriteFile(filepath.Join(Home(home), Stamp), []byte(`{"migration":"m2","from":"`+OldHome(home)+`"}`), 0600)
	if err := CheckRoot(Home(home)); err == nil {
		t.Fatal("a marker from another migration was accepted")
	}
}

func TestSwitchRefusesUnmigratedData(t *testing.T) {
	prefix := t.TempDir()
	if err := CheckSwitch(prefix); err != nil {
		t.Fatal(err)
	}
	mkdir(t, OldSwitchVar(prefix))
	if err := CheckSwitch(prefix); err == nil {
		t.Fatal("unmigrated switch data not refused")
	}
}
