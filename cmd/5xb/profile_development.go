//go:build !production

package main

import (
	"github.com/alpenlogic/number-five/internal/auditlog"
	"github.com/alpenlogic/number-five/internal/inbox"
	"github.com/alpenlogic/number-five/internal/transport/rest"
	"io"
	"os"
	"path/filepath"
)

func traceOutput(verbose bool) io.Writer {
	if verbose {
		return os.Stdout
	}
	return nil
}
func openContactInbox(cfg switchConfig, output io.Writer) (rest.ContactInbox, func() error, error) {
	store, err := inbox.New(inbox.Config{Directory: cfg.LogDirectory, MaxMessageBytes: cfg.MaxMessageBytes, Output: output})
	if err != nil {
		return nil, nil, err
	}
	return store, store.Close, nil
}
func openRequestJournal(dir string) (io.Writer, func() error, error) {
	log, err := auditlog.Open(filepath.Join(dir, "http-requests.jsonl"))
	if err != nil {
		return nil, nil, err
	}
	return log, log.Close, nil
}
