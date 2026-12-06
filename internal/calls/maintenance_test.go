package calls

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/alpenlogic/number-five/internal/cdr"
	"github.com/alpenlogic/number-five/internal/protocol"
)

func notices(t *testing.T, s *Store, id, vn string) []protocol.Event {
	t.Helper()
	evs, err := s.Events(context.Background(), id, vn, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	var out []protocol.Event
	for _, e := range evs.Events {
		if e.Type == "SWITCH_NOTICE" {
			out = append(out, e)
		}
	}
	return out
}

func TestARestartWarningReachesEveryCallAndStopsAdmission(t *testing.T) {
	sink := &capture{}
	s, clock := accountedStoreWithClock(t, sink)
	id := connectPair(t, s, "A", "B")
	ringing, err := s.Create("C", protocol.Dial{DestinationVN: "D"})
	if err != nil {
		t.Fatal(err)
	}
	m, err := s.Announce(3*time.Minute, 5*time.Minute, "")
	if err != nil {
		t.Fatal(err)
	}
	if m.Hash != NoticeHash(m) || m.RestartInMs != (3*time.Minute).Milliseconds() || !strings.Contains(m.Message, "in 3 minutes. Estimated downtime: 5 minutes.") {
		t.Fatalf("notice %+v", m)
	}
	for _, c := range []struct{ id, vn string }{{id, "A"}, {id, "B"}, {ringing.CallID, "C"}} {
		got := notices(t, s, c.id, c.vn)
		if len(got) != 1 || got[0].SourceVN != "" || got[0].Maintenance.NoticeID != m.NoticeID || got[0].Maintenance.Hash != m.Hash {
			t.Fatalf("%s on %s sees %+v", c.vn, c.id, got)
		}
	}
	// New calls and bridge invitations are refused; the existing calls go on.
	if _, err := s.Create("E", protocol.Dial{DestinationVN: "F"}); !errors.Is(err, ErrMaintenance) {
		t.Fatalf("dial during maintenance: %v", err)
	}
	if _, err := invite(s, id, "A", "G", "inv-1", ""); !errors.Is(err, ErrMaintenance) {
		t.Fatalf("invitation during maintenance: %v", err)
	}
	if _, err := s.Answer(ringing.CallID, "D"); err != nil {
		t.Fatalf("answering an existing call: %v", err)
	}
	if _, err := say(s, id, "A", "m1", "let's redial after the restart; I'll call you"); err != nil {
		t.Fatal(err)
	}
	clock.Advance(time.Minute)
	if cur := s.CurrentMaintenance(); cur == nil || cur.RestartInMs != (2*time.Minute).Milliseconds() || cur.ServerTime != clock.Now() || cur.Hash != m.Hash {
		t.Fatalf("current %+v", cur)
	}
	// Announcing again updates the same notice; cancelling withdraws it.
	updated, _ := s.Announce(10*time.Minute, 0, "Moved: restart in ten minutes.")
	if updated.NoticeID != m.NoticeID || updated.Hash == m.Hash || updated.Hash != NoticeHash(updated) {
		t.Fatalf("update %+v", updated)
	}
	cancelled, err := s.CancelMaintenance()
	if err != nil || !cancelled.Cancelled || cancelled.NoticeID != m.NoticeID || s.CurrentMaintenance() != nil {
		t.Fatalf("cancel %+v, %v", cancelled, err)
	}
	if got := notices(t, s, id, "B"); len(got) != 3 || !got[2].Maintenance.Cancelled {
		t.Fatalf("B's notices %+v", got)
	}
	if _, err := s.Create("E", protocol.Dial{DestinationVN: "F"}); err != nil {
		t.Fatalf("dial after cancel: %v", err)
	}
	if _, err := s.CancelMaintenance(); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cancel with nothing announced: %v", err)
	}
	// Notices are the switch's, not conversation: they are not accounted.
	s.Leave(id, "A")
	if end := sink.of(t, id)[cdr.Termination]; len(end) != 1 || end[0].Totals.Messages != 1 {
		t.Fatalf("termination %+v", end)
	}
}

func TestEndAllEndsEveryCallAtTheDeadline(t *testing.T) {
	s := accountedStore(t, &capture{})
	one := connectPair(t, s, "A", "B")
	two := connectPair(t, s, "C", "D")
	if _, err := s.Announce(0, 0, ""); err != nil {
		t.Fatal(err)
	}
	if err := s.EndAll("drain_deadline"); err != nil {
		t.Fatal(err)
	}
	if n := s.ActiveCalls(); n != 0 {
		t.Fatalf("%d calls remain", n)
	}
	for _, id := range []string{one, two} {
		if !endedFor(s, id, "A") {
			t.Fatalf("call %s not ended", id)
		}
	}
	if _, err := s.Create("E", protocol.Dial{DestinationVN: "F"}); !errors.Is(err, ErrMaintenance) {
		t.Fatalf("a dial after the deadline: %v", err)
	}
}

func TestAnAnnouncementIsBounded(t *testing.T) {
	s := accountedStore(t, &capture{})
	for _, c := range []struct {
		in, down time.Duration
		message  string
	}{
		{-time.Second, 0, ""}, {MaxRestartDelay + time.Second, 0, ""}, {time.Minute, -time.Second, ""},
		{time.Minute, MaxEstimatedDowntime + time.Second, ""}, {time.Minute, 0, strings.Repeat("x", MaxNoticeBytes+1)},
		{time.Minute, 0, "line\nbreak"},
	} {
		if _, err := s.Announce(c.in, c.down, c.message); !errors.Is(err, ErrInvalid) {
			t.Fatalf("Announce(%v, %v, %d bytes): %v", c.in, c.down, len(c.message), err)
		}
	}
	if s.CurrentMaintenance() != nil {
		t.Fatal("a refused announcement took effect")
	}
}

// A restart is committed atomically with changes to its warning: one
// cancelled or postponed in time is not acted on, and once committed it
// cannot be cancelled and admission never reopens.
func TestCommittingARestartIsAtomicWithItsWarning(t *testing.T) {
	s, clock := accountedStoreWithClock(t, &capture{})
	if _, err := s.Announce(time.Minute, 0, ""); err != nil {
		t.Fatal(err)
	}
	clock.Advance(59 * time.Second)
	if s.CommitRestart() {
		t.Fatal("committed before the restart time")
	}
	s.Announce(10*time.Minute, 0, "") // postponed in time
	clock.Advance(2 * time.Minute)
	if s.CommitRestart() {
		t.Fatal("acted on the postponed time")
	}
	s.CancelMaintenance()
	clock.Advance(time.Hour)
	if s.CommitRestart() {
		t.Fatal("acted on a cancelled warning")
	}
	if _, err := s.Create("A", protocol.Dial{DestinationVN: "B"}); err != nil {
		t.Fatalf("admission after cancel: %v", err)
	}
	s.Announce(0, 0, "")
	if !s.CommitRestart() {
		t.Fatal("a due restart was not committed")
	}
	if _, err := s.CancelMaintenance(); !errors.Is(err, ErrShutdownCommitted) {
		t.Fatalf("cancelled a committed restart: %v", err)
	}
	if _, err := s.Announce(time.Hour, 0, ""); !errors.Is(err, ErrShutdownCommitted) {
		t.Fatalf("postponed a committed restart: %v", err)
	}
	if _, err := s.Create("C", protocol.Dial{DestinationVN: "D"}); !errors.Is(err, ErrMaintenance) {
		t.Fatalf("a dial after the commit: %v", err)
	}
}

func TestADrainWarnsForItsEndUnlessARestartIsDueSooner(t *testing.T) {
	s, clock := accountedStoreWithClock(t, &capture{})
	id := connectPair(t, s, "A", "B")
	if err := s.Drain(10 * time.Minute); err != nil {
		t.Fatal(err)
	}
	m := s.CurrentMaintenance()
	if m == nil || m.RestartInMs != (10*time.Minute).Milliseconds() || !strings.Contains(m.Message, "in 10 minutes") || len(notices(t, s, id, "A")) != 1 {
		t.Fatalf("drain warning %+v", m)
	}
	clock.Advance(10 * time.Minute)
	if !s.CommitRestart() {
		t.Fatal("the drain did not end at its deadline")
	}
	sooner, clock2 := accountedStoreWithClock(t, &capture{})
	first, _ := sooner.Announce(time.Minute, 0, "")
	sooner.Drain(time.Hour)
	if cur := sooner.CurrentMaintenance(); cur.Hash != first.Hash {
		t.Fatalf("a sooner restart was replaced: %+v", cur)
	}
	clock2.Advance(time.Minute)
	if !sooner.CommitRestart() {
		t.Fatal("the sooner restart was not kept")
	}
}

func TestTheWarningNeverPromisesMoreTimeThanThereIs(t *testing.T) {
	for in, want := range map[time.Duration]string{
		5 * time.Second:                       "in 5 seconds.",
		59*time.Second + 900*time.Millisecond: "in 59 seconds.",
		3 * time.Minute:                       "in 3 minutes.",
		90 * time.Second:                      "in 1 minute 30 seconds.",
	} {
		s := accountedStore(t, &capture{})
		m, err := s.Announce(in, 5*time.Minute, "")
		if err != nil || !strings.Contains(m.Message, want) || !strings.Contains(m.Message, "Estimated downtime: 5 minutes.") {
			t.Fatalf("%v: %q, %v", in, m.Message, err)
		}
	}
}
