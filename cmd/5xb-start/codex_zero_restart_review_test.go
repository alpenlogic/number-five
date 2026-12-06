package main

import (
	"testing"
	"time"
)

func TestCodexConfiguredZeroMaintenanceExitRestarts(t *testing.T) {
	// §7 permits zero as the maintenance restart exit (and makes it the
	// default). An operator stop is separately identified by stopping.
	if !restartAgain(0, time.Second, false, 0) {
		t.Fatal("configured maintenance exit 0 must restart when no operator stop was requested")
	}
	if restartAgain(0, time.Second, true, 0) {
		t.Fatal("an operator stop must remain stopped even when maintenance also uses exit 0")
	}
}
