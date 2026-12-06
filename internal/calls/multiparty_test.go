package calls

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alpenlogic/number-five/internal/protocol"
)

// Announced multiparty calls: invitations, joins, history floors,
// withdrawals, disconnects and the end of a call with more than two parties.

func invite(s *Store, id, from, to, invitationID, history string) (protocol.Status, error) {
	return s.Invite(id, from, protocol.Invite{DestinationVN: to, InvitationID: invitationID, History: history}, "name-"+to)
}

// bridge has from invite to into the call and to answer, returning to's view.
func bridge(t *testing.T, s *Store, id, from, to, invitationID, history string) protocol.Status {
	t.Helper()
	if _, err := invite(s, id, from, to, invitationID, history); err != nil {
		t.Fatalf("%s invites %s: %v", from, to, err)
	}
	st, err := s.AnswerInvitation(id, to, invitationID)
	if err != nil {
		t.Fatalf("%s answers %s: %v", to, invitationID, err)
	}
	return st
}

func read(t *testing.T, s *Store, id, vn string, after uint64) protocol.Events {
	t.Helper()
	out, err := s.Events(context.Background(), id, vn, after, 0)
	if err != nil {
		t.Fatalf("%s reads after %d: %v", vn, after, err)
	}
	return out
}

func kinds(events []protocol.Event) []string {
	out := []string{}
	for _, e := range events {
		k := e.Type + " " + e.SourceVN
		if e.Reason != "" {
			k += " " + e.Reason
		}
		out = append(out, k)
	}
	return out
}

func TestBridgedParticipantJoinsAtItsConnectionByDefault(t *testing.T) {
	s := newStore(t, 0)
	id := connectPair(t, s, "A", "B")
	if _, err := say(s, id, "A", "m1", "before C"); err != nil {
		t.Fatal(err)
	}
	if _, err := invite(s, id, "A", "C", "inv-c", ""); err != nil {
		t.Fatal(err)
	}
	pending, err := s.Invitations(context.Background(), "C", 0)
	if err != nil || len(pending) != 1 || pending[0].InvitationID != "inv-c" || pending[0].Inviter != "A" || pending[0].CallID != id {
		t.Fatalf("C's invitations %+v %v", pending, err)
	}
	st, err := s.AnswerInvitation(id, "C", "inv-c")
	if err != nil {
		t.Fatal(err)
	}
	if st.ConnectionID == "" || st.HistoryFloor != st.LastSequence-1 || st.InitialAfter != st.HistoryFloor || st.InvitationID != "inv-c" {
		t.Fatalf("C's answer %+v; want its own connection, floor just before its join", st)
	}
	// Reading from 0 is clamped to the floor: C sees its own join, not before.
	out := read(t, s, id, "C", 0)
	if out.HistoryFloor != st.HistoryFloor || len(out.Events) != 1 || out.Events[0].Type != "PARTICIPANT_JOINED" || out.Events[0].By != "A" || out.Events[0].Name != "name-C" {
		t.Fatalf("C's first read %+v", out)
	}
	if _, err := say(s, id, "C", "m1", "hello all"); err != nil {
		t.Fatal(err)
	}
	// Everyone else saw the attempt and the join.
	got := kinds(read(t, s, id, "B", 0).Events)
	if !slices.Contains(got, "PARTICIPANT_INVITED A") || !slices.Contains(got, "PARTICIPANT_JOINED C") || got[len(got)-1] != "MESSAGE C" {
		t.Fatalf("B's view %v", got)
	}
	if inv, _ := s.Invitations(context.Background(), "C", 0); len(inv) != 0 {
		t.Fatalf("an answered invitation still listed: %+v", inv)
	}
}

func TestSharedHistoryNeverExceedsTheInvitersOwn(t *testing.T) {
	s := newStore(t, 0)
	id := connectPair(t, s, "A", "B")
	say(s, id, "A", "m1", "early")
	// A sees the whole call, so sharing gives C the whole call.
	if st := bridge(t, s, id, "A", "C", "inv-c", "retained"); st.HistoryFloor != 0 {
		t.Fatalf("C's floor %d; want A's, 0", st.HistoryFloor)
	}
	// D joins with a default floor; E, shared by D, inherits D's floor.
	d := bridge(t, s, id, "B", "D", "inv-d", "")
	say(s, id, "D", "m1", "from D")
	e := bridge(t, s, id, "D", "E", "inv-e", "retained")
	if e.HistoryFloor != d.HistoryFloor || e.HistoryFloor == 0 {
		t.Fatalf("E's floor %d; want D's %d", e.HistoryFloor, d.HistoryFloor)
	}
	for _, ev := range read(t, s, id, "E", 0).Events {
		if ev.Sequence <= d.HistoryFloor {
			t.Fatalf("E read event %d below D's floor %d", ev.Sequence, d.HistoryFloor)
		}
	}
}

func TestInvitationRefusals(t *testing.T) {
	s, err := New(Config{Directory: t.TempDir(), MaxMessageBytes: 4096, MaxParticipants: 3, ActiveCallLimit: func(_ context.Context, vn string) (int, error) { return 1, nil }})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ringing, _ := s.Create("A", protocol.Dial{DestinationVN: "B"})
	if _, err := invite(s, ringing.CallID, "A", "C", "early", ""); !errors.Is(err, ErrNotEstablished) {
		t.Fatalf("invite while ringing = %v", err)
	}
	s.Leave(ringing.CallID, "A")
	id := connectPair(t, s, "A", "B")
	other := connectPair(t, s, "X", "Y")
	for name, c := range map[string]struct {
		from, to, inv, history string
		want                   error
	}{
		"self":             {"A", "A", "i1", "", ErrInvalidInvitee},
		"participant":      {"A", "B", "i1", "", ErrAlreadyParticipant},
		"busy elsewhere":   {"A", "X", "i1", "", ErrBusy},
		"bad history":      {"A", "C", "i1", "everything", ErrInvalid},
		"missing id":       {"A", "C", "", "", ErrInvalid},
		"outsider invites": {"Z", "C", "i1", "", ErrForbidden},
	} {
		if _, err := invite(s, id, c.from, c.to, c.inv, c.history); !errors.Is(err, c.want) {
			t.Errorf("%s: %v; want %v", name, err, c.want)
		}
	}
	first, err := invite(s, id, "A", "C", "inv-c", "")
	if err != nil {
		t.Fatal(err)
	}
	// The same request again is the same invitation; anything else conflicts.
	if again, err := invite(s, id, "A", "C", "inv-c", ""); err != nil || again.InvitationID != first.InvitationID || again.LastSequence != first.LastSequence {
		t.Fatalf("identical retry %+v %v", again, err)
	}
	if _, err := invite(s, id, "A", "C", "inv-c", "retained"); !errors.Is(err, ErrConflict) {
		t.Fatalf("changed retry = %v", err)
	}
	if _, err := invite(s, id, "B", "C", "inv-c", ""); !errors.Is(err, ErrConflict) {
		t.Fatalf("another inviter reusing the ID = %v", err)
	}
	if _, err := invite(s, id, "B", "C", "inv-c2", ""); !errors.Is(err, ErrPendingInvitation) {
		t.Fatalf("second invitation to C = %v", err)
	}
	bridgeAnswer := func() error { _, err := s.AnswerInvitation(id, "C", "inv-c"); return err }
	if err := bridgeAnswer(); err != nil {
		t.Fatal(err)
	}
	// Three is this switch's maximum.
	if _, err := invite(s, id, "A", "D", "inv-d", ""); !errors.Is(err, ErrParticipantLimit) {
		t.Fatalf("invite into a full call = %v", err)
	}
	if _, err := s.Answer(id, "C"); err != nil {
		t.Fatalf("a member's bodyless answer retry = %v", err)
	}
	if _, err := s.AnswerInvitation(id, "D", "inv-c"); !errors.Is(err, ErrForbidden) {
		t.Fatalf("answering someone else's invitation = %v", err)
	}
	_ = other
}

func TestAnInvitationAdmitsAtAnswerTimeAndStaysPending(t *testing.T) {
	limits := map[string]int{"C": 1}
	var mu sync.Mutex
	s, err := New(Config{Directory: t.TempDir(), MaxMessageBytes: 4096, ActiveCallLimit: func(_ context.Context, vn string) (int, error) {
		mu.Lock()
		defer mu.Unlock()
		if n, ok := limits[vn]; ok {
			return n, nil
		}
		return 4, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	id := connectPair(t, s, "A", "B")
	if _, err := invite(s, id, "A", "C", "inv-c", ""); err != nil {
		t.Fatal(err)
	}
	// C takes another call before answering: the answer is refused, the
	// invitation remains, and C can answer once free.
	elsewhere := connectPair(t, s, "C", "D")
	if _, err := s.AnswerInvitation(id, "C", "inv-c"); !errors.Is(err, ErrCallLimit) {
		t.Fatalf("answer at C's limit = %v", err)
	}
	if inv, _ := s.Invitations(context.Background(), "C", 0); len(inv) != 1 {
		t.Fatalf("invitation gone after a refused answer: %+v", inv)
	}
	s.Leave(elsewhere, "C")
	if _, err := s.AnswerInvitation(id, "C", "inv-c"); err != nil {
		t.Fatalf("answer once free = %v", err)
	}
}

func TestAnswerRetryKeepsItsConnectionAndClosedInvitationsStayClosed(t *testing.T) {
	s := newStore(t, 0)
	id := connectPair(t, s, "A", "B")
	first := bridge(t, s, id, "A", "C", "inv-c", "")
	say(s, id, "C", "m1", "here")
	again, err := s.AnswerInvitation(id, "C", "inv-c")
	if err != nil || again.ConnectionID != first.ConnectionID || again.HistoryFloor != first.HistoryFloor || again.InitialAfter != first.InitialAfter {
		t.Fatalf("answer retry %+v %v; want the same connection %+v", again, err, first)
	}
	// Declined and withdrawn invitations are closed, and retries say so.
	invite(s, id, "A", "D", "inv-d", "")
	if _, err := s.Decline(id, "D", "inv-d"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Decline(id, "D", "inv-d"); err != nil {
		t.Fatalf("decline retry = %v", err)
	}
	if _, err := s.AnswerInvitation(id, "D", "inv-d"); !errors.Is(err, ErrInvitationClosed) {
		t.Fatalf("answer after decline = %v", err)
	}
	invite(s, id, "B", "E", "inv-e", "")
	if _, err := s.Withdraw(id, "A", "inv-e"); !errors.Is(err, ErrForbidden) {
		t.Fatalf("withdrawal by a non-inviter = %v", err)
	}
	if _, err := s.Withdraw(id, "B", "inv-e"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Withdraw(id, "B", "inv-e"); err != nil {
		t.Fatalf("withdraw retry = %v", err)
	}
	if _, err := s.AnswerInvitation(id, "E", "inv-e"); !errors.Is(err, ErrInvitationClosed) {
		t.Fatalf("answer after withdrawal = %v", err)
	}
	if _, err := s.Withdraw(id, "A", "inv-c"); !errors.Is(err, ErrInvitationClosed) {
		t.Fatalf("withdrawing an accepted invitation = %v", err)
	}
	if _, err := s.Decline(id, "C", "inv-c"); !errors.Is(err, ErrInvitationClosed) {
		t.Fatalf("declining an accepted invitation = %v", err)
	}
	got := kinds(read(t, s, id, "A", 0).Events)
	if !slices.Contains(got, "INVITATION_DECLINED D") || !slices.Contains(got, "INVITATION_WITHDRAWN B withdrawn") {
		t.Fatalf("A's view %v", got)
	}
}

func TestAnInviterLeavingWithdrawsItsInvitationsAndTheCallGoesOn(t *testing.T) {
	s := newStore(t, 0)
	id := connectPair(t, s, "A", "B")
	bridge(t, s, id, "A", "C", "inv-c", "")
	invite(s, id, "A", "D", "inv-d", "")
	if _, err := s.Leave(id, "A"); err != nil {
		t.Fatal(err)
	}
	if inv, _ := s.Invitations(context.Background(), "D", 0); len(inv) != 0 {
		t.Fatalf("D still invited after A left: %+v", inv)
	}
	got := kinds(read(t, s, id, "B", 0).Events)
	if want := []string{"PARTICIPANT_LEFT A", "INVITATION_WITHDRAWN A inviter_left"}; !slices.Equal(got[len(got)-2:], want) {
		t.Fatalf("B's last events %v; want %v", got, want)
	}
	if _, err := say(s, id, "C", "m1", "still here"); err != nil {
		t.Fatalf("B and C's call ended with A: %v", err)
	}
	// A departed: no new reads, and no rejoining on its own.
	if _, err := s.Events(context.Background(), id, "A", 0, 0); !errors.Is(err, ErrForbidden) {
		t.Fatalf("A's read after leaving = %v", err)
	}
	if _, err := s.Answer(id, "A"); err == nil {
		t.Fatal("A rejoined without an invitation")
	}
}

func TestOnlyTheBridgerDisconnectsAndOnlyThatConnection(t *testing.T) {
	s := newStore(t, 0)
	id := connectPair(t, s, "A", "B")
	c := bridge(t, s, id, "A", "C", "inv-c", "")
	b, _ := s.Status(id, "B")
	if _, err := s.Disconnect(id, "B", c.ConnectionID); !errors.Is(err, ErrNotBridger) {
		t.Fatalf("disconnect by a non-bridger = %v", err)
	}
	if _, err := s.Disconnect(id, "A", b.ConnectionID); !errors.Is(err, ErrNotBridger) {
		t.Fatalf("disconnecting an original party = %v", err)
	}
	if _, err := s.Disconnect(id, "A", c.ConnectionID); err != nil {
		t.Fatal(err)
	}
	got := read(t, s, id, "B", 0).Events
	last := got[len(got)-1]
	if last.Type != "PARTICIPANT_LEFT" || last.SourceVN != "C" || last.Reason != "disconnected" || last.By != "A" {
		t.Fatalf("disconnect event %+v", last)
	}
	// C is bridged back on a new connection; a delayed disconnect of the old
	// connection, or an answer of the old invitation, leaves the new one alone.
	again := bridge(t, s, id, "B", "C", "inv-c2", "")
	if again.ConnectionID == c.ConnectionID || again.HistoryFloor <= c.HistoryFloor {
		t.Fatalf("bridged back %+v; want a new connection and floor after %+v", again, c)
	}
	if _, err := s.Disconnect(id, "A", c.ConnectionID); err != nil {
		t.Fatalf("A's retried disconnect = %v", err)
	}
	if _, err := s.AnswerInvitation(id, "C", "inv-c"); !errors.Is(err, ErrInvitationClosed) {
		t.Fatalf("stale answer = %v", err)
	}
	if st, _ := s.Status(id, "C"); st.ConnectionID != again.ConnectionID {
		t.Fatalf("C's connection after stale operations %+v; want %s", st, again.ConnectionID)
	}
	if _, err := s.Disconnect(id, "A", again.ConnectionID); !errors.Is(err, ErrNotBridger) {
		t.Fatalf("A disconnecting B's bridge = %v", err)
	}
}

func TestAParkedPollStopsAtItsConnectionsDeparture(t *testing.T) {
	s := newStore(t, 0)
	id := connectPair(t, s, "A", "B")
	c := bridge(t, s, id, "A", "C", "inv-c", "")
	cursor := read(t, s, id, "C", c.InitialAfter).Events[0].Sequence
	type result struct {
		out protocol.Events
		err error
	}
	done := make(chan result, 1)
	go func() {
		out, err := s.Events(context.Background(), id, "C", cursor, 5*time.Second)
		done <- result{out, err}
	}()
	// Wait until the poll is parked on C's connection.
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(time.Millisecond) {
		s.mu.Lock()
		cl := s.calls[id]
		s.mu.Unlock()
		cl.mu.Lock()
		n := cl.waiting["C"]
		cl.mu.Unlock()
		if n > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("C's poll never parked")
		}
	}
	if _, err := s.Disconnect(id, "A", c.ConnectionID); err != nil {
		t.Fatal(err)
	}
	r := <-done
	if r.err != nil || len(r.out.Events) != 1 || r.out.Events[0].Type != "PARTICIPANT_LEFT" || r.out.Events[0].SourceVN != "C" {
		t.Fatalf("parked poll %+v %v; want only C's own departure", r.out, r.err)
	}
	// Bridged back, a new poll reads the new connection only.
	again := bridge(t, s, id, "B", "C", "inv-c2", "")
	for _, e := range read(t, s, id, "C", 0).Events {
		if e.Sequence <= again.HistoryFloor {
			t.Fatalf("new connection read %d at or below its floor %d", e.Sequence, again.HistoryFloor)
		}
	}
	if DevelopmentTracing {
		if _, err := s.Transcript(id, "C"); !errors.Is(err, ErrForbidden) {
			t.Fatalf("bridged participant's transcript = %v", err)
		}
		if r, err := s.Transcript(id, "A"); err != nil {
			t.Fatalf("original party's transcript = %v", err)
		} else {
			r.Close()
		}
	}
}

func TestTheLastTwoAnnouncedParticipantsEndTheCall(t *testing.T) {
	s := newStore(t, 0)
	id := connectPair(t, s, "A", "B")
	bridge(t, s, id, "A", "C", "inv-c", "")
	invite(s, id, "C", "D", "inv-d", "")
	if _, err := s.Leave(id, "A"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Leave(id, "B"); err != nil {
		t.Fatal(err)
	}
	if !endedFor(s, id, "C") {
		t.Fatal("call with one participant left not ended")
	}
	if got := eventsOf(t, s, id); !slices.Equal(got, []string{"PARTICIPANT_LEFT A ", "PARTICIPANT_LEFT B ", "PARTICIPANT_LEFT C call_ended", "CALL_ENDED A hangup"}) {
		t.Fatalf("departures %v", got)
	}
	if DevelopmentTracing {
		data := string(mustRead(t, journalPath(s.cfg.Directory, id)))
		if want := `"type":"INVITATION_WITHDRAWN","sourceVN":"C","destinationVN":"D","startTimestamp"`; !contains(data, want) || !contains(data, `"reason":"call_ended"`) {
			t.Fatalf("pending invitation not withdrawn at the end:\n%s", data)
		}
	}
	if pending, err := s.Invitations(context.Background(), "D", 0); err != nil || len(pending) != 0 {
		t.Fatalf("the ended call still offers D its withdrawn invitation: %+v, %v", pending, err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.active) != 0 || len(s.pending) != 0 {
		t.Fatalf("slots %v pending %v outlived the call", s.active, s.pending)
	}
}

func TestPendingInvitationsPerVNAreBounded(t *testing.T) {
	s := newStore(t, 0)
	for i := range MaxPendingInvitationsPerVN {
		if _, err := s.Create(fmt.Sprintf("caller-%d", i), protocol.Dial{DestinationVN: "X"}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.Create("one-more", protocol.Dial{DestinationVN: "X"}); !errors.Is(err, ErrInviteeInvitationLimit) {
		t.Fatalf("dial past X's pending bound = %v", err)
	}
	id := connectPair(t, s, "A", "B")
	if _, err := invite(s, id, "A", "X", "inv-x", ""); !errors.Is(err, ErrInviteeInvitationLimit) {
		t.Fatalf("invite past X's pending bound = %v", err)
	}
	for i := range MaxPendingInvitationsPerCall {
		if _, err := invite(s, id, "A", fmt.Sprintf("v-%d", i), fmt.Sprintf("i-%d", i), ""); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := invite(s, id, "B", "v-extra", "i-extra", ""); !errors.Is(err, ErrInvitationLimit) {
		t.Fatalf("invite past the call's pending bound = %v", err)
	}
}

func TestEstablishmentIsObservedOnce(t *testing.T) {
	var mu sync.Mutex
	actions := []string{}
	s, err := New(Config{Directory: t.TempDir(), MaxMessageBytes: 4096, ObserveLifecycle: func(r LifecycleRecord) {
		mu.Lock()
		actions = append(actions, r.Action)
		mu.Unlock()
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	id := connectPair(t, s, "A", "B")
	bridge(t, s, id, "A", "C", "inv-c", "")
	mu.Lock()
	defer mu.Unlock()
	n := 0
	for _, a := range actions {
		if a == "call.established" {
			n++
		}
	}
	if n != 1 || actions[len(actions)-1] != "call.joined" {
		t.Fatalf("lifecycle %v; want one establishment, then a join", actions)
	}
}

func TestDepartedBridgedParticipantsAreForgottenAfterTheRetryWindow(t *testing.T) {
	s, clock := leaseStore(t)
	id := connected(t, s)
	c := bridge(t, s, id, "A", "C", "inv-c", "")
	s.Disconnect(id, "A", c.ConnectionID)
	clock.Advance(DefaultReceiptTTL)
	s.Status(id, "A") // A and B stay active
	s.Status(id, "B")
	s.sweep(clock.Now())
	st, err := s.Status(id, "A")
	if err != nil {
		t.Fatal(err)
	}
	if _, kept := st.Connected["C"]; kept {
		t.Fatalf("departed C still listed: %v", st.Connected)
	}
	if _, err := s.Status(id, "C"); !errors.Is(err, ErrForbidden) {
		t.Fatalf("forgotten C's status = %v", err)
	}
}

// Races named in review: each must settle on exactly one outcome.

func TestAnswerRacingWithdrawal(t *testing.T) {
	for i := range 50 {
		s := newStore(t, 0)
		id := connectPair(t, s, "A", "B")
		invite(s, id, "A", "C", "inv-c", "")
		var answerErr, withdrawErr error
		var wg sync.WaitGroup
		wg.Add(2)
		go func() { defer wg.Done(); _, answerErr = s.AnswerInvitation(id, "C", "inv-c") }()
		go func() { defer wg.Done(); _, withdrawErr = s.Withdraw(id, "A", "inv-c") }()
		wg.Wait()
		joined := answerErr == nil
		if joined == (withdrawErr == nil) || !errors.Is(errors.Join(answerErr, withdrawErr), ErrInvitationClosed) {
			t.Fatalf("round %d: answer %v, withdraw %v; want exactly one to win", i, answerErr, withdrawErr)
		}
		st, _ := s.Status(id, "A")
		if st.Connected["C"] != joined {
			t.Fatalf("round %d: C connected %v after answer %v", i, st.Connected["C"], answerErr)
		}
	}
}

func TestAnswerRacingInviterHangup(t *testing.T) {
	for i := range 50 {
		s := newStore(t, 0)
		id := connectPair(t, s, "A", "B")
		bridge(t, s, id, "A", "D", "inv-d", "") // keeps the call open without A
		invite(s, id, "A", "C", "inv-c", "")
		var answerErr, leaveErr error
		var wg sync.WaitGroup
		wg.Add(2)
		go func() { defer wg.Done(); _, answerErr = s.AnswerInvitation(id, "C", "inv-c") }()
		go func() { defer wg.Done(); _, leaveErr = s.Leave(id, "A") }()
		wg.Wait()
		if leaveErr != nil || answerErr != nil && !errors.Is(answerErr, ErrInvitationClosed) {
			t.Fatalf("round %d: answer %v, leave %v", i, answerErr, leaveErr)
		}
		st, _ := s.Status(id, "B")
		if st.Connected["C"] != (answerErr == nil) {
			t.Fatalf("round %d: C connected %v after answer %v", i, st.Connected["C"], answerErr)
		}
		s.mu.Lock()
		if s.active["C"] != map[bool]int{true: 1}[answerErr == nil] || s.pendingTotal("C") != 0 {
			t.Fatalf("round %d: C's slots %d pending %d", i, s.active["C"], s.pendingTotal("C"))
		}
		s.mu.Unlock()
	}
}

func TestDisconnectRacingANewConnectionGeneration(t *testing.T) {
	for i := range 50 {
		s := newStore(t, 0)
		id := connectPair(t, s, "A", "B")
		old := bridge(t, s, id, "A", "C", "inv-c", "")
		s.Leave(id, "C")
		invite(s, id, "B", "C", "inv-c2", "")
		var wg sync.WaitGroup
		var fresh protocol.Status
		var answerErr, disconnectErr error
		wg.Add(2)
		go func() { defer wg.Done(); fresh, answerErr = s.AnswerInvitation(id, "C", "inv-c2") }()
		go func() { defer wg.Done(); _, disconnectErr = s.Disconnect(id, "A", old.ConnectionID) }()
		wg.Wait()
		if answerErr != nil || disconnectErr != nil {
			t.Fatalf("round %d: answer %v, stale disconnect %v", i, answerErr, disconnectErr)
		}
		if st, _ := s.Status(id, "C"); st.ConnectionID != fresh.ConnectionID {
			t.Fatalf("round %d: stale disconnect reached the new connection", i)
		}
	}
}

func mustRead(t *testing.T, path string) []byte {
	requireDevelopmentTracing(t)
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func contains(s, sub string) bool { return strings.Contains(s, sub) }

// Review finding: retry identities outlive pressure. A settled invitation is
// never forgotten within its retry window to make room for new ones.
func TestInvitationRetryIdentitiesSurviveInvitationPressure(t *testing.T) {
	s, clock := leaseStore(t)
	id := connected(t, s)
	first, err := invite(s, id, "A", "C", "first", "")
	if err != nil {
		t.Fatal(err)
	}
	s.Withdraw(id, "A", "first")
	refused := false
	for i := range maxRetainedInvitations {
		inv := fmt.Sprintf("other-%d", i)
		if _, err := invite(s, id, "A", "C", inv, ""); err != nil {
			if !errors.Is(err, ErrInvitationLimit) {
				t.Fatal(err)
			}
			refused = true
			break
		}
		s.Withdraw(id, "A", inv)
	}
	if !refused {
		t.Fatal("no pressure refusal once every retained invitation was unexpired")
	}
	again, err := invite(s, id, "A", "C", "first", "")
	if err != nil || again.LastSequence < first.LastSequence {
		t.Fatalf("retry of the first invitation %+v %v", again, err)
	}
	if _, err := s.AnswerInvitation(id, "C", "first"); !errors.Is(err, ErrInvitationClosed) {
		t.Fatalf("the retried withdrawn invitation became answerable: %v", err)
	}
	// Once the retry window passes, records expire and invitations resume.
	clock.Advance(DefaultReceiptTTL)
	s.Status(id, "A")
	s.Status(id, "B")
	if _, err := invite(s, id, "A", "C", "after-window", ""); err != nil {
		t.Fatalf("invite after the window = %v", err)
	}
}

// Review finding: the bridger learns the connection it may disconnect from
// the committed join event, without the invitee's help.
func TestTheJoinEventNamesTheConnection(t *testing.T) {
	s := newStore(t, 0)
	id := connectPair(t, s, "A", "B")
	c := bridge(t, s, id, "A", "C", "inv-c", "")
	events := read(t, s, id, "A", 0).Events
	join := events[len(events)-1]
	if join.Type != "PARTICIPANT_JOINED" || join.ConnectionID == "" || join.ConnectionID != c.ConnectionID {
		t.Fatalf("join %+v; want C's connection %s", join, c.ConnectionID)
	}
	if _, err := s.Disconnect(id, "A", join.ConnectionID); err != nil {
		t.Fatal(err)
	}
}

func TestDepartureRecordsAreBounded(t *testing.T) {
	s := newStore(t, 0)
	id := connectPair(t, s, "A", "B")
	s.mu.Lock()
	cl := s.calls[id]
	s.mu.Unlock()
	cl.mu.Lock()
	for i := range maxDepartures + 5 {
		cl.forgetOldestDeparture()
		cl.departed[fmt.Sprintf("conn-%d", i)] = departure{vn: "X", left: uint64(i + 1)}
	}
	n, kept := len(cl.departed), cl.departed[fmt.Sprintf("conn-%d", maxDepartures+4)]
	cl.mu.Unlock()
	if n != maxDepartures || kept.left == 0 {
		t.Fatalf("%d departures kept (newest %+v); want %d, newest first", n, kept, maxDepartures)
	}
}
