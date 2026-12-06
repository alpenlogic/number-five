//go:build production

package rest

import "time"

// Experimental per-request journals are excluded, even when a caller injects
// a writer. Production observability uses lifecycle/CDR metadata and metrics.
func (*Server) writeAudit(*RequestRecord, time.Time, *statusWriter) {}
