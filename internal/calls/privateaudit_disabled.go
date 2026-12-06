//go:build !(production && privateaudit)

package calls

import "github.com/alpenlogic/number-five/internal/protocol"

// PrivateAudit is a compile-time property: this build has no audit hand-off,
// and New refuses a configured recorder.
const PrivateAudit = false

func (*Store) auditEvent(protocol.Event, []byte) {}
func (*Store) auditAdmits() error                { return nil }
