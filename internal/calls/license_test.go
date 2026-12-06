package calls

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/alpenlogic/number-five/internal/protocol"
)

func licensedStore(t *testing.T, expires time.Duration) (*Store, *testClock) {
	t.Helper()
	clock := &testClock{now: time.Date(2026, 10, 29, 1, 0, 0, 0, time.UTC)}
	s, err := New(Config{Directory: t.TempDir(), MaxMessageBytes: 4096, LicenseExpiresAt: clock.Now().Add(expires), now: clock.Now})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s, clock
}

func licenseNotices(t *testing.T, s *Store, id, vn string) []*protocol.LicenseNotice {
	t.Helper()
	var out []*protocol.LicenseNotice
	for _, e := range notices(t, s, id, vn) {
		if e.License == nil || e.Maintenance != nil || e.SourceVN != "" {
			t.Fatalf("license notice %+v", e)
		}
		out = append(out, e.License)
	}
	return out
}

func TestAnUnlicensedStoreNeverWarnsOrExpires(t *testing.T) {
	s, err := New(Config{Directory: t.TempDir(), MaxMessageBytes: 4096})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	id := connectPair(t, s, "A", "B")
	s.RemindLicense()
	if s.CurrentLicense() != nil || len(notices(t, s, id, "A")) != 0 {
		t.Fatal("an unlicensed store warned")
	}
}

func TestLicenseWarningsStartFifteenDaysBeforeExpiryAndAreBounded(t *testing.T) {
	s, clock := licensedStore(t, 15*24*time.Hour+time.Minute)
	id := connectPair(t, s, "A", "B")
	s.RemindLicense()
	if s.CurrentLicense() != nil || len(notices(t, s, id, "A")) != 0 {
		t.Fatal("warned before the window")
	}
	// Exactly 15 × 24 hours before expiry the warning applies.
	clock.Advance(time.Minute)
	s.RemindLicense()
	s.RemindLicense() // repeated checks do not repeat it
	got := licenseNotices(t, s, id, "A")
	if len(got) != 1 || got[0].Expired || got[0].ExpiresInMs != (15*24*time.Hour).Milliseconds() || !strings.Contains(got[0].Message, "less than 15 days") {
		t.Fatalf("first warning %+v", got)
	}
	if strings.Contains(got[0].Message, "restart") {
		t.Fatalf("a license warning claims a restart: %q", got[0].Message)
	}
	// A warning refuses nothing.
	if _, err := s.Create("C", protocol.Dial{DestinationVN: "D"}); err != nil {
		t.Fatalf("dial inside the warning window: %v", err)
	}
	// One reminder a day, then one at expiry, however often it is checked.
	for range 15 * 24 {
		clock.Advance(time.Hour)
		s.RemindLicense()
	}
	got = licenseNotices(t, s, id, "B")
	if len(got) != 16 || !got[15].Expired || got[14].Expired || !strings.Contains(got[14].Message, "less than 1 day") {
		t.Fatalf("%d warnings, last %+v", len(got), got[len(got)-1])
	}
	cur := s.CurrentLicense()
	if cur == nil || !cur.Expired || cur.ExpiresInMs != 0 || cur.ServerTime != clock.Now() {
		t.Fatalf("current %+v", cur)
	}
}

func TestStartingInsideTheWindowWarnsAtOnceAndLateJoinersSeeStatus(t *testing.T) {
	s, _ := licensedStore(t, 3*24*time.Hour)
	if cur := s.CurrentLicense(); cur == nil || cur.Expired || !strings.Contains(cur.Message, "less than 3 days") {
		t.Fatalf("current %+v", cur)
	}
	s.RemindLicense()
	// A call made after the reminder gets no event, but the status has it.
	id := connectPair(t, s, "A", "B")
	s.RemindLicense()
	if len(notices(t, s, id, "A")) != 0 {
		t.Fatal("the same warning was delivered again")
	}
	if s.CurrentLicense() == nil {
		t.Fatal("no current warning for a late joiner")
	}
}

func TestExpiryRefusesNewCallsAndLeavesExistingCallsAlone(t *testing.T) {
	s, clock := licensedStore(t, time.Hour)
	id := connectPair(t, s, "A", "B")
	s.RemindLicense()
	clock.Advance(time.Hour - time.Millisecond)
	// Rings across expiry, well within its ring deadline.
	ringing, err := s.Create("C", protocol.Dial{DestinationVN: "D"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Create("E", protocol.Dial{DestinationVN: "F"}); err != nil {
		t.Fatalf("dial a millisecond before expiry: %v", err)
	}
	clock.Advance(time.Millisecond)
	if _, err := s.Create("G", protocol.Dial{DestinationVN: "H"}); !errors.Is(err, ErrLicenseExpired) {
		t.Fatalf("dial at expiry: %v", err)
	}
	s.RemindLicense()
	if got := licenseNotices(t, s, id, "A"); len(got) != 2 || !got[1].Expired {
		t.Fatalf("notices %+v", got)
	}
	// The existing calls go on: answering, messages and bridging as before.
	if _, err := s.Answer(ringing.CallID, "D"); err != nil {
		t.Fatalf("answering an existing call: %v", err)
	}
	if _, err := say(s, id, "A", "m1", "still talking"); err != nil {
		t.Fatal(err)
	}
	bridge(t, s, id, "A", "I", "inv-1", "")
	if st, err := s.Status(id, "A"); err != nil || st.Ended || s.CurrentMaintenance() != nil {
		t.Fatalf("status %+v, %v", st, err)
	}
	// Expiry never drains or stops the switch.
	if s.CommitRestart() {
		t.Fatal("expiry committed a restart")
	}
}

func TestASwitchClockSetBackDoesNotReopenAdmission(t *testing.T) {
	s, clock := licensedStore(t, time.Hour)
	clock.Advance(time.Hour)
	if _, err := s.Create("A", protocol.Dial{DestinationVN: "B"}); !errors.Is(err, ErrLicenseExpired) {
		t.Fatal(err)
	}
	clock.Advance(-2 * time.Hour)
	if _, err := s.Create("A", protocol.Dial{DestinationVN: "B"}); !errors.Is(err, ErrLicenseExpired) {
		t.Fatalf("dial after the clock went back: %v", err)
	}
	if cur := s.CurrentLicense(); cur == nil || !cur.Expired {
		t.Fatalf("current %+v", cur)
	}
}
