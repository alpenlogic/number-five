//go:build !(production && privateaudit)

package main

import (
	"errors"

	"github.com/alpenlogic/number-five/internal/calls"
)

// openAudit refuses audit in a build without it: the public production
// build never contains a call-content recorder, and developer builds keep
// their disclosed development journals instead.
func openAudit(cfg auditConfig, _ string) (calls.AuditRecorder, func(), error) {
	if cfg.enabled() || cfg.Directory != "" || cfg.RecipientCertificate != "" {
		return nil, nil, errors.New("this build has no private audit: audit needs the production build with the privateaudit tag (make private-audit)")
	}
	return nil, func() {}, nil
}
