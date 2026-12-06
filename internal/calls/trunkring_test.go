package calls

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/alpenlogic/number-five/internal/address"
	"github.com/alpenlogic/number-five/internal/protocol"
)

// homeAnswer is what a remote callee's home said about a ring.
type homeAnswer struct {
	deposit *protocol.MessageDeposit
	ok      bool
}

// ringStore is a trunk store whose unanswered remote rings ask for the
// home's answer; each waits for one value on reply.
func ringStore(t *testing.T) (s *Store, local, peer string, asked chan RemoteDeparture, reply chan homeAnswer) {
	t.Helper()
	local, _ = address.NewSwitchID()
	peer, _ = address.NewSwitchID()
	asked, reply = make(chan RemoteDeparture, 4), make(chan homeAnswer, 4)
	s, err := New(Config{Directory: t.TempDir(), MaxMessageBytes: 4096, SwitchID: local, ParticipantLease: testLease,
		ActiveCallLimit: func(context.Context, string) (int, error) { return 1, nil },
		EndRemoteRing: func(d RemoteDeparture) (*protocol.MessageDeposit, bool) {
			asked <- d
			a := <-reply
			return a.deposit, a.ok
		}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { close(reply); s.Close() })
	s.SetTrunkPeers([]string{peer})
	return s, local, peer, asked, reply
}

// callEnded waits for vn's view of CALL_ENDED.
func callEnded(t *testing.T, s *Store, id, vn string) protocol.Event {
	t.Helper()
	if !DevelopmentTracing {
		t.Skip("production keeps no ended call to read")
	}
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		evs, err := s.Events(context.Background(), id, vn, 0, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range evs.Events {
			if e.Type == "CALL_ENDED" {
				return e
			}
		}
	}
	t.Fatal("no CALL_ENDED")
	return protocol.Event{}
}

func TestAnUnansweredTrunkRingEndsWithTheHomesDeposit(t *testing.T) {
	s, local, peer, asked, reply := ringStore(t)
	a, c := vnOn(t, local), vnOn(t, peer)
	st, err := s.Create(a, protocol.Dial{DestinationVN: c, Message: &protocol.DialMessage{MessageID: "m1", Message: "call me"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Leave(st.CallID, a); err != nil {
		t.Fatal(err)
	}
	d := <-asked
	if d.CallID != st.CallID || d.VN != c || d.Reason != "hangup" {
		t.Fatalf("asked the home: %+v", d)
	}
	// Ending: the callee's answer is refused, and the call is not held
	// while the home is asked.
	if _, err := s.AnswerRemote(st.CallID, c, 1); !errors.Is(err, ErrCallEnding) {
		t.Fatalf("an answer while ending: %v", err)
	}
	done := make(chan error, 1)
	go func() { _, err := s.Events(context.Background(), st.CallID, a, 0, 0); done <- err }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("a read waited on the home's answer")
	}
	reply <- homeAnswer{&protocol.MessageDeposit{Outcome: "deposited", Sequence: 7}, true}
	if e := callEnded(t, s, st.CallID, a); e.Reason != "hangup" || e.MessageDeposit == nil || *e.MessageDeposit != (protocol.MessageDeposit{Outcome: "deposited", Sequence: 7}) {
		t.Fatalf("CALL_ENDED: %+v %+v", e, e.MessageDeposit)
	}
}

func TestATrunkRingWithoutTheHomesAnswerEndsUnknown(t *testing.T) {
	s, local, peer, asked, reply := ringStore(t)
	a, c := vnOn(t, local), vnOn(t, peer)
	st, err := s.Create(a, protocol.Dial{DestinationVN: c, Message: &protocol.DialMessage{MessageID: "m1", Message: "call me"}})
	if err != nil {
		t.Fatal(err)
	}
	s.Leave(st.CallID, a)
	<-asked
	reply <- homeAnswer{} // no complete reply
	if e := callEnded(t, s, st.CallID, a); e.MessageDeposit == nil || e.MessageDeposit.Outcome != protocol.DepositUnknown {
		t.Fatalf("CALL_ENDED without the home's answer: %+v", e.MessageDeposit)
	}
}

func TestTheHomesRingReportEndsTheCall(t *testing.T) {
	s, local, peer, _, _ := ringStore(t)
	a, c := vnOn(t, local), vnOn(t, peer)
	st, err := s.Create(a, protocol.Dial{DestinationVN: c, Message: &protocol.DialMessage{MessageID: "m1", Message: "call me"}})
	if err != nil {
		t.Fatal(err)
	}
	dep := &protocol.MessageDeposit{Outcome: "deposited", Sequence: 3}
	if _, ended, err := s.UnansweredRemote(st.CallID, c, 0, dep); err != nil || !ended {
		t.Fatalf("report: %v %v", ended, err)
	}
	if e := callEnded(t, s, st.CallID, a); e.Reason != "no_answer" || e.MessageDeposit == nil || *e.MessageDeposit != *dep {
		t.Fatalf("CALL_ENDED after the home's report: %+v %+v", e, e.MessageDeposit)
	}
	// A retried report finds the call gone or ended, never a second end.
	if _, ended, err := s.UnansweredRemote(st.CallID, c, 0, dep); err == nil && !ended {
		t.Fatalf("a retried report: %v %v", ended, err)
	}
}

func TestARingReportWhileEndingLeavesTheEndToTheCancel(t *testing.T) {
	s, local, peer, asked, reply := ringStore(t)
	a, c := vnOn(t, local), vnOn(t, peer)
	st, _ := s.Create(a, protocol.Dial{DestinationVN: c, Message: &protocol.DialMessage{MessageID: "m1", Message: "call me"}})
	s.Leave(st.CallID, a)
	<-asked
	if _, ended, err := s.UnansweredRemote(st.CallID, c, 0, &protocol.MessageDeposit{Outcome: "deposited", Sequence: 9}); err != nil || ended {
		t.Fatalf("a report crossing the cancel: %v %v", ended, err)
	}
	reply <- homeAnswer{&protocol.MessageDeposit{Outcome: "deposited", Sequence: 9}, true}
	if e := callEnded(t, s, st.CallID, a); e.Reason != "hangup" || e.MessageDeposit.Sequence != 9 {
		t.Fatalf("CALL_ENDED: %+v %+v", e, e.MessageDeposit)
	}
}
