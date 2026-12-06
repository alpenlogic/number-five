package calls

import (
	"github.com/alpenlogic/number-five/internal/events"
	"github.com/alpenlogic/number-five/internal/protocol"
)

// Hints receives best-effort, payload-free activity hints for numbers' event
// streams (§11). Both methods run under store locks and must not block or
// call the store.
type Hints interface {
	Publish(vn string, h events.Hint)
	Broadcast(h events.Hint)
}

// hintCall tells c's current members, and a member this event removed, to
// read the call. A member's own message hints nobody of itself. Unpublished
// calls are skipped: a reader could not find them yet. The caller holds c.mu.
func (s *Store) hintCall(c *call, e protocol.Event) {
	if s.cfg.Hints == nil || !c.published {
		return
	}
	h := events.Hint{Kind: events.Call, CallID: c.status.CallID, Sequence: e.Sequence}
	for vn := range c.members {
		if e.Type != "MESSAGE" || vn != e.SourceVN {
			s.cfg.Hints.Publish(vn, h)
		}
	}
	if e.Type == "PARTICIPANT_LEFT" && c.members[e.SourceVN] == nil {
		s.cfg.Hints.Publish(e.SourceVN, h) // the event that removed it
	}
}

// hintInvitation tells vn it has a new pending invitation to read.
func (s *Store) hintInvitation(vn, callID, invitationID string) {
	if s.cfg.Hints != nil {
		s.cfg.Hints.Publish(vn, events.Hint{Kind: events.Invitation, CallID: callID, InvitationID: invitationID})
	}
}

// hintMaintenance tells every stream to reread the maintenance notice.
func (s *Store) hintMaintenance() {
	if s.cfg.Hints != nil {
		s.cfg.Hints.Broadcast(events.Hint{Kind: events.Maintenance})
	}
}
