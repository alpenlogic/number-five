//go:build production && privateaudit

package main

import (
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/alpenlogic/number-five/internal/calls"
	"github.com/alpenlogic/number-five/internal/privateaudit"
)

// openAudit starts the configured private audit. This build contains
// call-content recording, so it refuses a public network even with audit
// off: a public switch runs only builds without the recorder.
func openAudit(cfg auditConfig, networkType string) (calls.AuditRecorder, func(), error) {
	if networkType != "private" {
		return nil, nil, errors.New("this build contains private-switch audit and runs only with networkType private; a public switch needs the production build without the privateaudit tag")
	}
	switch cfg.Mode {
	case "", "off":
		if cfg.Directory != "" || cfg.RecipientCertificate != "" {
			return nil, nil, errors.New("audit is off: remove audit.directory and audit.recipientCertificate, or set audit.mode")
		}
		fmt.Fprintln(os.Stderr, "5xb: private audit is off")
		return nil, func() {}, nil
	}
	var recipient []byte
	if cfg.RecipientCertificate != "" {
		info, err := os.Stat(cfg.RecipientCertificate)
		if err != nil {
			return nil, nil, fmt.Errorf("cannot read audit.recipientCertificate: %w", err)
		}
		if info.Size() > 64<<10 {
			return nil, nil, errors.New("audit.recipientCertificate is too large to be a certificate or public key")
		}
		if recipient, err = os.ReadFile(cfg.RecipientCertificate); err != nil {
			return nil, nil, fmt.Errorf("cannot read audit.recipientCertificate: %w", err)
		}
	}
	sink, err := privateaudit.Open(privateaudit.Config{Mode: cfg.Mode, Directory: cfg.Directory, Recipient: recipient, Log: os.Stderr})
	if err != nil {
		return nil, nil, err
	}
	fmt.Fprintf(os.Stderr, "5xb: private audit is %s, writing local files in %s\n", cfg.Mode, cfg.Directory)
	return sink, func() {
		if err := sink.Close(10 * time.Second); err != nil {
			fmt.Fprintln(os.Stderr, "5xb:", err)
		}
	}, nil
}
