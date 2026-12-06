package calls

import (
	"errors"

	"github.com/alpenlogic/number-five/internal/address"
	"github.com/alpenlogic/number-five/internal/protocol"
)

// Direct-trunk support (§12). A VN whose switch ID is not this switch's is
// remote: its home switch alone counts its call slots and pending
// invitations, so this store never counts it. As an owner the store holds
// calls to remote callees exactly like local ones; as a remote home it
// lends its own subscribers' counters to calls owned elsewhere.

// ErrFederationUnsupported refuses what the first trunk increment does not
// carry: bridging into a call with a remote party, or inviting a remote VN.
var ErrFederationUnsupported = errors.New("federation_unsupported")

// RemoteDeparture reports that a remote callee left, or that a call to one
// ended before it connected, with the answering generation it last used.
type RemoteDeparture struct {
	CallID, VN, Reason string
	Generation         uint64
}

// remote reports whether vn's home is a configured trunk peer. Without a
// trunk every VN is local, including fixed demonstration numbers whose
// prefix differs from this switch's ID.
func (s *Store) remote(vn string) bool {
	peers := s.trunkPeers.Load()
	if peers == nil {
		return false
	}
	id, _, ok := address.ParseVN(vn)
	return ok && id != s.cfg.SwitchID && (*peers)[id]
}

// SetTrunkPeers names the switches whose VNs are remote: their home
// switches count them. The trunk sets it once, before carrying calls.
func (s *Store) SetTrunkPeers(ids []string) {
	m := map[string]bool{}
	for _, id := range ids {
		m[id] = true
	}
	s.trunkPeers.Store(&m)
}

// departed tells the trunk adapter, outside every lock, that a remote callee
// is gone. The caller holds c.mu.
func (s *Store) departedRemote(c *call, vn, reason string) {
	if s.cfg.RemoteDeparture == nil || !s.remote(vn) || c.remoteReported {
		return
	}
	c.remoteReported = true
	d := RemoteDeparture{CallID: c.status.CallID, VN: vn, Reason: reason, Generation: c.remoteGeneration}
	go s.cfg.RemoteDeparture(d)
}

// AnswerRemote connects a remote callee for its home's answering generation.
// A generation below one already seen, or any answer after the callee's
// terminal hangup, fails: a delayed answer never reconnects it.
func (s *Store) AnswerRemote(id, vn string, generation uint64) (protocol.Status, error) {
	if !s.remote(vn) {
		return protocol.Status{}, ErrForbidden
	}
	c, err := s.lookup(id, vn)
	if err != nil {
		return protocol.Status{}, err
	}
	if c.ending {
		c.mu.Unlock()
		return protocol.Status{}, ErrCallEnding
	}
	if c.remoteFenced || generation < c.remoteGeneration {
		c.mu.Unlock()
		return protocol.Status{}, ErrConflict
	}
	c.remoteGeneration = generation
	c.mu.Unlock()
	return s.answer(id, vn, "")
}

// UnansweredRemote ends a call whose remote callee's home settled the ring
// unanswered at its own deadline, with the home's deposit: the end needs no
// further word from the home. A call already ending for another reason is
// left to finish; ended reports whether this report ended it, or ended it
// before (a retry).
func (s *Store) UnansweredRemote(id, vn string, generation uint64, d *protocol.MessageDeposit) (protocol.Status, bool, error) {
	if !s.remote(vn) {
		return protocol.Status{}, false, ErrForbidden
	}
	c, err := s.lookup(id, vn)
	if err != nil {
		return protocol.Status{}, false, err
	}
	defer c.mu.Unlock()
	switch {
	case vn != c.status.Callee || c.established || generation < c.remoteGeneration:
		return protocol.Status{}, false, ErrConflict
	case c.ending:
		return snapshot(c), false, nil
	case c.status.Ended:
		return snapshot(c), true, nil
	}
	c.remoteReported, c.remoteDeposit = true, d
	if err := s.end(c, "no_answer"); err != nil {
		return protocol.Status{}, false, err
	}
	return snapshot(c), true, nil
}

// DepositRing leaves an unanswered trunk ring's message for its local
// callee as the caller's note, as for a local call.
func (s *Store) DepositRing(caller, callee string, m *protocol.DialMessage) *protocol.MessageDeposit {
	return s.deposit(caller, callee, m)
}

// RecordMissed records, for a local callee, that a trunk caller's call
// rang unanswered. The record is keyed by Call ID, so a retry writes it
// once.
func (s *Store) RecordMissed(caller, callee, callID, reason string) error {
	if s.cfg.MissedCall == nil {
		return nil
	}
	return s.cfg.MissedCall(caller, callee, callID, reason)
}

// RefuseBusy records a trunk caller's busy attempt for a local callee and
// deposits its message, as Create does for a local caller, and returns the
// busy error to relay.
func (s *Store) RefuseBusy(caller, callee string, m *protocol.DialMessage) error {
	busy := &BusyError{}
	if s.cfg.BusyCall != nil {
		busy.AttemptID = s.cfg.BusyCall(caller, callee)
	}
	if m != nil {
		busy.Deposit = s.deposit(caller, callee, m)
	}
	return busy
}

// EndRemote is a remote callee's hangup or decline. It is terminal for that
// callee whether or not its answer has arrived: a connected callee departs;
// one still ringing ends the two-party call as declined. Retries succeed.
func (s *Store) EndRemote(id, vn string, generation uint64) (protocol.Status, error) {
	if !s.remote(vn) {
		return protocol.Status{}, ErrForbidden
	}
	c, err := s.lookup(id, vn)
	if err != nil {
		return protocol.Status{}, err
	}
	defer c.mu.Unlock()
	if generation < c.remoteGeneration {
		// A delayed hangup for an earlier answer never ends a newer one.
		return protocol.Status{}, ErrConflict
	}
	c.remoteFenced = true
	c.remoteGeneration = generation
	switch {
	case c.status.Ended:
	case c.status.Connected[vn]:
		if err = s.depart(c, protocol.Event{Type: "PARTICIPANT_LEFT", SourceVN: vn}); err != nil {
			return protocol.Status{}, err
		}
		if c.over() && !c.status.Ended {
			err = s.finish(c, "hangup")
		}
	default:
		err = s.finish(c, "declined")
	}
	if err != nil {
		return protocol.Status{}, err
	}
	return snapshot(c), nil
}

// Probe reports vn's membership in a call without renewing any lease:
// "invited", "connected", "departed" or "unknown".
func (s *Store) Probe(id, vn string) string {
	c, err := s.lookup(id, vn)
	if err != nil {
		return "unknown"
	}
	defer c.mu.Unlock()
	connected, seen := c.status.Connected[vn]
	switch {
	case c.status.Ended || seen && !connected || c.remoteFenced:
		return "departed"
	case connected:
		return "connected"
	}
	return "invited"
}

// AdmitRemoteOffer rings a local subscriber for a call owned by another
// switch, with the same busy, pending, maintenance and license checks as a
// local dial, and holds one pending invitation for it under key.
func (s *Store) AdmitRemoteOffer(vn, key string) error {
	limit, err := s.limit(vn)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case s.closed:
		return ErrUnavailable
	case s.admitting() != nil:
		return s.admitting()
	case s.licensed() != nil:
		return s.licensed()
	case s.active[vn] >= limit:
		return ErrBusy
	case s.pendingTotal(vn) >= MaxPendingInvitationsPerVN:
		return ErrInviteeInvitationLimit
	}
	if s.remotePending[vn] == nil {
		s.remotePending[vn] = map[string]bool{}
	}
	s.remotePending[vn][key] = true
	s.notifyLocked()
	s.hintInvitation(vn, "", "") // the trunk call's ID is its home switch's
	return nil
}

// SettleRemoteOffer gives back the pending invitation AdmitRemoteOffer held.
func (s *Store) SettleRemoteOffer(vn, key string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if delete(s.remotePending[vn], key); len(s.remotePending[vn]) == 0 {
		delete(s.remotePending, vn)
	}
	s.notifyLocked()
}

// ReserveRemoteSlot connects a local subscriber to a call owned elsewhere,
// counting it against the same active-call limit as its local calls.
func (s *Store) ReserveRemoteSlot(vn string) error {
	limit, err := s.limit(vn)
	if err != nil {
		return err
	}
	if !s.reserveSlot(vn, limit) {
		return ErrCallLimit
	}
	return nil
}

// ReleaseRemoteSlot frees the slot ReserveRemoteSlot took.
func (s *Store) ReleaseRemoteSlot(vn string) {
	s.mu.Lock()
	s.releaseSlot(vn)
	s.mu.Unlock()
}

// Changed is closed at the next change that can affect invitation listings.
func (s *Store) Changed() <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.changed
}

// notifyLocked wakes invitation listings. The caller holds s.mu.
func (s *Store) notifyLocked() {
	close(s.changed)
	s.changed = make(chan struct{})
}

// CheckRemote admits a remote callee's renewing request (a read, message or
// status) only for its current answering generation and before its terminal
// hangup, so a stale or late request from its home never renews it.
func (s *Store) CheckRemote(id, vn string, generation uint64) error {
	if !s.remote(vn) {
		return ErrForbidden
	}
	c, err := s.lookup(id, vn)
	if err != nil {
		return err
	}
	defer c.mu.Unlock()
	if c.remoteFenced || generation != c.remoteGeneration {
		return ErrConflict
	}
	return nil
}

// Abandon ends a call its remote callee's home refused or could not be
// reached for, before the caller learned its Call ID.
func (s *Store) Abandon(id, caller, cause string) {
	c, err := s.lookup(id, caller)
	if err != nil {
		return
	}
	defer c.mu.Unlock()
	c.remoteReported = true // the home refused or never held it
	if !c.status.Ended {
		_ = s.finish(c, cause)
	}
}
