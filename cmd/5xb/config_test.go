package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alpenlogic/number-five/internal/config"
)

// Numbers come only from the registry: no build accepts fixed ones.
func TestFixedNumbersCannotBeConfigured(t *testing.T) {
	path := filepath.Join(t.TempDir(), "c.json")
	if err := os.WriteFile(path, []byte(`{"credentialEnvs":{"d7q2m9x4d1f8a:00000000-0000-4000-8000-000000000001":"TOKEN"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	var c switchConfig
	if err := config.Read(path, &c); err == nil || !strings.Contains(err.Error(), "credentialEnvs") {
		t.Fatalf("credentialEnvs: %v", err)
	}
}
