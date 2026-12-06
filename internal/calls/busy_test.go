package calls

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/alpenlogic/number-five/internal/protocol"
)

// limitStore gives each VN the limit in limits, ErrNotFound for others (so
// they get the default of one), and ErrUnavailable when down is set.
func limitStore(t *testing.T, limits map[string]int, down *bool) *Store {
	t.Helper()
	s, err := New(Config{Directory: t.TempDir(), MaxMessageBytes: 4096, ActiveCallLimit: func(_ context.Context, vn string) (int, error) {
		if down != nil && *down {
			return 0, ErrUnavailable
		}
		if n, ok := limits[vn]; ok {
			return n, nil
		}
		return 0, ErrNotFound
	}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func TestCalleeOnACallIsBusy(t *testing.T) {
	s := limitStore(t, nil, nil)
	ab := connectPair(t, s, "A", "B")
	if _, err := s.Create("C", protocol.Dial{DestinationVN: "B"}); !errors.Is(err, ErrBusy) {
		t.Fatalf("dialing B while it is on a call = %v; want busy", err)
	}
	if inv, _ := s.Invitations(context.Background(), "B", 0); len(inv) != 0 {
		t.Fatal("a busy dial created an invitation")
	}
	if _, err := s.Create("A", protocol.Dial{DestinationVN: "D"}); !errors.Is(err, ErrCallLimit) {
		t.Fatalf("A dialing while on a call = %v; want call_limit_reached", err)
	}
	// Hanging up frees both slots, like a phone line.
	if _, err := s.Leave(ab, "A"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Create("C", protocol.Dial{DestinationVN: "B"}); err != nil {
		t.Fatalf("dialing B after its call ended = %v", err)
	}
}

func TestRingingCallsDoNotUseTheCalleesSlotUntilAnswered(t *testing.T) {
	s := limitStore(t, nil, nil)
	x, err := s.Create("X", protocol.Dial{DestinationVN: "A"})
	if err != nil {
		t.Fatal(err)
	}
	y, err := s.Create("Y", protocol.Dial{DestinationVN: "A"})
	if err != nil {
		t.Fatalf("a second call ringing A = %v; ringing does not use A's slot", err)
	}
	if _, err := s.Answer(x.CallID, "A"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Answer(y.CallID, "A"); !errors.Is(err, ErrCallLimit) {
		t.Fatalf("answering a second call at the limit = %v; want call_limit_reached", err)
	}
}

func TestConcurrentAnswersNeverExceedTheLimit(t *testing.T) {
	for _, limit := range []int{1, 2} {
		s := limitStore(t, map[string]int{"A": limit}, nil)
		var ids []string
		for _, caller := range []string{"P", "Q", "R", "S", "T"} {
			st, err := s.Create(caller, protocol.Dial{DestinationVN: "A"})
			if err != nil {
				t.Fatal(err)
			}
			ids = append(ids, st.CallID)
		}
		var wg sync.WaitGroup
		var mu sync.Mutex
		answered := 0
		for _, id := range ids {
			wg.Go(func() {
				if _, err := s.Answer(id, "A"); err == nil {
					mu.Lock()
					answered++
					mu.Unlock()
				} else if !errors.Is(err, ErrCallLimit) {
					t.Error(err)
				}
			})
		}
		wg.Wait()
		s.mu.Lock()
		active := s.active["A"]
		s.mu.Unlock()
		if answered != limit || active != limit {
			t.Fatalf("limit %d: %d answered, %d slots in use", limit, answered, active)
		}
	}
}

func TestSlotsAreFreedByEveryKindOfDeparture(t *testing.T) {
	s, clock := leaseStore(t)
	s.cfg.ActiveCallLimit = func(context.Context, string) (int, error) { return 1, nil }
	id := connected(t, s)
	clock.Advance(testLease)
	s.sweep(clock.Now()) // lease expiry ends the call
	if _, err := s.Create("A", protocol.Dial{DestinationVN: "B"}); err != nil {
		t.Fatalf("redial after a lease-expiry end = %v; the slots must be free", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.active["A"] != 1 || s.active["B"] != 0 {
		t.Fatalf("slots %v after the old call %s ended and a new one rang", s.active, id)
	}
}

func TestAnUnavailableRegistryIsNotBusy(t *testing.T) {
	down := true
	s := limitStore(t, nil, &down)
	if _, err := s.Create("A", protocol.Dial{DestinationVN: "B"}); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("dial with the registry down = %v; want unavailable, never busy", err)
	}
	s.mu.Lock()
	n := len(s.active)
	s.mu.Unlock()
	if n != 0 {
		t.Fatal("a refused dial reserved a slot")
	}
}

// TestAFailedCallGivesBackItsSlots: when a call's journal fails, the call is
// unusable and cannot record departures, so its participants' slots must be
// freed at once rather than held forever.
func TestAFailedCallGivesBackItsSlots(t *testing.T) {
	s := limitStore(t, nil, nil)
	id := connectPair(t, s, "A", "B")
	c := callOf(s, id)
	c.journal.close() // the next append fails
	if _, err := s.Speak(id, "A", protocol.Message{Message: "x", MessageID: "m"}); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("send on a failed journal = %v", err)
	}
	if _, err := s.Leave(id, "A"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("leave on a failed call = %v; it cannot record the departure", err)
	}
	s.mu.Lock()
	slots := len(s.active)
	s.mu.Unlock()
	if slots != 0 {
		t.Fatalf("a failed call still holds %d slots", slots)
	}
	if _, err := s.Create("A", protocol.Dial{DestinationVN: "C"}); err != nil {
		t.Fatalf("dial after the failed call = %v; A's slot must be free", err)
	}
	st, err := s.Status(id, "A")
	if err != nil || st.LastSequence != c.status.LastSequence {
		t.Fatalf("status of the failed call = %+v %v", st, err)
	}
}
