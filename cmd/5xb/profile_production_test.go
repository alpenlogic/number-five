//go:build production

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestProductionStartupCannotEnableDevelopmentContentStores(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "not-created")
	if traceOutput(true) != nil || traceOutput(false) != nil {
		t.Fatal("verbose flag enabled a production payload writer")
	}
	inbox, closeInbox, err := openContactInbox(switchConfig{LogDirectory: dir, MaxMessageBytes: 4096}, &bytes.Buffer{})
	if err != nil || inbox != nil {
		t.Fatalf("production plaintext inbox: %v, %v", inbox, err)
	}
	if err := closeInbox(); err != nil {
		t.Fatal(err)
	}
	journal, closeJournal, err := openRequestJournal(dir)
	if err != nil || journal != nil {
		t.Fatalf("production experimental request journal: %v, %v", journal, err)
	}
	if err := closeJournal(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("production created development storage: %v", err)
	}
}
