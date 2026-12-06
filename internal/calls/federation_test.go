package calls

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/alpenlogic/number-five/internal/address"
	"github.com/alpenlogic/number-five/internal/protocol"
)

// trunkStore is a store on switch "local" whose VNs have limit 1, with a
// test clock and the remote departures it reports.
func trunkStore(t *testing.T) (*Store, string, *testClock, chan RemoteDeparture) {
	s, id, clock, departed, _ := trunkStorePeer(t)
	return s, id, clock, departed
}

// trunkStorePeer also returns the one configured trunk peer's switch ID.
func trunkStorePeer(t *testing.T) (*Store, string, *testClock, chan RemoteDeparture, string) {
	t.Helper()
	id, _ := address.NewSwitchID()
	clock := &testClock{now: time.Date(2026, 11, 5, 3, 0, 0, 0, time.UTC)}
	departed := make(chan RemoteDeparture, 8)
	s, err := New(Config{Directory: t.TempDir(), MaxMessageBytes: 4096, SwitchID: id, ParticipantLease: testLease, now: clock.Now,
		ActiveCallLimit: func(context.Context, string) (int, error) { return 1, nil },
		RemoteDeparture: func(d RemoteDeparture) { departed <- d }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	peer, _ := address.NewSwitchID()
	s.SetTrunkPeers([]string{peer})
	return s, id, clock, departed, peer
}

func vnOn(t *testing.T, id string) string {
	sub, _ := address.NewSubscriber()
	return address.VN(id, sub)
}

func TestRemoteCalleeIsNotCountedByTheOwner(t *testing.T) {
	s, local, _, _, other := trunkStorePeer(t)
	a, c := vnOn(t, local), vnOn(t, other)
	st, err := s.Create(a, protocol.Dial{DestinationVN: c})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.AnswerRemote(st.CallID, c, 1); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	counted, pending := s.active[c], s.pendingTotal(c)
	s.mu.Unlock()
	if counted != 0 || pending != 0 {
		t.Fatalf("owner counted a remote VN: active %d pending %d", counted, pending)
	}
	// A second caller reaches the same remote VN: its home decides busy.
	if _, err := s.Create(vnOn(t, local), protocol.Dial{DestinationVN: c}); err != nil {
		t.Fatalf("owner refused a second call to a remote VN: %v", err)
	}
}

func TestRemoteGenerationFence(t *testing.T) {
	s, local, _, departed, other := trunkStorePeer(t)
	a, c := vnOn(t, local), vnOn(t, other)
	st, _ := s.Create(a, protocol.Dial{DestinationVN: c})
	if _, err := s.AnswerRemote(st.CallID, c, 2); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AnswerRemote(st.CallID, c, 1); !errors.Is(err, ErrConflict) {
		t.Fatalf("older generation answer = %v; want conflict", err)
	}
	if err := s.CheckRemote(st.CallID, c, 1); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale generation read = %v; want conflict", err)
	}
	if err := s.CheckRemote(st.CallID, c, 2); err != nil {
		t.Fatalf("current generation read = %v", err)
	}
	if _, err := s.EndRemote(st.CallID, c, 2); err != nil {
		t.Fatal(err)
	}
	if d := <-departed; d.VN != c || d.Generation != 2 {
		t.Fatalf("departure %+v", d)
	}
	if err := s.CheckRemote(st.CallID, c, 2); err == nil {
		t.Fatal("a request renewed a callee after its terminal hangup")
	}
}

func TestCleanupBeforeDelayedAnswer(t *testing.T) {
	s, local, _, departed, other := trunkStorePeer(t)
	a, c := vnOn(t, local), vnOn(t, other)
	st, _ := s.Create(a, protocol.Dial{DestinationVN: c})
	// The home's cleanup arrives before its answer.
	ended, err := s.EndRemote(st.CallID, c, 1)
	if err != nil || !ended.Ended {
		t.Fatalf("hangup before answer: %+v %v", ended, err)
	}
	<-departed
	if _, err := s.AnswerRemote(st.CallID, c, 1); err == nil {
		t.Fatal("a delayed answer connected after the terminal hangup")
	}
	// The caller's slot is free again.
	if _, err := s.Create(a, protocol.Dial{DestinationVN: vnOn(t, other)}); err != nil {
		t.Fatalf("caller still counted after the call ended: %v", err)
	}
}

func TestProbeNeverRenews(t *testing.T) {
	s, local, clock, _, other := trunkStorePeer(t)
	a, c := vnOn(t, local), vnOn(t, other)
	st, _ := s.Create(a, protocol.Dial{DestinationVN: c})
	if got := s.Probe(st.CallID, c); got != "invited" {
		t.Fatalf("probe before answer = %s", got)
	}
	s.AnswerRemote(st.CallID, c, 1)
	// Probes every half lease never renew the callee; the caller renews
	// itself by reading, so only the callee's lease lapses.
	for range 3 {
		clock.Advance(testLease / 2)
		s.Probe(st.CallID, c)
		s.Status(st.CallID, a)
	}
	s.sweep(clock.Now())
	if got := s.Probe(st.CallID, c); got != "departed" && got != "unknown" {
		t.Fatalf("probes kept a remote callee connected: %s", got)
	}
}

func TestRemoteOfferSharesTheHomeCounters(t *testing.T) {
	s, local, _, _ := trunkStore(t)
	c, d := vnOn(t, local), vnOn(t, local)
	if err := s.AdmitRemoteOffer(c, "call-1"); err != nil {
		t.Fatal(err)
	}
	if err := s.ReserveRemoteSlot(c); err != nil {
		t.Fatal(err)
	}
	// c is on a trunk call: a local dial to it is busy, and so is another
	// trunk offer.
	if _, err := s.Create(d, protocol.Dial{DestinationVN: c}); !errors.Is(err, ErrBusy) {
		t.Fatalf("local dial to a callee on a trunk call = %v; want busy", err)
	}
	if err := s.AdmitRemoteOffer(c, "call-2"); !errors.Is(err, ErrBusy) {
		t.Fatalf("second offer = %v; want busy", err)
	}
	s.ReleaseRemoteSlot(c)
	s.SettleRemoteOffer(c, "call-1")
	if _, err := s.Create(d, protocol.Dial{DestinationVN: c}); err != nil {
		t.Fatalf("after release: %v", err)
	}
}

func TestInviteRefusesFederatedCalls(t *testing.T) {
	s, local, _, _, other := trunkStorePeer(t)
	a, b := vnOn(t, local), vnOn(t, local)
	ab := connectPair(t, s, a, b)
	if _, err := s.Invite(ab, a, protocol.Invite{DestinationVN: vnOn(t, other), InvitationID: "i1"}, ""); !errors.Is(err, ErrFederationUnsupported) {
		t.Fatalf("inviting a remote VN = %v", err)
	}
}

func TestNoTrunkKeepsForeignPrefixesLocal(t *testing.T) {
	id, _ := address.NewSwitchID()
	s, err := New(Config{Directory: t.TempDir(), MaxMessageBytes: 4096, SwitchID: id,
		ActiveCallLimit: func(context.Context, string) (int, error) { return 1, nil }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	// Fixed demonstration numbers keep their own prefix on a switch with a
	// random ID: without a trunk they ring, count and release locally.
	demo, _ := address.NewSwitchID()
	a, b := vnOn(t, demo), vnOn(t, demo)
	st, err := s.Create(a, protocol.Dial{DestinationVN: b})
	if err != nil {
		t.Fatal(err)
	}
	if inv, _ := s.Invitations(context.Background(), b, 0); len(inv) != 1 {
		t.Fatalf("a local demonstration call did not ring: %d invitations", len(inv))
	}
	if _, err := s.Answer(st.CallID, b); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Create(vnOn(t, demo), protocol.Dial{DestinationVN: b}); !errors.Is(err, ErrBusy) {
		t.Fatalf("a demonstration callee on a call = %v; want busy", err)
	}
	s.Leave(st.CallID, a)
	if _, err := s.Create(a, protocol.Dial{DestinationVN: b}); err != nil {
		t.Fatalf("slots not released after hangup: %v", err)
	}
}
