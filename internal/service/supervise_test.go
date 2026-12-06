package service

import (
	"errors"
	"os"
	"syscall"
	"testing"
	"time"

	"github.com/alpenlogic/number-five/internal/calls"
	"github.com/alpenlogic/number-five/internal/protocol"
)

func newStore(t *testing.T) *calls.Store {
	t.Helper()
	s, err := calls.New(calls.Config{Directory: t.TempDir(), MaxMessageBytes: 4096})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

// stopsWithin waits for the supervisor to stop and returns whether it
// stopped for an announced restart.
func stopsWithin(t *testing.T, done <-chan bool, d time.Duration) bool {
	t.Helper()
	select {
	case restart := <-done:
		return restart
	case <-time.After(d):
		t.Fatal("the supervisor did not stop")
	}
	return false
}

func quiet(string, ...any) {}

func TestAnAnnouncedRestartEndsCallsAtItsTime(t *testing.T) {
	s := newStore(t)
	if _, err := s.Create("A", protocol.Dial{DestinationVN: "B"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Announce(1500*time.Millisecond, 0, ""); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if !stopsWithin(t, Supervise(s, nil, 0, quiet), 5*time.Second) {
		t.Fatal("an announced restart did not report a restart")
	}
	if s.ActiveCalls() != 0 || time.Since(start) < 1500*time.Millisecond {
		t.Fatalf("%d calls left after %v", s.ActiveCalls(), time.Since(start))
	}
	if _, err := s.CancelMaintenance(); !errors.Is(err, calls.ErrShutdownCommitted) {
		t.Fatalf("a committed restart was cancelled: %v", err)
	}
}

// From Codex's review of #59: a signal's drain must not reopen admission
// when the warning is cancelled.
func TestASignalDrainCannotBeCancelledAndStopsWhenCallsEnd(t *testing.T) {
	s := newStore(t)
	st, err := s.Create("A", protocol.Dial{DestinationVN: "B"})
	if err != nil {
		t.Fatal(err)
	}
	signals := make(chan os.Signal, 2)
	done := Supervise(s, signals, time.Hour, quiet)
	signals <- syscall.SIGTERM
	until := time.Now().Add(3 * time.Second)
	for s.CurrentMaintenance() == nil && time.Now().Before(until) {
		time.Sleep(time.Millisecond)
	}
	if s.CurrentMaintenance() == nil {
		t.Fatal("the signal began no drain")
	}
	if _, err := s.CancelMaintenance(); !errors.Is(err, calls.ErrShutdownCommitted) {
		t.Fatalf("cancelling the drain's warning: %v", err)
	}
	if _, err := s.Announce(2*time.Hour, 0, ""); !errors.Is(err, calls.ErrShutdownCommitted) {
		t.Fatalf("postponing the drain: %v", err)
	}
	if _, err := s.Create("C", protocol.Dial{DestinationVN: "D"}); !errors.Is(err, calls.ErrMaintenance) {
		t.Fatalf("a dial during the drain: %v", err)
	}
	select {
	case <-done:
		t.Fatal("stopped while a call was still in progress")
	case <-time.After(1200 * time.Millisecond):
	}
	s.Leave(st.CallID, "A")
	if stopsWithin(t, done, 3*time.Second) {
		t.Fatal("a signal's drain reported a restart: an operator's stop must stay stopped")
	}
}

func TestASecondSignalOrNoDrainStopsAtOnce(t *testing.T) {
	s := newStore(t)
	signals := make(chan os.Signal, 2)
	done := Supervise(s, signals, time.Hour, quiet)
	signals <- syscall.SIGTERM
	signals <- syscall.SIGTERM
	stopsWithin(t, done, time.Second)
	signals = make(chan os.Signal, 1)
	done = Supervise(newStore(t), signals, 0, quiet)
	signals <- syscall.SIGTERM
	stopsWithin(t, done, time.Second)
}
