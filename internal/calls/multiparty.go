package calls

import (
	"crypto/sha256"
	"time"

	"github.com/alpenlogic/number-five/internal/protocol"
)

// Announced multiparty calls: any connected participant may bridge another
// VN in with an invitation; every attempt, join, decline, withdrawal and
// departure is an event all participants see. Silent additions are not
// implemented.

// member is one current connection to a call.
type member struct {
	connection string
	// floor is the history floor: reads see only events after it. initial
	// is where the connection's first read starts.
	floor, initial uint64
	bridgedBy      string // empty for the original parties
	invitation     string
	// original marks the caller's connection and the callee's first one,
	// which may read the whole call.
	original bool
}

// departure briefly remembers an ended connection, so a poll parked on it
// gets its own departure, and a bridger's retried disconnect is recognized.
type departure struct {
	vn, bridgedBy string
	floor, left   uint64
	expires       time.Time
}

// Invitation states. Settled invitations stay until they expire, so a retry
// returns its original outcome instead of becoming a new operation.
const (
	invitationPending   = "pending"
	invitationAccepted  = "accepted"
	invitationDeclined  = "declined"
	invitationWithdrawn = "withdrawn"
)

// maxRetainedInvitations bounds a call's pending and settled invitations.
// A settled one is kept for the whole retry window, so a retry is never
// mistaken for a new invitation; at the bound new invitations are refused.
// maxDepartures bounds remembered ended connections; forgetting one early
// only makes a stale request on it fail, never reach another connection.
const (
	maxRetainedInvitations = 64
	maxDepartures          = 2 * maxRetainedInvitations
)

// forgetOldestDeparture makes room for one more departure record.
func (c *call) forgetOldestDeparture() {
	if len(c.departed) < maxDepartures {
		return
	}
	oldest := ""
	for id, d := range c.departed {
		if oldest == "" || d.left < c.departed[oldest].left {
			oldest = id
		}
	}
	delete(c.departed, oldest)
}

type invitation struct {
	id, inviter, invitee, history, name string
	digest                              [32]byte
	sequence                            uint64 // its PARTICIPANT_INVITED
	state                               string
	connection                          string    // once accepted
	expires                             time.Time // once settled
}

func inviteDigest(in protocol.Invite) [32]byte {
	return sha256.Sum256([]byte(in.DestinationVN + "\x00" + in.History))
}

// pendingFor is vn's pending invitation to the call, if any; a VN has at
// most one. The caller holds c.mu.
func (c *call) pendingFor(vn string) *invitation {
	for _, inv := range c.invitations {
		if inv.invitee == vn && inv.state == invitationPending {
			return inv
		}
	}
	return nil
}

func (c *call) pendingCount() int {
	n := 0
	for _, inv := range c.invitations {
		if inv.state == invitationPending {
			n++
		}
	}
	return n
}

// prune forgets expired departures and settled invitations, and drops a
// bridged VN from Connected once nothing about it is remembered, so a long
// call's membership history stays bounded. The caller holds c.mu.
func (c *call) prune(now time.Time) {
	// A live call keeps note links only for connected recipients; an ended
	// call keeps them for its final readers until it is released.
	if !c.status.Ended {
		for vn := range c.notes {
			if !c.status.Connected[vn] {
				delete(c.notes, vn)
			}
		}
	}
	for id, d := range c.departed {
		if !now.Before(d.expires) {
			delete(c.departed, id)
		}
	}
	for id, inv := range c.invitations {
		if inv.state != invitationPending && !now.Before(inv.expires) {
			delete(c.invitations, id)
		}
	}
	for vn, connected := range c.status.Connected {
		if connected || vn == c.status.Caller || vn == c.status.Callee {
			continue
		}
		remembered := false
		for _, d := range c.departed {
			remembered = remembered || d.vn == vn
		}
		if !remembered {
			delete(c.status.Connected, vn)
		}
	}
}

// addPending records one more unsettled invitation of vn's to c, and
// settlePending gives one back. The caller holds s.mu.
func (s *Store) addPending(vn string, c *call) {
	if s.remote(vn) {
		return // its home switch counts it
	}
	if s.pending[vn] == nil {
		s.pending[vn] = map[*call]int{}
	}
	s.pending[vn][c]++
}
func (s *Store) settlePending(vn string, c *call) {
	if s.remote(vn) {
		return
	}
	calls := s.pending[vn]
	if calls[c]--; calls[c] <= 0 {
		delete(calls, c)
	}
	if len(calls) == 0 {
		delete(s.pending, vn)
	}
}

// pendingTotal counts vn's unsettled invitations across calls. The caller
// holds s.mu.
func (s *Store) pendingTotal(vn string) int {
	n := 0
	for _, k := range s.pending[vn] {
		n += k
	}
	return n + len(s.remotePending[vn])
}

// settleAll gives back every pending invitation of a call that failed and
// can record nothing more. The caller holds c.mu and s.mu.
func (s *Store) settleAll(c *call) {
	if !c.established && !c.status.Ended {
		s.settlePending(c.status.Callee, c)
	}
	for _, inv := range c.invitations {
		if inv.state == invitationPending {
			inv.state = invitationWithdrawn
			s.settlePending(inv.invitee, c)
		}
	}
}

// notifyInvitations wakes invitation listings. The caller holds c.mu.
func (s *Store) notifyInvitations() {
	s.mu.Lock()
	if !s.closed {
		close(s.changed)
		s.changed = make(chan struct{})
	}
	s.mu.Unlock()
}

// settle closes a pending invitation and frees its invitee's pending slot.
func (s *Store) settle(c *call, inv *invitation, state string) {
	inv.state = state
	inv.expires = s.cfg.now().Add(s.cfg.ReceiptTTL)
	s.mu.Lock()
	s.settlePending(inv.invitee, c)
	s.mu.Unlock()
}

// withdrawAll withdraws the pending invitations that match, in invitation
// sequence order, recording each.
func (s *Store) withdrawAll(c *call, match func(*invitation) bool, reason string) error {
	var due []*invitation
	for _, inv := range c.invitations {
		if inv.state == invitationPending && match(inv) {
			due = append(due, inv)
		}
	}
	if len(due) == 0 {
		return nil
	}
	for i := 1; i < len(due); i++ {
		for j := i; j > 0 && due[j].sequence < due[j-1].sequence; j-- {
			due[j], due[j-1] = due[j-1], due[j]
		}
	}
	for _, inv := range due {
		if _, err := s.append(c, protocol.Event{Type: "INVITATION_WITHDRAWN", SourceVN: inv.inviter, DestinationVN: inv.invitee, InvitationID: inv.id, Reason: reason}); err != nil {
			return err
		}
		s.settle(c, inv, invitationWithdrawn)
	}
	s.notifyInvitations()
	return nil
}

// depart records a participant's departure, then withdraws the invitations
// it sent, since an inviter who leaves takes its invitations with it.
func (s *Store) depart(c *call, e protocol.Event) error {
	if _, err := s.append(c, e); err != nil {
		return err
	}
	return s.withdrawAll(c, func(inv *invitation) bool { return inv.inviter == e.SourceVN }, "inviter_left")
}

// MaxParticipants is the configured bound on a call's connected
// participants, advertised by the service.
func (s *Store) MaxParticipants() int { return s.cfg.MaxParticipants }

// Invite bridges in.DestinationVN into the call on behalf of vn, a connected
// participant. name is the invitee's display name, recorded for everyone.
// The same invitation ID with the same request returns its outcome again.
func (s *Store) Invite(id, vn string, in protocol.Invite, name string) (protocol.Status, error) {
	if in.InvitationID == "" || len(in.InvitationID) > 128 {
		return protocol.Status{}, ErrInvalid
	}
	switch in.History {
	case "":
		in.History = "none"
	case "none", "retained":
	default:
		return protocol.Status{}, ErrInvalid
	}
	if in.DestinationVN == "" || in.DestinationVN == vn {
		return protocol.Status{}, ErrInvalidInvitee
	}
	if s.remote(in.DestinationVN) {
		return protocol.Status{}, ErrFederationUnsupported
	}
	limit, err := s.limit(in.DestinationVN)
	if err != nil {
		return protocol.Status{}, err
	}
	c, err := s.lookup(id, vn)
	if err != nil {
		return protocol.Status{}, err
	}
	defer c.mu.Unlock()
	if s.remote(c.status.Caller) || s.remote(c.status.Callee) {
		return protocol.Status{}, ErrFederationUnsupported
	}
	digest := inviteDigest(in)
	if inv := c.invitations[in.InvitationID]; inv != nil {
		if inv.inviter != vn || inv.digest != digest {
			return protocol.Status{}, ErrConflict
		}
		s.renew(c, vn)
		st := c.view(vn)
		st.InvitationID = inv.id
		return st, nil
	}
	if c.status.Ended || c.members[vn] == nil {
		return protocol.Status{}, ErrConflict
	}
	if !c.established {
		return protocol.Status{}, ErrNotEstablished
	}
	if c.members[in.DestinationVN] != nil {
		return protocol.Status{}, ErrAlreadyParticipant
	}
	if c.pendingFor(in.DestinationVN) != nil {
		return protocol.Status{}, ErrPendingInvitation
	}
	if c.pendingCount() >= MaxPendingInvitationsPerCall {
		return protocol.Status{}, ErrInvitationLimit
	}
	if len(c.members) >= s.cfg.MaxParticipants {
		return protocol.Status{}, ErrParticipantLimit
	}
	// Expired records make room; unexpired ones are retry identities and
	// stay, so under pressure a new invitation is refused instead.
	if len(c.invitations) >= maxRetainedInvitations {
		c.prune(s.cfg.now())
		if len(c.invitations) >= maxRetainedInvitations {
			return protocol.Status{}, ErrInvitationLimit
		}
	}
	// Busy and the invitee's pending bound are checked and reserved together;
	// capacity is checked again when the invitee answers.
	s.mu.Lock()
	switch {
	case s.admitting() != nil:
		s.mu.Unlock()
		return protocol.Status{}, ErrMaintenance
	case s.auditAdmits() != nil:
		s.mu.Unlock()
		return protocol.Status{}, ErrAuditUnavailable
	case s.active[in.DestinationVN] >= limit:
		s.mu.Unlock()
		return protocol.Status{}, ErrBusy
	case s.pendingTotal(in.DestinationVN) >= MaxPendingInvitationsPerVN:
		s.mu.Unlock()
		return protocol.Status{}, ErrInviteeInvitationLimit
	}
	s.addPending(in.DestinationVN, c)
	s.mu.Unlock()
	e, err := s.append(c, protocol.Event{Type: "PARTICIPANT_INVITED", SourceVN: vn, DestinationVN: in.DestinationVN, InvitationID: in.InvitationID, Name: name})
	if err != nil {
		s.mu.Lock()
		s.settlePending(in.DestinationVN, c)
		s.mu.Unlock()
		return protocol.Status{}, err
	}
	c.invitations[in.InvitationID] = &invitation{id: in.InvitationID, inviter: vn, invitee: in.DestinationVN, history: in.History, name: name, digest: digest, sequence: e.Sequence, state: invitationPending}
	s.notifyInvitations()
	if !s.remote(in.DestinationVN) {
		s.hintInvitation(in.DestinationVN, c.status.CallID, in.InvitationID)
	}
	s.renew(c, vn)
	st := c.view(vn)
	st.InvitationID = in.InvitationID
	return st, nil
}

// accept answers vn's bridge invitation. A retry while that connection is
// current returns the same connection; once it has ended, or the invitation
// was declined or withdrawn, the invitation is closed. The caller holds c.mu.
func (s *Store) accept(c *call, vn, invitationID string, limit int) (protocol.Status, error) {
	inv := c.invitations[invitationID]
	if inv == nil || inv.invitee != vn {
		return protocol.Status{}, ErrForbidden
	}
	answered := func() protocol.Status {
		s.renew(c, vn)
		st := c.view(vn)
		st.InvitationID, st.Inviter = inv.id, inv.inviter
		return st
	}
	switch inv.state {
	case invitationAccepted:
		if m := c.members[vn]; m != nil && m.connection == inv.connection {
			return answered(), nil
		}
		return protocol.Status{}, ErrInvitationClosed
	case invitationDeclined, invitationWithdrawn:
		return protocol.Status{}, ErrInvitationClosed
	}
	if c.members[vn] != nil {
		return protocol.Status{}, ErrAlreadyParticipant
	}
	// Capacity is rechecked now, not taken from invitation time; a refusal
	// leaves the invitation pending, since invitations do not expire.
	if len(c.members) >= s.cfg.MaxParticipants {
		return protocol.Status{}, ErrParticipantLimit
	}
	if !s.reserveSlot(vn, limit) {
		return protocol.Status{}, ErrCallLimit
	}
	if _, err := s.append(c, protocol.Event{Type: "PARTICIPANT_JOINED", SourceVN: vn, By: inv.inviter, InvitationID: inv.id, Name: inv.name}); err != nil {
		s.mu.Lock()
		s.releaseSlot(vn)
		s.mu.Unlock()
		return protocol.Status{}, err
	}
	m := c.members[vn]
	// Shared history is what the inviter itself can see, never more. A
	// pending invitation's inviter is connected: leaving withdraws it.
	if inviter := c.members[inv.inviter]; inv.history == "retained" && inviter != nil {
		m.floor, m.initial = inviter.floor, inviter.floor
	}
	inv.connection = m.connection
	s.settle(c, inv, invitationAccepted)
	s.notifyInvitations()
	return answered(), nil
}

// Decline refuses vn's bridge invitation; a retry is answered again.
func (s *Store) Decline(id, vn, invitationID string) (protocol.Status, error) {
	c, err := s.lookup(id, vn)
	if err != nil {
		return protocol.Status{}, err
	}
	defer c.mu.Unlock()
	inv := c.invitations[invitationID]
	if inv == nil || inv.invitee != vn {
		return protocol.Status{}, ErrForbidden
	}
	switch inv.state {
	case invitationDeclined:
		return c.view(vn), nil
	case invitationAccepted, invitationWithdrawn:
		return protocol.Status{}, ErrInvitationClosed
	}
	if _, err = s.append(c, protocol.Event{Type: "INVITATION_DECLINED", SourceVN: vn, InvitationID: inv.id}); err != nil {
		return protocol.Status{}, err
	}
	s.settle(c, inv, invitationDeclined)
	s.notifyInvitations()
	return c.view(vn), nil
}

// Withdraw cancels a pending invitation vn sent; a retry is answered again.
func (s *Store) Withdraw(id, vn, invitationID string) (protocol.Status, error) {
	c, err := s.lookup(id, vn)
	if err != nil {
		return protocol.Status{}, err
	}
	defer c.mu.Unlock()
	inv := c.invitations[invitationID]
	if inv == nil || inv.inviter != vn {
		return protocol.Status{}, ErrForbidden
	}
	switch inv.state {
	case invitationWithdrawn:
		return c.view(vn), nil
	case invitationAccepted, invitationDeclined:
		return protocol.Status{}, ErrInvitationClosed
	}
	if err = s.withdrawAll(c, func(i *invitation) bool { return i == inv }, "withdrawn"); err != nil {
		return protocol.Status{}, err
	}
	s.renew(c, vn)
	return c.view(vn), nil
}

// Disconnect removes the connection vn bridged in, as a conference host can
// drop a line it added. Only that bridger may; a retry after the connection
// ended is answered again.
func (s *Store) Disconnect(id, vn, connectionID string) (protocol.Status, error) {
	c, err := s.lookup(id, vn)
	if err != nil {
		return protocol.Status{}, err
	}
	defer c.mu.Unlock()
	if d, gone := c.departed[connectionID]; gone {
		if d.bridgedBy != vn || d.bridgedBy == "" {
			return protocol.Status{}, ErrNotBridger
		}
		return c.view(vn), nil
	}
	target := ""
	for other, m := range c.members {
		if m.connection == connectionID {
			target = other
		}
	}
	if target == "" || c.members[target].bridgedBy != vn || c.members[vn] == nil {
		return protocol.Status{}, ErrNotBridger
	}
	if err = s.depart(c, protocol.Event{Type: "PARTICIPANT_LEFT", SourceVN: target, Reason: "disconnected", By: vn}); err != nil {
		return protocol.Status{}, err
	}
	if c.over() && !c.status.Ended {
		if err = s.finish(c, "disconnected"); err != nil {
			return protocol.Status{}, err
		}
	}
	s.renew(c, vn)
	return c.view(vn), nil
}
