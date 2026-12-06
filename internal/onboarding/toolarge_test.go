package onboarding

import (
	"errors"
	"strings"
	"testing"
)

func TestTooLargeExplainsItsScope(t *testing.T) {
	msg := (&TooLarge{Scope: "message", Size: 30000, Limit: 26214}).Error()
	event := (&TooLarge{Scope: "event", Size: 1461, Limit: 1024}).Error()
	if !strings.Contains(msg, "message is 30000 bytes as stored") || !strings.Contains(msg, "26214") {
		t.Fatalf("message scope: %s", msg)
	}
	if !strings.Contains(event, "whole event") || !strings.Contains(event, "1461") || !strings.Contains(event, "replay window of 1024") || strings.Contains(event, "message is") {
		t.Fatalf("event scope: %s", event)
	}
	if !errors.Is(&TooLarge{}, ErrTooLarge) {
		t.Fatal("TooLarge is not ErrTooLarge")
	}
}

func TestBusyErrorsAreTyped(t *testing.T) {
	if !strings.Contains(ErrBusy.Error(), "busy") || !strings.Contains(ErrCallLimit.Error(), "hang up") {
		t.Fatal("busy messages do not explain themselves")
	}
}
