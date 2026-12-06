package calls

import "errors"

// Private-switch audit (§9): a private production administrator may keep
// every committed call event in local files, plaintext or encrypted. The
// engine only hands committed events to the configured recorder and asks it
// before admitting a new call; writing, encryption and failure handling
// belong to the recorder. Only the production build with the privateaudit
// tag compiles the hand-off in. Every other build refuses a recorder, so
// injecting one cannot turn recording on.

// ErrAuditUnavailable refuses a new dial or bridge invitation while enabled
// private audit cannot write. Calls already in progress continue.
var ErrAuditUnavailable = errors.New("audit_unavailable")

// AuditRecord is one committed event: its encoded line exactly as the call
// window holds it, with the metadata the recorder needs to report gaps and
// retire the call without decoding it. Line is only valid during Record.
type AuditRecord struct {
	CallID   string
	Sequence uint64
	Type     string
	Line     []byte
}

// AuditRecorder receives committed events. Both methods run under engine
// locks: they must never block on encryption, the filesystem or logging,
// and never call the store.
type AuditRecorder interface {
	// Record queues a copy of the record, or counts it as a gap.
	Record(AuditRecord)
	// Admit reports ErrAuditUnavailable while audit cannot write.
	Admit() error
}
