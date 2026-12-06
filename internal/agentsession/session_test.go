package agentsession

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

var revoked = errors.New("assignment revoked")

type testClock struct {
	mu    sync.Mutex
	value time.Time
}

func (c *testClock) now() time.Time      { c.mu.Lock(); defer c.mu.Unlock(); return c.value }
func (c *testClock) add(d time.Duration) { c.mu.Lock(); defer c.mu.Unlock(); c.value = c.value.Add(d) }

type fixture struct {
	store *Store
	cfg   Config
	deny  *atomic.Bool
	clock *testClock
}

func setup(t *testing.T, limit int) fixture {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	project, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	b := Binding{AssignmentID: "00000000-0000-4000-8000-000000000001", Generation: 1,
		VN: "d7q2m9x4d1f8a:00000000-0000-4000-8000-000000000002", ServiceURL: "http://127.0.0.1:8087", App: "codex", Project: project}
	deny := &atomic.Bool{}
	clock := &testClock{value: time.Date(2026, 11, 7, 0, 0, 0, 0, time.UTC)}
	cfg := Config{Directory: dir, Binding: b, MaxSessions: limit, Now: clock.now, Authorize: func(got Binding) error {
		if got != b {
			return ErrInvalid
		}
		if deny.Load() {
			return revoked
		}
		return nil
	}}
	s, err := Open(cfg)
	if err != nil {
		st, _ := os.Lstat(dir)
		t.Fatalf("open: %v; directory mode %v; current uid %d", err, st.Mode(), os.Getuid())
	}
	return fixture{s, cfg, deny, clock}
}
func attach(t *testing.T, s *Store, id string) Handle {
	t.Helper()
	h, err := s.Attach(id)
	if err != nil {
		t.Fatal(err)
	}
	return h
}
func wantError(t *testing.T, err, want error) {
	t.Helper()
	if !errors.Is(err, want) {
		t.Fatalf("got %v, want %v", err, want)
	}
}

func TestResumeKeepsComponentsAndRejectsDelayedEnd(t *testing.T) {
	f := setup(t, 8)
	a := attach(t, f.store, "chat-a")
	lock, err := f.store.AcquireComponent(a, "mcp")
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if err = f.store.WritePositions(a, Processed, Positions{InboxAfter: 12}); err != nil {
		t.Fatal(err)
	}
	f.clock.add(time.Hour)
	b := attach(t, f.store, "chat-a")
	if b.Generation != a.Generation || b.Directory != a.Directory || b.Attachment <= a.Attachment {
		t.Fatal("resume replaced the registration or lost event ordering")
	}
	if err = f.store.Check(a); err != nil {
		t.Fatalf("running component stranded on resume: %v", err)
	}
	wantError(t, f.store.Retire(a), ErrStale)
	if err = f.store.CheckDelivery(b); err != nil {
		t.Fatal(err)
	}
	p, err := f.store.ReadPositions(b, Processed)
	if err != nil || p.InboxAfter != 12 {
		t.Fatalf("positions lost: %+v %v", p, err)
	}
	if err = f.store.Retire(b); err != nil {
		t.Fatal(err)
	}
	if err = f.store.Retire(b); err != nil {
		t.Fatalf("duplicate correlated end was not idempotent: %v", err)
	}
	wantError(t, f.store.Check(a), ErrStale)
	if _, err = os.Stat(filepath.Join(a.Directory, "mcp.lock")); err != nil {
		t.Fatal("retirement unlinked a held lock")
	}
	c := attach(t, f.store, "chat-a")
	if c.Generation != a.Generation+1 || c.Directory == a.Directory {
		t.Fatal("retired registration was revived")
	}
	p, err = f.store.ReadPositions(c, Processed)
	if err != nil || p.InboxAfter != 12 {
		t.Fatal("replacement did not inherit processed positions")
	}
	wantError(t, f.store.WritePositions(a, Processed, Positions{InboxAfter: 99}), ErrStale)
	// Even a legacy direct writer remains confined to the historical directory.
	if err = writeJSON(filepath.Join(a.Directory, "processed.json"), Positions{InboxAfter: 99}); err != nil {
		t.Fatal(err)
	}
	p, err = f.store.ReadPositions(c, Processed)
	if err != nil || p.InboxAfter != 12 {
		t.Fatal("old incarnation overwrote replacement state")
	}
	newLock, err := f.store.AcquireComponent(c, "mcp")
	if err != nil {
		t.Fatal(err)
	}
	defer newLock.Close()
	if err = lock.Close(); err != nil {
		t.Fatal(err)
	}
	_, err = f.store.AcquireComponent(c, "mcp")
	wantError(t, err, ErrInUse)
}

func TestSharedPositionsAndConnectionFloorsAreIndependent(t *testing.T) {
	f := setup(t, 8)
	a := attach(t, f.store, "chat-a")
	b := attach(t, f.store, "chat-b")
	for _, h := range []Handle{a, b} {
		for _, name := range []string{"mcp", "wait"} {
			l, err := f.store.AcquireComponent(h, name)
			if err != nil {
				t.Fatal(err)
			}
			defer l.Close()
		}
	}
	c1 := ConnectionPosition{CallID: "call", ConnectionID: "old-connection", After: 20, HistoryFloor: 3}
	c2 := ConnectionPosition{CallID: "call", ConnectionID: "new-connection", After: 30, HistoryFloor: 29}
	p := Positions{InboxAfter: 8, Connections: map[string]ConnectionPosition{ConnectionKey(c1.CallID, c1.ConnectionID): c1}, Invitations: []string{"invitation-1"}}
	if err := f.store.WritePositions(a, Notified, p); err != nil {
		t.Fatal(err)
	}
	for _, kind := range []PositionKind{Processed, Notified} {
		got, err := f.store.ReadPositions(b, kind)
		if err != nil || got.InboxAfter != 0 || len(got.Connections) != 0 {
			t.Fatal("one chat consumed another's cursor")
		}
	}
	got, err := f.store.ReadPositions(a, Processed)
	if err != nil || got.InboxAfter != 0 {
		t.Fatal("notification acknowledged processing")
	}
	if err = f.store.WritePositions(a, Processed, p); err != nil {
		t.Fatal(err)
	}
	if err = f.store.WritePositions(a, Processed, Positions{InboxAfter: 9, Connections: map[string]ConnectionPosition{ConnectionKey(c2.CallID, c2.ConnectionID): c2}}); err != nil {
		t.Fatal(err)
	}
	got, err = f.store.ReadPositions(a, Processed)
	if err != nil || len(got.Connections) != 2 {
		t.Fatal("rejoined connection replaced a different connection's cursor")
	}
	wantError(t, f.store.WritePositions(a, Processed, Positions{InboxAfter: 7}), ErrRegression)
	c2.After = 29
	wantError(t, f.store.WritePositions(a, Processed, Positions{InboxAfter: 9, Connections: map[string]ConnectionPosition{ConnectionKey(c2.CallID, c2.ConnectionID): c2}}), ErrRegression)
	if err = f.store.ForgetConnection(a, Processed, c1.CallID, c1.ConnectionID); err != nil {
		t.Fatal(err)
	}
	got, err = f.store.ReadPositions(a, Processed)
	if err != nil || len(got.Connections) != 1 {
		t.Fatal("explicit forget removed wrong connection")
	}
	if _, ok := got.Connections[ConnectionKey(c2.CallID, c2.ConnectionID)]; !ok {
		t.Fatal("new connection disappeared")
	}
}

func TestConcurrentAttachCapAndComponentLocks(t *testing.T) {
	f := setup(t, 2)
	// Separate Store objects exercise the file lock, not a Go mutex in one Store.
	other, err := Open(f.cfg)
	if err != nil {
		t.Fatal(err)
	}
	const count = 16
	handles := make(chan Handle, count)
	failures := make(chan error, count)
	var wg sync.WaitGroup
	for i := 0; i < count; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			s := f.store
			if i%2 == 0 {
				s = other
			}
			h, err := s.Attach("same-chat")
			if err != nil {
				failures <- err
			} else {
				handles <- h
			}
		}(i)
	}
	wg.Wait()
	close(handles)
	close(failures)
	for err := range failures {
		t.Fatal(err)
	}
	orders := map[uint64]bool{}
	for h := range handles {
		if h.Generation != 1 || orders[h.Attachment] {
			t.Fatal("duplicate attachment sequence or accidental replacement")
		}
		orders[h.Attachment] = true
	}
	if len(orders) != count {
		t.Fatal("missing registrations")
	}
	a := attach(t, f.store, "same-chat")
	attach(t, other, "second-chat")
	_, err = f.store.Attach("third-chat")
	wantError(t, err, ErrLimit)
	if err = f.store.Retire(a); err != nil {
		t.Fatal(err)
	}
	attach(t, f.store, "third-chat")
	_, err = f.store.Attach("same-chat")
	wantError(t, err, ErrLimit)
}

func TestRevocationGuardsEveryOperationWithoutDeletingHistory(t *testing.T) {
	f := setup(t, 8)
	identity := []byte("PRIVATE-CREDENTIAL-CANARY")
	legacy := []byte("{\"inboxAfter\":42,\"calls\":{}}\n")
	if err := os.WriteFile(filepath.Join(f.cfg.Directory, "identity.json"), identity, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.cfg.Directory, "processed-cursors.json"), legacy, 0600); err != nil {
		t.Fatal(err)
	}
	h := attach(t, f.store, "chat")
	if err := f.store.WritePositions(h, Processed, Positions{InboxAfter: 2}); err != nil {
		t.Fatal(err)
	}
	l, err := f.store.AcquireLease(h, 0)
	if err != nil {
		t.Fatal(err)
	}
	f.deny.Store(true)
	wantError(t, f.store.Check(h), revoked)
	wantError(t, f.store.CheckDelivery(h), revoked)
	_, err = f.store.Attach("another")
	wantError(t, err, revoked)
	_, err = f.store.Replace(h)
	wantError(t, err, revoked)
	wantError(t, f.store.Retire(h), revoked)
	wantError(t, f.store.MarkUnknown(h), revoked)
	wantError(t, f.store.WritePositions(h, Processed, Positions{InboxAfter: 3}), revoked)
	_, err = f.store.ReadPositions(h, Processed)
	wantError(t, err, revoked)
	_, err = f.store.AcquireComponent(h, "wait")
	wantError(t, err, revoked)
	wantError(t, f.store.CheckLease(h, l.Generation), revoked)
	_, err = f.store.RenewLease(h, l.Generation, HostPrompt)
	wantError(t, err, revoked)
	_, err = f.store.Takeover(h, l.Generation, 0)
	wantError(t, err, revoked)
	regs, err := f.store.List()
	if err != nil || len(regs) != 1 {
		t.Fatalf("owner could not inspect preserved history: %v", err)
	}
	for name, want := range map[string][]byte{"identity.json": identity, "processed-cursors.json": legacy} {
		got, err := os.ReadFile(filepath.Join(f.cfg.Directory, name))
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatal("legacy identity/cursors changed")
		}
	}
	// A different manifest generation cannot inherit the old session's positions.
	f.cfg.Binding.Generation = 2
	binding := f.cfg.Binding
	f.cfg.Authorize = func(b Binding) error {
		if b != binding {
			return revoked
		}
		return nil
	}
	newStore, err := Open(f.cfg)
	if err != nil {
		t.Fatal(err)
	}
	newHandle := attach(t, newStore, "chat")
	p, err := newStore.ReadPositions(newHandle, Processed)
	if err != nil || p.InboxAfter != 0 {
		t.Fatal("cross-assignment cursor leakage")
	}
}

func TestExplicitLeaseTakeoverAndExpiry(t *testing.T) {
	f := setup(t, 8)
	a := attach(t, f.store, "a")
	b := attach(t, f.store, "b")
	l, err := f.store.AcquireLease(a, 0)
	if err != nil {
		t.Fatal(err)
	}
	f.clock.add(365 * 24 * time.Hour)
	_, err = f.store.AcquireLease(b, 0)
	wantError(t, err, ErrInUse)
	if err = f.store.MarkUnknown(a); err != nil {
		t.Fatal(err)
	}
	wantError(t, f.store.CheckDelivery(a), ErrUnavailable)
	_, err = f.store.AcquireLease(b, 0)
	wantError(t, err, ErrInUse)
	newLease, err := f.store.Takeover(b, l.Generation, 10*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	wantError(t, f.store.CheckLease(a, l.Generation), ErrConflict)
	_, err = f.store.Takeover(a, l.Generation, 0)
	wantError(t, err, ErrConflict)
	f.clock.add(9 * time.Minute)
	_, err = f.store.RenewLease(b, newLease.Generation, Evidence("waiter-poll"))
	wantError(t, err, ErrInvalid)
	renewed, err := f.store.RenewLease(b, newLease.Generation, HostPrompt)
	if err != nil {
		t.Fatal(err)
	}
	if !renewed.ExpiresAt.After(*newLease.ExpiresAt) {
		t.Fatal("host-attributed renewal did not extend term")
	}
	f.clock.add(10 * time.Minute)
	wantError(t, f.store.CheckLease(b, newLease.Generation), ErrExpired)
	_, err = f.store.RenewLease(b, newLease.Generation, HostPrompt)
	wantError(t, err, ErrExpired)
	last, err := f.store.AcquireLease(a, 0)
	if err != nil {
		t.Fatal(err)
	}
	if last.Generation <= newLease.Generation {
		t.Fatal("expired holder was not fenced")
	}
	// Rebinding the same host session invalidates its old lease token too.
	fresh, err := f.store.Replace(a)
	if err != nil {
		t.Fatal(err)
	}
	wantError(t, f.store.CheckLease(a, last.Generation), ErrStale)
	rebound, err := f.store.AcquireLease(fresh, 0)
	if err != nil || rebound.Generation != last.Generation || rebound.Registration != fresh.Generation {
		t.Fatal("replacement did not preserve the same session's lease")
	}
}

func TestInterruptedFirstPublicationAndPrivateTempsDoNotBlockOtherChats(t *testing.T) {
	for _, stage := range []string{"directory", "incarnation", "temporary-write"} {
		t.Run(stage, func(t *testing.T) {
			f := setup(t, 8)
			attach(t, f.store, "a")
			dir := f.store.sessionDir("interrupted")
			if err := os.MkdirAll(dir, 0700); err != nil {
				t.Fatal(err)
			}
			if stage == "incarnation" {
				if err := os.MkdirAll(f.store.incarnation("interrupted", 1), 0700); err != nil {
					t.Fatal(err)
				}
			}
			if stage == "temporary-write" {
				if err := os.WriteFile(filepath.Join(dir, ".session-write-before-rename"), []byte("{partial"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			// The orphan has never issued a handle and does not consume capacity.
			attach(t, f.store, "unrelated")
			h := attach(t, f.store, "interrupted")
			if h.Generation != 1 {
				t.Fatal("first publication was not recovered")
			}
			if err := f.store.Check(h); err != nil {
				t.Fatal(err)
			}
		})
	}
	f := setup(t, 8)
	a := attach(t, f.store, "a")
	if _, err := f.store.AcquireLease(a, 0); err != nil {
		t.Fatal(err)
	}
	tmp := filepath.Join(f.store.base(), ".session-write-lease-interrupted")
	if err := os.WriteFile(tmp, []byte("{partial"), 0600); err != nil {
		t.Fatal(err)
	}
	attach(t, f.store, "b")
	if regs, err := f.store.List(); err != nil || len(regs) != 2 {
		t.Fatalf("temporary file blocked list: %v", err)
	}
	if _, err := os.Stat(tmp); err != nil {
		t.Fatal("listing deleted a private crash artifact")
	}
}

func TestMissingPublishedRecordIsNotMistakenForFirstPrepare(t *testing.T) {
	f := setup(t, 8)
	a := attach(t, f.store, "a")
	if err := f.store.WritePositions(a, Processed, Positions{InboxAfter: 17}); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(f.store.sessionDir(a.SessionID), "registration.json")); err != nil {
		t.Fatal(err)
	}
	_, err := f.store.Attach(a.SessionID)
	wantError(t, err, ErrState)
	var p Positions
	if err = readJSON(filepath.Join(a.Directory, "processed.json"), &p); err != nil || p.InboxAfter != 17 {
		t.Fatal("issued history was reset")
	}
}

func TestReplacementRetainsLeaseAndRepairsInterruptedHandoff(t *testing.T) {
	f := setup(t, 8)
	a := attach(t, f.store, "a")
	b := attach(t, f.store, "b")
	l, err := f.store.AcquireLease(a, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	a2, err := f.store.Replace(a)
	if err != nil {
		t.Fatal(err)
	}
	if err = f.store.CheckLease(a2, l.Generation); err != nil {
		t.Fatalf("replacement lost its lease: %v", err)
	}
	_, err = f.store.AcquireLease(b, 0)
	wantError(t, err, ErrInUse)
	// Simulate interruption after committing a replacement record but before
	// updating its lease. A mismatch cannot grant ownership to another chat.
	err = f.store.locked(func() error {
		r, err := f.store.readRegistration(a2.SessionID)
		if err != nil {
			return err
		}
		if err = f.store.replaceState(&r); err != nil {
			return err
		}
		r.Attachment++
		return writeJSON(filepath.Join(f.store.sessionDir(r.SessionID), "registration.json"), r)
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.store.AcquireLease(b, 0)
	wantError(t, err, ErrInUse)
	a3 := attach(t, f.store, "a")
	if err = f.store.CheckLease(a3, l.Generation); err != nil {
		t.Fatalf("reattach did not repair lease: %v", err)
	}
	current, err := f.store.readLease()
	if err != nil || current.Term != l.Term || !current.ExpiresAt.Equal(*l.ExpiresAt) {
		t.Fatal("lease repair silently renewed or changed its term")
	}
	wantError(t, f.store.Check(a2), ErrStale)
}

func TestLeaseRaceHasOneWinnerAndRetirementReleasesIt(t *testing.T) {
	f := setup(t, 8)
	a := attach(t, f.store, "a")
	b := attach(t, f.store, "b")
	other, err := Open(f.cfg)
	if err != nil {
		t.Fatal(err)
	}
	type result struct {
		h   Handle
		l   Lease
		err error
	}
	results := make(chan result, 2)
	for i, h := range []Handle{a, b} {
		go func(i int, h Handle) {
			s := f.store
			if i == 1 {
				s = other
			}
			l, err := s.AcquireLease(h, 0)
			results <- result{h, l, err}
		}(i, h)
	}
	one, two := <-results, <-results
	if one.err != nil {
		one, two = two, one
	}
	if one.err != nil || !errors.Is(two.err, ErrInUse) {
		t.Fatalf("lease race: %v %v", one.err, two.err)
	}
	if err = f.store.Retire(one.h); err != nil {
		t.Fatal(err)
	}
	l, err := f.store.AcquireLease(two.h, 0)
	if err != nil || l.Generation <= one.l.Generation {
		t.Fatal("ended holder still blocked lease")
	}
}

func TestPrivateStateAndMalformedDataFailClosed(t *testing.T) {
	t.Run("list creates nothing", func(t *testing.T) {
		f := setup(t, 8)
		regs, err := f.store.List()
		if err != nil || len(regs) != 0 {
			t.Fatalf("empty listing: %v", err)
		}
		if _, err := os.Lstat(filepath.Join(f.cfg.Directory, ".sessions.lock")); !os.IsNotExist(err) {
			t.Fatal("read-only list created manager state")
		}
	})
	t.Run("missing authorizer", func(t *testing.T) {
		f := setup(t, 8)
		f.cfg.Authorize = nil
		_, err := Open(f.cfg)
		wantError(t, err, ErrInvalid)
	})
	t.Run("directory permissions", func(t *testing.T) {
		f := setup(t, 8)
		if err := os.Chmod(f.cfg.Directory, 0755); err != nil {
			t.Fatal(err)
		}
		_, err := Open(f.cfg)
		wantError(t, err, ErrUnsafe)
	})
	t.Run("session symlink", func(t *testing.T) {
		f := setup(t, 8)
		if err := privateDir(f.store.base(), true); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(t.TempDir(), f.store.sessionDir("chat")); err != nil {
			t.Fatal(err)
		}
		_, err := f.store.Attach("chat")
		wantError(t, err, ErrUnsafe)
	})
	t.Run("registration mismatch", func(t *testing.T) {
		f := setup(t, 8)
		h := attach(t, f.store, "chat")
		r, err := f.store.readRegistration(h.SessionID)
		if err != nil {
			t.Fatal(err)
		}
		r.SessionID = "other"
		if err = writeJSON(filepath.Join(f.store.sessionDir(h.SessionID), "registration.json"), r); err != nil {
			t.Fatal(err)
		}
		_, err = f.store.Attach(h.SessionID)
		wantError(t, err, ErrState)
	})
	t.Run("malformed cursor", func(t *testing.T) {
		f := setup(t, 8)
		h := attach(t, f.store, "chat")
		p := filepath.Join(h.Directory, "processed.json")
		bad := []byte("{broken")
		if err := os.WriteFile(p, bad, 0600); err != nil {
			t.Fatal(err)
		}
		_, err := f.store.ReadPositions(h, Processed)
		wantError(t, err, ErrState)
		wantError(t, f.store.WritePositions(h, Processed, Positions{InboxAfter: 10}), ErrState)
		got, _ := os.ReadFile(p)
		if !reflect.DeepEqual(got, bad) {
			t.Fatal("corrupt cursor was silently reset")
		}
	})
	t.Run("permissions", func(t *testing.T) {
		f := setup(t, 8)
		h := attach(t, f.store, "chat")
		if err := f.store.WritePositions(h, Processed, Positions{InboxAfter: 1}); err != nil {
			t.Fatal(err)
		}
		err := filepath.WalkDir(f.store.cfg.Directory, func(path string, d os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			st, err := os.Lstat(path)
			if err != nil {
				return err
			}
			if st.Mode().Perm()&0077 != 0 {
				t.Errorf("non-private permissions: %s", path)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	})
}
