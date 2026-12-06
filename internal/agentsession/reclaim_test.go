package agentsession

import (
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

// activated gives a chat the number and runs its MCP once, so its mcp.lock
// file exists, then stops that MCP: the state a crashed chat leaves behind.
func activated(t *testing.T, s *Store, id string) (Handle, Lease) {
	t.Helper()
	h := attach(t, s, id)
	l, err := s.AcquireLease(h, 0)
	if err != nil {
		t.Fatal(err)
	}
	lock, err := s.AcquireComponent(h, "mcp")
	if err != nil {
		t.Fatal(err)
	}
	lock.Close()
	return h, l
}

func TestReclaimTakesANumberNoComponentHolds(t *testing.T) {
	f := setup(t, 8)
	a, la := activated(t, f.store, "a")
	b := attach(t, f.store, "b")
	_, err := f.store.AcquireLease(b, 0)
	wantError(t, err, ErrInUse)
	lb, reclaimed, err := f.store.ReclaimLease(b, 0)
	if err != nil || !reclaimed {
		t.Fatalf("reclaim from a dead holder: %v %v", reclaimed, err)
	}
	if lb.Generation <= la.Generation || lb.SessionID != "b" {
		t.Fatalf("new lease %+v", lb)
	}
	wantError(t, f.store.CheckLease(b, la.Generation), ErrConflict)
	if err := f.store.CheckLease(b, lb.Generation); err != nil {
		t.Fatal(err)
	}
	// The old holder is fenced: its lease and its registration are gone.
	if err := f.store.CheckLease(a, la.Generation); err == nil {
		t.Fatal("old holder still passes its lease check")
	}
	if err := f.store.Check(a); err == nil {
		t.Fatal("old holder's registration still current")
	}
	if _, err := f.store.AcquireComponent(a, "wait"); err == nil {
		t.Fatal("old holder could start a component after the reclaim")
	}
	// A second reclaimer finds a live-or-unactivated holder and is refused.
	c := attach(t, f.store, "c")
	_, reclaimed, err = f.store.ReclaimLease(c, 0)
	wantError(t, err, ErrInUse)
	if reclaimed {
		t.Fatal("reported a reclaim that did not happen")
	}
}

func TestReclaimRefusesAHolderThatMayBeAlive(t *testing.T) {
	for _, tc := range []struct {
		name string
		prep func(t *testing.T, s *Store, a Handle) func()
	}{
		{"mcp running", func(t *testing.T, s *Store, a Handle) func() {
			l, err := s.AcquireComponent(a, "mcp")
			if err != nil {
				t.Fatal(err)
			}
			return func() { l.Close() }
		}},
		{"mcp exited, waiter still running", func(t *testing.T, s *Store, a Handle) func() {
			l, err := s.AcquireComponent(a, "wait")
			if err != nil {
				t.Fatal(err)
			}
			return func() { l.Close() }
		}},
		{"adapter running", func(t *testing.T, s *Store, a Handle) func() {
			l, err := s.AcquireComponent(a, "adapter")
			if err != nil {
				t.Fatal(err)
			}
			return func() { l.Close() }
		}},
		{"lock file is a symlink", func(t *testing.T, s *Store, a Handle) func() {
			p := filepath.Join(a.Directory, "wait.lock")
			if err := os.Symlink(filepath.Join(a.Directory, "mcp.lock"), p); err != nil {
				t.Fatal(err)
			}
			return func() {}
		}},
		{"lock file readable by others", func(t *testing.T, s *Store, a Handle) func() {
			if err := os.Chmod(filepath.Join(a.Directory, "mcp.lock"), 0644); err != nil {
				t.Fatal(err)
			}
			return func() {}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := setup(t, 8)
			a, la := activated(t, f.store, "a")
			done := tc.prep(t, f.store, a)
			defer done()
			b := attach(t, f.store, "b")
			_, reclaimed, err := f.store.ReclaimLease(b, 0)
			wantError(t, err, ErrInUse)
			if reclaimed {
				t.Fatal("reported a reclaim")
			}
			if err := f.store.CheckLease(a, la.Generation); err != nil {
				t.Fatalf("refused reclaim disturbed the holder: %v", err)
			}
		})
	}
}

// A holder whose MCP has not pinned it yet (the gap between the start hook
// and the first MCP check), or one from a release that never takes mcp.lock,
// has no activation marker and is never reclaimed, even with no lock held.
func TestReclaimRefusesAnUnactivatedHolder(t *testing.T) {
	f := setup(t, 8)
	a := attach(t, f.store, "a")
	la, err := f.store.AcquireLease(a, 0)
	if err != nil {
		t.Fatal(err)
	}
	// A beta.7 waiter ran and exited: wait.lock exists, mcp.lock does not.
	w, err := f.store.AcquireComponent(a, "wait")
	if err != nil {
		t.Fatal(err)
	}
	w.Close()
	b := attach(t, f.store, "b")
	_, _, err = f.store.ReclaimLease(b, 0)
	wantError(t, err, ErrInUse)
	if err := f.store.CheckLease(a, la.Generation); err != nil {
		t.Fatal(err)
	}
}

// The holder's own chat, starting again, keeps the existing AcquireLease path:
// ReclaimLease never treats its own lease as something to take.
func TestReclaimLeavesOwnAndFreeLeasesToAcquire(t *testing.T) {
	f := setup(t, 8)
	a, _ := activated(t, f.store, "a")
	_, _, err := f.store.ReclaimLease(a, 0)
	wantError(t, err, ErrInUse)
	g := setup(t, 8)
	b := attach(t, g.store, "b")
	_, _, err = g.store.ReclaimLease(b, 0)
	wantError(t, err, ErrInUse)
}

func TestConcurrentReclaimersHaveOneWinner(t *testing.T) {
	f := setup(t, 8)
	activated(t, f.store, "a")
	other, err := Open(f.cfg)
	if err != nil {
		t.Fatal(err)
	}
	b := attach(t, f.store, "b")
	c := attach(t, f.store, "c")
	var wg sync.WaitGroup
	errs := make([]error, 2)
	won := make([]bool, 2)
	for i, pair := range []struct {
		s *Store
		h Handle
	}{{f.store, b}, {other, c}} {
		wg.Add(1)
		go func(i int, s *Store, h Handle) {
			defer wg.Done()
			_, won[i], errs[i] = s.ReclaimLease(h, 0)
		}(i, pair.s, pair.h)
	}
	wg.Wait()
	if won[0] == won[1] {
		t.Fatalf("reclaim race: won %v, errors %v", won, errs)
	}
	for i := range errs {
		if !won[i] && !errors.Is(errs[i], ErrInUse) {
			t.Fatalf("loser error %v", errs[i])
		}
	}
}

// A reclaim that sees the holder resume first (its MCP pins again) is refused;
// one that wins first fences the resumed holder's components.
func TestReclaimAndHolderRestartAreSerialized(t *testing.T) {
	f := setup(t, 8)
	a, la := activated(t, f.store, "a")
	b := attach(t, f.store, "b")
	if _, reclaimed, err := f.store.ReclaimLease(b, 0); err != nil || !reclaimed {
		t.Fatal(err)
	}
	// The old chat comes back with the same session: it registers afresh but
	// cannot take the number back while b holds it with a live MCP.
	mb, err := f.store.AcquireComponent(b, "mcp")
	if err != nil {
		t.Fatal(err)
	}
	defer mb.Close()
	a2 := attach(t, f.store, "a")
	if a2.Generation == a.Generation {
		t.Fatal("a resumed on its retired incarnation")
	}
	_, err = f.store.AcquireLease(a2, 0)
	wantError(t, err, ErrInUse)
	_, _, err = f.store.ReclaimLease(a2, 0)
	wantError(t, err, ErrInUse)
	wantError(t, f.store.CheckLease(a2, la.Generation), ErrConflict)
}
