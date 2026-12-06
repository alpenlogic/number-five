package assignment

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

const vnC = "d7q2m9x4d1f8a:00000000-0000-4000-8000-000000000003"

func trustFor(t *testing.T, s *Store, id string) Trust {
	t.Helper()
	tr, err := s.TrustFor(id)
	if err != nil {
		t.Fatal(err)
	}
	return tr
}

func TestTrustAddRemoveAndNames(t *testing.T) {
	s, project := setup(t)
	a := assign(t, s, request(vnA, project))
	if tr := trustFor(t, s, a.ID); tr.Trusted(vnC) || tr.Display(vnC) != vnC || len(tr.List()) != 0 {
		t.Fatal("a new assignment trusts nothing and names nothing")
	}
	if err := s.AddTrust(a.ID, vnC, "Codex"); err != nil {
		t.Fatal(err)
	}
	tr := trustFor(t, s, a.ID)
	if !tr.Trusted(vnC) || tr.Display(vnC) != "Codex ("+vnC+")" || !slices.Equal(tr.List(), []string{vnC}) {
		t.Fatalf("after add: trusted %v, display %q", tr.Trusted(vnC), tr.Display(vnC))
	}
	if err := s.RemoveTrust(a.ID, vnC); err != nil {
		t.Fatal(err)
	}
	tr = trustFor(t, s, a.ID)
	if tr.Trusted(vnC) || tr.Display(vnC) != "Codex ("+vnC+")" {
		t.Fatal("remove un-trusts but keeps the holder's name")
	}
	if err := s.AddTrust(a.ID, vnA, ""); err == nil {
		t.Fatal("a number trusting itself must be refused")
	}
	if err := s.AddTrust(a.ID, vnC, "bad\nname"); err == nil {
		t.Fatal("a name with a control character must be refused")
	}
}

func TestOwnNumbersOptInIsOffByDefaultAndRemovalWins(t *testing.T) {
	s, project := setup(t)
	a := assign(t, s, request(vnA, project))
	other, err := CanonicalProject(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	r := request(vnB, other)
	r.Label = "reviewer"
	assign(t, s, r)
	tr := trustFor(t, s, a.ID)
	if tr.Trusted(vnB) {
		t.Fatal("own numbers must not trust each other by default")
	}
	if tr.Display(vnB) != "reviewer ("+vnB+")" {
		t.Fatalf("an own number is named by its label: %q", tr.Display(vnB))
	}
	if err := s.SetOwnNumbers(true); err != nil {
		t.Fatal(err)
	}
	if tr := trustFor(t, s, a.ID); !tr.Trusted(vnB) || tr.Trusted(vnC) || tr.Trusted(vnA) {
		t.Fatal("the opt-in trusts own numbers only, never a stranger or itself")
	}
	if err := s.RemoveTrust(a.ID, vnB); err != nil {
		t.Fatal(err)
	}
	if trustFor(t, s, a.ID).Trusted(vnB) {
		t.Fatal("an explicit removal stays in force while the opt-in is on")
	}
	if err := s.AddTrust(a.ID, vnB, ""); err != nil || !trustFor(t, s, a.ID).Trusted(vnB) {
		t.Fatal("adding again cancels the removal")
	}
}

func TestEnrolledNumbersCountAsOwn(t *testing.T) {
	s, project := setup(t)
	a := assign(t, s, request(vnA, project))
	dir, err := s.NumberDir(vnC)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := s.SetOwnNumbers(true); err != nil {
		t.Fatal(err)
	}
	if !trustFor(t, s, a.ID).Trusted(vnC) {
		t.Fatal("an enrolled, unassigned number in the store is one of the holder's own")
	}
}

func TestUnreadableTrustListFailsClosed(t *testing.T) {
	s, project := setup(t)
	a := assign(t, s, request(vnA, project))
	if err := s.AddTrust(a.ID, vnC, ""); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(s.Root(), trustFile)
	for name, mutate := range map[string]func() error{
		"corrupt":        func() error { return os.WriteFile(path, []byte(`{"version":1,"names":{"x":"y"}}`), 0600) },
		"unknown":        func() error { return os.WriteFile(path, []byte(`{"version":1,"everyone":true}`), 0600) },
		"group-readable": func() error { return os.Chmod(path, 0640) },
	} {
		os.Remove(path)
		if err := os.WriteFile(path, []byte(`{"version":1}`), 0600); err != nil {
			t.Fatal(err)
		}
		if err := mutate(); err != nil {
			t.Fatal(err)
		}
		if _, err := s.TrustFor(a.ID); err == nil {
			t.Fatalf("%s trust list must be refused", name)
		}
		if err := s.AddTrust(a.ID, vnC, ""); err == nil {
			t.Fatalf("%s trust list must not be overwritten by a writer", name)
		}
	}
}

func TestTrustNeedsALiveAssignment(t *testing.T) {
	s, project := setup(t)
	a := assign(t, s, request(vnA, project))
	if _, err := s.Unassign(a.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.AddTrust(a.ID, vnC, ""); err == nil {
		t.Fatal("trusting for a removed assignment must be refused")
	}
}

func TestTrustedSetCarriesHolderNames(t *testing.T) {
	s, project := setup(t)
	a := assign(t, s, request(vnA, project))
	other, err := CanonicalProject(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	r := request(vnB, other)
	r.Label = "reviewer"
	assign(t, s, r)
	if err := s.AddTrust(a.ID, vnC, "Codex"); err != nil {
		t.Fatal(err)
	}
	set, names, err := s.TrustedSet(a.ID)
	if err != nil || !set[vnC] || set[vnB] {
		t.Fatalf("set %v, %v", set, err)
	}
	if names[vnC] != "Codex" || names[vnB] != "reviewer" {
		t.Fatalf("names: holder -name and own labels expected, got %v", names)
	}
}
