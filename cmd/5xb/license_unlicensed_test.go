//go:build !distributed

package main

import (
	"io"
	"strings"
	"testing"
	"time"
)

func TestADeveloperBuildRunsUnlicensed(t *testing.T) {
	if l, err := licensed(io.Discard, false, "/nonexistent/license.json", "private", time.Now()); l != nil || err != nil {
		t.Fatalf("%+v, %v", l, err)
	}
	if _, err := licensed(io.Discard, true, "/nonexistent/license.json", "private", time.Now()); err == nil || !strings.Contains(err.Error(), "needs a distributed build") {
		t.Fatalf("a developer build accepted requireLicense: %v", err)
	}
}
