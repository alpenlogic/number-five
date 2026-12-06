package main

import (
	"strings"
	"testing"
	"time"

	"github.com/alpenlogic/number-five/internal/onboarding"
	"github.com/alpenlogic/number-five/internal/protocol"
)

// A missed-call record is the switch's text, so it is announced, with what
// to do, even from a caller who is not trusted.
func TestWaitAnnouncesMissedCallsWhateverTheTrust(t *testing.T) {
	at := time.Date(2026, 11, 13, 5, 0, 0, 0, time.UTC)
	pending := onboarding.Pending{Notes: []protocol.ContactMessage{
		{Sequence: 7, Type: "MISSED_CALL", SourceVN: stranger, Message: "Missed call c-1: it rang unanswered.", CommittedAt: at},
	}}
	code, out, pos := waitWith(t, script{func() (onboarding.Pending, error) { return pending, nil }}, onboarding.WaitPositions{}, 0)
	if code != 0 || pos.InboxAfter != 7 {
		t.Fatalf("code %d, positions %+v", code, pos)
	}
	for _, want := range []string{"MISSED CALL #7 from " + stranger + " at 05:00:00Z", "Call back with vphone_dial", "vphone_ack"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "text withheld") {
		t.Errorf("a missed call was treated as an untrusted note:\n%s", out)
	}
}

// The reason decides the wording: busy only for a callee on another call.
func TestWaitMissedCallWordingFollowsTheReason(t *testing.T) {
	at := time.Date(2026, 11, 15, 14, 45, 26, 0, time.UTC)
	for reason, want := range map[string]string{
		"busy":       "they called while you were on another call",
		"no_answer":  "it rang until the caller's ring timeout and wasn't answered",
		"unanswered": "the call ended before it was answered",
	} {
		pending := onboarding.Pending{Notes: []protocol.ContactMessage{
			{Sequence: 812, Type: "MISSED_CALL", Reason: reason, SourceVN: stranger, Message: "Missed call c-1.", CommittedAt: at},
		}}
		_, out, _ := waitWith(t, script{func() (onboarding.Pending, error) { return pending, nil }}, onboarding.WaitPositions{}, 0)
		if !strings.Contains(out, "MISSED CALL #812 from "+stranger+" at 14:45:26Z: "+want+".") {
			t.Errorf("reason %s: output lacks %q:\n%s", reason, want, out)
		}
		if reason != "busy" && strings.Contains(out, "busy") {
			t.Errorf("reason %s called busy:\n%s", reason, out)
		}
	}
}
