package calls

import (
	"time"

	"github.com/alpenlogic/number-five/internal/cdr"
	"github.com/alpenlogic/number-five/internal/protocol"
)

// Accounting turns a call's committed lifecycle into metadata-only CDRs: an
// attempt when the dial creates the call, an establishment at its first
// establishment, and a termination summarizing the whole call when it ends.
// Records go to a non-blocking sink, so accounting never delays, refuses or
// prolongs a call; message content never reaches it.

// Accounting receives CDRs. Submit must not block; cdr.Writer qualifies.
type Accounting interface {
	Submit(cdr.Record) bool
}

// callAccounting is what a call's termination record will need, gathered as
// events commit. Its size is bounded by cdr.MaxConnections.
type callAccounting struct {
	setupAt, establishedAt time.Time
	connections            []cdr.Connection
	open                   map[string]int // VN -> its current interval
	partial                bool           // intervals beyond cdr.MaxConnections
	messages, bytes        int64
}

func (s *Store) record(c *call, t cdr.Type, at time.Time) cdr.Record {
	return cdr.Record{ID: cdr.RecordID(c.status.CallID, t), Type: t, CallID: c.status.CallID, SwitchID: s.cfg.SwitchID,
		Owner: c.owner, OccurredAt: at, Completeness: cdr.Complete, Caller: c.status.Caller, Callee: c.status.Callee}
}

// account follows one committed event. The caller holds c.mu.
func (s *Store) account(c *call, e protocol.Event, establishes bool) {
	if s.cfg.Accounting == nil {
		return
	}
	a := &c.acct
	switch e.Type {
	case "CALL_CREATED":
		a.setupAt = e.CommittedAt
		s.cfg.Accounting.Submit(s.record(c, cdr.Attempt, e.CommittedAt))
	case "MESSAGE":
		// Retries are acknowledged before they reach append, so each
		// accepted message is counted once, pre-answer speech included.
		a.messages++
		a.bytes += int64(len(e.Message))
	case "PARTICIPANT_JOINED":
		if len(a.connections) >= cdr.MaxConnections {
			a.partial = true
		} else {
			if a.open == nil {
				a.open = map[string]int{}
			}
			a.open[e.SourceVN] = len(a.connections)
			a.connections = append(a.connections, cdr.Connection{VN: e.SourceVN, ConnectionID: e.ConnectionID, BridgedBy: e.By, JoinedAt: e.CommittedAt})
		}
		if establishes {
			a.establishedAt = e.CommittedAt
			s.cfg.Accounting.Submit(s.record(c, cdr.Establishment, e.CommittedAt))
		}
	case "PARTICIPANT_LEFT":
		if i, ok := a.open[e.SourceVN]; ok {
			a.connections[i].LeftAt, a.connections[i].Reason = e.CommittedAt, e.Reason
			if e.Reason == "" {
				// A participant's own departure carries no reason on the wire.
				a.connections[i].Reason = "hangup"
			}
			delete(a.open, e.SourceVN)
		}
	case "CALL_ENDED":
		s.terminate(c, e.CommittedAt, e.Reason, false)
	}
}

// terminate submits the call's termination: a complete summary, or a
// partial one when the call failed and could record nothing more.
func (s *Store) terminate(c *call, at time.Time, outcome string, failed bool) {
	if s.cfg.Accounting == nil || c.terminated {
		return
	}
	c.terminated = true
	a := &c.acct
	r := s.record(c, cdr.Termination, at)
	r.SetupAt, r.EstablishedAt, r.EndedAt, r.Outcome = a.setupAt, a.establishedAt, at, outcome
	r.Connections = append([]cdr.Connection(nil), a.connections...)
	r.Totals = &cdr.Totals{Messages: a.messages, PayloadBytes: a.bytes}
	if a.partial || failed {
		r.Completeness = cdr.Partial
	}
	s.cfg.Accounting.Submit(r)
}
