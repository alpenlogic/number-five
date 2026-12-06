//go:build production && privateaudit

package calls

import "github.com/alpenlogic/number-five/internal/protocol"

// PrivateAudit is a compile-time property: this build can hand committed
// events to a private-switch audit recorder.
const PrivateAudit = true

func (s *Store) auditEvent(e protocol.Event, line []byte) {
	if s.cfg.Audit != nil {
		s.cfg.Audit.Record(AuditRecord{CallID: e.CallID, Sequence: e.Sequence, Type: e.Type, Line: line})
	}
}

// auditAdmits reports whether enabled audit can take a new call. The caller
// holds s.mu.
func (s *Store) auditAdmits() error {
	if s.cfg.Audit != nil {
		return s.cfg.Audit.Admit()
	}
	return nil
}
