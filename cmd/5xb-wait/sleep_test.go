package main

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/alpenlogic/number-five/internal/onboarding"
	"github.com/alpenlogic/number-five/internal/protocol"
)

// A possible sleep with nothing new keeps waiting silently: an exit there
// would only cost the chat a turn and a re-arm (owner, 2026-11-18).
func TestAPossibleSleepWithNothingNewKeepsWaiting(t *testing.T) {
	from := time.Date(2026, 11, 14, 2, 10, 0, 0, time.UTC)
	s := &slept{}
	pokes := 0
	s.poke = func() { pokes++ }
	s.add(from, from.Add(90*time.Minute))
	s.add(from.Add(time.Hour), from.Add(100*time.Minute)) // merged: earliest start, latest end
	if pokes != 2 {
		t.Fatalf("pokes %d", pokes)
	}
	var out strings.Builder
	src := script{quiet, quiet}
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	code := wait(ctx, &src, onboarding.WaitPositions{}, waitConfig{every: time.Millisecond, retry: time.Millisecond, trusted: map[string]bool{}, slept: s,
		save: func(onboarding.WaitPositions) error { return nil }}, &out)
	if code != exitTimeout || out.Len() != 0 || len(src) != 0 {
		t.Fatalf("code %d, %d reads left\n%s", code, len(src), out.String())
	}
	// Taken by the quiet read, so a later arrival is not prefixed with it.
	if s.take() != "" {
		t.Fatal("the quiet sleep is still pending")
	}
}

func TestASleepNoticeLeadsWhatArrived(t *testing.T) {
	s := &slept{}
	s.add(time.Now().Add(-time.Hour), time.Now())
	note := func() (onboarding.Pending, error) {
		return onboarding.Pending{Notes: []protocol.ContactMessage{{Sequence: 1, SourceVN: peer, Message: "while you slept"}}}, nil
	}
	var out strings.Builder
	src := script{note}
	code := wait(context.Background(), &src, onboarding.WaitPositions{}, waitConfig{every: time.Millisecond, retry: time.Millisecond, trusted: map[string]bool{peer: true}, slept: s,
		save: func(onboarding.WaitPositions) error { return nil }}, &out)
	text := out.String()
	if code != 0 || !strings.HasPrefix(text, "5xb-wait: possible sleep") || !strings.Contains(text, "while you slept") || strings.Contains(text, "Nothing new arrived") {
		t.Fatalf("code %d\n%s", code, text)
	}
}
