package calls

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"sync"
	"testing"
	"time"

	"github.com/alpenlogic/number-five/internal/protocol"
)

// Concurrency probes for invitations, admission, leases and reads: every
// race settles on one outcome, bounds hold under contention, and no slot or
// pending reservation outlives its call.

// checkAccounting compares the switch-wide slot and pending indexes with
// the calls themselves, and reports every bound or membership rule broken.
// It runs with no operation in flight.
func checkAccounting(t *testing.T, s *Store) {
	t.Helper()
	s.mu.Lock()
	calls := []*call{}
	for _, c := range s.calls {
		calls = append(calls, c)
	}
	s.mu.Unlock()
	active := map[string]int{}
	pending := map[string]map[*call]int{}
	for _, c := range calls {
		c.mu.Lock()
		if c.released {
			c.mu.Unlock()
			continue
		}
		if len(c.members) > s.cfg.MaxParticipants {
			t.Errorf("call %s has %d members, above %d", c.status.CallID, len(c.members), s.cfg.MaxParticipants)
		}
		for vn := range c.members {
			active[vn]++
		}
		add := func(vn string) {
			if pending[vn] == nil {
				pending[vn] = map[*call]int{}
			}
			pending[vn][c]++
		}
		if !c.established && !c.status.Ended {
			add(c.status.Callee)
		}
		per := map[string]int{}
		for _, inv := range c.invitations {
			if inv.state != invitationPending {
				continue
			}
			add(inv.invitee)
			if per[inv.invitee]++; per[inv.invitee] > 1 {
				t.Errorf("call %s has %d pending invitations for %s", c.status.CallID, per[inv.invitee], inv.invitee)
			}
			if c.members[inv.inviter] == nil {
				t.Errorf("call %s: invitation %s pending after its inviter %s left", c.status.CallID, inv.id, inv.inviter)
			}
			if c.members[inv.invitee] != nil {
				t.Errorf("call %s: invitation %s pending for connected %s", c.status.CallID, inv.id, inv.invitee)
			}
		}
		if n := c.pendingCount(); n > MaxPendingInvitationsPerCall {
			t.Errorf("call %s has %d pending invitations", c.status.CallID, n)
		}
		c.mu.Unlock()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if fmt.Sprint(s.active) != fmt.Sprint(active) {
		t.Errorf("slots %v; calls hold %v", s.active, active)
	}
	for vn, calls := range s.pending {
		if fmt.Sprint(calls) != fmt.Sprint(pending[vn]) {
			t.Errorf("%s pending index %v; calls hold %v", vn, calls, pending[vn])
		}
		if s.pendingTotal(vn) > MaxPendingInvitationsPerVN {
			t.Errorf("%s has %d pending invitations", vn, s.pendingTotal(vn))
		}
	}
	for vn := range pending {
		if s.pending[vn] == nil {
			t.Errorf("%s's pending invitations %v are not indexed", vn, pending[vn])
		}
	}
}

func TestConcurrentAnswersNeverExceedMaxParticipants(t *testing.T) {
	for round := range 30 {
		s, err := New(Config{Directory: t.TempDir(), MaxMessageBytes: 4096, MaxParticipants: 3})
		if err != nil {
			t.Fatal(err)
		}
		id := connectPair(t, s, "A", "B")
		invitees := []string{"C", "D", "E", "F"}
		for _, vn := range invitees {
			if _, err := invite(s, id, "A", vn, "inv-"+vn, ""); err != nil {
				t.Fatal(err)
			}
		}
		errs := make([]error, len(invitees))
		var wg sync.WaitGroup
		for i, vn := range invitees {
			wg.Add(1)
			go func() { defer wg.Done(); _, errs[i] = s.AnswerInvitation(id, vn, "inv-"+vn) }()
		}
		wg.Wait()
		joined := 0
		for i, err := range errs {
			switch {
			case err == nil:
				joined++
			case !errors.Is(err, ErrParticipantLimit):
				t.Fatalf("round %d: %s answers: %v", round, invitees[i], err)
			}
		}
		if joined != 1 {
			t.Fatalf("round %d: %d joined a call with room for one", round, joined)
		}
		// A refused answer leaves its invitation pending: the slot is
		// rechecked at the next answer, not lost.
		checkAccounting(t, s)
		s.mu.Lock()
		waiting := len(s.pending)
		s.mu.Unlock()
		if waiting != len(invitees)-1 {
			t.Fatalf("round %d: %d invitees still pending; want %d", round, waiting, len(invitees)-1)
		}
		s.Close()
	}
}

func TestConcurrentInvitesHoldBothPendingBounds(t *testing.T) {
	s := newStore(t, 0)
	// One call, more invitees than its pending bound.
	id := connectPair(t, s, "A", "B")
	var wg sync.WaitGroup
	var mu sync.Mutex
	won, refused := 0, 0
	for i := range 2 * MaxPendingInvitationsPerCall {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := invite(s, id, []string{"A", "B"}[i%2], fmt.Sprintf("v-%d", i), fmt.Sprintf("i-%d", i), "")
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				won++
			case errors.Is(err, ErrInvitationLimit):
				refused++
			default:
				t.Errorf("invite %d: %v", i, err)
			}
		}()
	}
	wg.Wait()
	if won != MaxPendingInvitationsPerCall {
		t.Fatalf("%d invitations pending on one call; bound %d", won, MaxPendingInvitationsPerCall)
	}
	// Many calls, one invitee past its own bound.
	ids := []string{}
	for i := range MaxPendingInvitationsPerVN + 4 {
		ids = append(ids, connectPair(t, s, fmt.Sprintf("p-%d", i), fmt.Sprintf("q-%d", i)))
	}
	won = 0
	for i, id := range ids {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := invite(s, id, fmt.Sprintf("p-%d", i), "X", "for-x", "")
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				won++
			case !errors.Is(err, ErrInviteeInvitationLimit):
				t.Errorf("invite X on %s: %v", id, err)
			}
		}()
	}
	wg.Wait()
	if won != MaxPendingInvitationsPerVN {
		t.Fatalf("X has %d pending invitations; bound %d", won, MaxPendingInvitationsPerVN)
	}
	checkAccounting(t, s)
}

func TestConcurrentRetriesOfOneInvitationCommitOnce(t *testing.T) {
	s := newStore(t, 0)
	id := connectPair(t, s, "A", "B")
	var wg sync.WaitGroup
	errs := make([]error, 16)
	for i := range errs {
		wg.Add(1)
		go func() { defer wg.Done(); _, errs[i] = invite(s, id, "A", "C", "inv-c", "retained") }()
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("retry %d: %v", i, err)
		}
	}
	invited := 0
	for _, e := range read(t, s, id, "A", 0).Events {
		if e.Type == "PARTICIPANT_INVITED" && e.InvitationID == "inv-c" {
			invited++
		}
	}
	if invited != 1 {
		t.Fatalf("%d PARTICIPANT_INVITED events for one invitation", invited)
	}
	checkAccounting(t, s)
}

func TestDeclineRacingAnswer(t *testing.T) {
	for round := range 50 {
		s := newStore(t, 0)
		id := connectPair(t, s, "A", "B")
		invite(s, id, "A", "C", "inv-c", "")
		var answerErr, declineErr error
		var wg sync.WaitGroup
		wg.Add(2)
		go func() { defer wg.Done(); _, answerErr = s.AnswerInvitation(id, "C", "inv-c") }()
		go func() { defer wg.Done(); _, declineErr = s.Decline(id, "C", "inv-c") }()
		wg.Wait()
		if (answerErr == nil) == (declineErr == nil) || !errors.Is(errors.Join(answerErr, declineErr), ErrInvitationClosed) {
			t.Fatalf("round %d: answer %v, decline %v; want exactly one to win", round, answerErr, declineErr)
		}
		outcomes := 0
		for _, e := range read(t, s, id, "A", 0).Events {
			if e.InvitationID == "inv-c" && (e.Type == "PARTICIPANT_JOINED" || e.Type == "INVITATION_DECLINED") {
				outcomes++
			}
		}
		if outcomes != 1 {
			t.Fatalf("round %d: %d recorded outcomes", round, outcomes)
		}
		checkAccounting(t, s)
	}
}

func TestAnInviterWhoseLeaseLapsesTakesItsInvitations(t *testing.T) {
	s, clock := leaseStore(t)
	id := connected(t, s)
	bridge(t, s, id, "A", "C", "inv-c", "")
	if _, err := invite(s, id, "B", "D", "inv-d", "retained"); err != nil {
		t.Fatal(err)
	}
	// A and C stay active; B goes quiet past its lease.
	clock.Advance(testLease / 2)
	s.Status(id, "A")
	s.Status(id, "C")
	clock.Advance(testLease / 2)
	s.sweep(clock.Now())
	if _, err := s.AnswerInvitation(id, "D", "inv-d"); !errors.Is(err, ErrInvitationClosed) {
		t.Fatalf("answering a lapsed inviter's invitation = %v", err)
	}
	var withdrawn []string
	for _, e := range read(t, s, id, "A", 0).Events {
		if e.Type == "INVITATION_WITHDRAWN" {
			withdrawn = append(withdrawn, e.InvitationID+" "+e.Reason)
		}
	}
	if fmt.Sprint(withdrawn) != "[inv-d inviter_left]" {
		t.Fatalf("withdrawals %v", withdrawn)
	}
	checkAccounting(t, s)
}

func TestARetainedJoinNeverSeesBelowItsInvitersRejoinFloor(t *testing.T) {
	s := newStore(t, 0)
	id := connectPair(t, s, "A", "B")
	say(s, id, "A", "pre", "before C")
	first := bridge(t, s, id, "A", "C", "c-1", "")
	if _, err := invite(s, id, "C", "D", "d-1", "retained"); err != nil {
		t.Fatal(err)
	}
	s.Leave(id, "C") // withdraws d-1
	if _, err := s.AnswerInvitation(id, "D", "d-1"); !errors.Is(err, ErrInvitationClosed) {
		t.Fatalf("stale answer = %v", err)
	}
	say(s, id, "A", "mid", "between C's connections")
	second := bridge(t, s, id, "A", "C", "c-2", "")
	if second.HistoryFloor <= first.HistoryFloor || second.ConnectionID == first.ConnectionID {
		t.Fatalf("C's second connection %+v after %+v", second, first)
	}
	d := bridge(t, s, id, "C", "D", "d-2", "retained")
	if d.HistoryFloor != second.HistoryFloor || d.InitialAfter != second.HistoryFloor {
		t.Fatalf("D joined at floor %d, initial %d; want C's floor %d", d.HistoryFloor, d.InitialAfter, second.HistoryFloor)
	}
	out := read(t, s, id, "D", 0)
	if out.HistoryFloor != second.HistoryFloor {
		t.Fatalf("D's clamped read reports floor %d", out.HistoryFloor)
	}
	for _, e := range out.Events {
		if e.Sequence <= second.HistoryFloor || e.Type == "MESSAGE" {
			t.Fatalf("D read %+v from before its grant", e)
		}
	}
	wantTranscript := ErrForbidden
	if !DevelopmentTracing {
		wantTranscript = ErrNotFound
	}
	if _, err := s.Transcript(id, "D"); !errors.Is(err, wantTranscript) {
		t.Fatalf("bridged transcript = %v", err)
	}
	checkAccounting(t, s)
}

// TestRandomMultipartyOperationsKeepAccounting drives every multiparty
// operation, and lease expiry, concurrently over shared VNs and calls, then
// checks bounds and indexes, and that nothing is held once the calls end.
func TestRandomMultipartyOperationsKeepAccounting(t *testing.T) {
	for seed := range uint64(8) {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			clock := &testClock{now: time.Date(2026, 10, 28, 5, 0, 0, 0, time.UTC)}
			s, err := New(Config{
				Directory: t.TempDir(), MaxMessageBytes: 4096, MaxParticipants: 4,
				ParticipantLease: testLease, now: clock.Now,
				ActiveCallLimit: func(context.Context, string) (int, error) { return 2, nil },
			})
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			vns := []string{"P0", "P1", "P2", "P3", "P4", "P5", "P6", "P7"}
			ids := []string{
				connectPair(t, s, "P0", "P1"),
				connectPair(t, s, "P2", "P3"),
				connectPair(t, s, "P4", "P5"),
			}
			var connections sync.Map // call+VN -> latest connection ID
			expected := []error{ErrForbidden, ErrNotFound, ErrConflict, ErrBusy, ErrCallLimit,
				ErrNotEstablished, ErrAlreadyParticipant, ErrPendingInvitation, ErrInvitationLimit,
				ErrInviteeInvitationLimit, ErrParticipantLimit, ErrInvitationClosed, ErrNotBridger, ErrInvalidInvitee}
			var wg sync.WaitGroup
			for w, vn := range vns {
				wg.Add(1)
				go func() {
					defer wg.Done()
					r := rand.New(rand.NewPCG(seed, uint64(w)))
					for op := range 150 {
						id := ids[r.IntN(len(ids))]
						other := vns[r.IntN(len(vns))]
						invitation := fmt.Sprintf("i-%s-%d", other, r.IntN(3))
						var err error
						switch r.IntN(8) {
						case 0, 1:
							_, err = invite(s, id, vn, other, invitation, []string{"none", "retained"}[r.IntN(2)])
						case 2, 3:
							var st protocol.Status
							if st, err = s.AnswerInvitation(id, vn, fmt.Sprintf("i-%s-%d", vn, r.IntN(3))); err == nil {
								connections.Store(id+vn, st.ConnectionID)
							}
						case 4:
							_, err = s.Decline(id, vn, fmt.Sprintf("i-%s-%d", vn, r.IntN(3)))
						case 5:
							_, err = s.Withdraw(id, vn, invitation)
						case 6:
							if c, ok := connections.Load(id + other); ok {
								_, err = s.Disconnect(id, vn, c.(string))
							}
						case 7:
							if r.IntN(4) == 0 {
								_, err = s.Leave(id, vn)
							} else {
								_, err = s.Events(context.Background(), id, vn, 0, 0)
							}
						}
						if err != nil && !errors.Is(errors.Join(expected...), err) {
							t.Errorf("%s op %d: unexpected %v", vn, op, err)
							return
						}
					}
				}()
			}
			// Leases lapse while the operations run.
			wg.Add(1)
			go func() {
				defer wg.Done()
				for range 20 {
					clock.Advance(testLease / 8)
					s.sweep(clock.Now())
					time.Sleep(time.Millisecond)
				}
			}()
			wg.Wait()
			checkAccounting(t, s)
			for _, id := range ids {
				for _, vn := range vns {
					s.Leave(id, vn)
				}
			}
			s.mu.Lock()
			defer s.mu.Unlock()
			if len(s.active) != 0 || len(s.pending) != 0 {
				t.Fatalf("after every call ended: slots %v, pending %v", s.active, s.pending)
			}
		})
	}
}
