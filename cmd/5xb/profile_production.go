//go:build production

package main

import (
	"github.com/alpenlogic/number-five/internal/transport/rest"
	"io"
)

func traceOutput(bool) io.Writer { return nil }
func openContactInbox(switchConfig, io.Writer) (rest.ContactInbox, func() error, error) {
	return nil, func() error { return nil }, nil
}
func openRequestJournal(string) (io.Writer, func() error, error) {
	return nil, func() error { return nil }, nil
}
