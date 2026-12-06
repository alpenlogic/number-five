package main

import "testing"

func TestReviewFailedResumeStillRefusesOtherTools(t *testing.T) {
	fails := true
	cs, _ := bindServer(t, &fails)
	if ok, _ := call(t, cs, "vphone_resume", hostMeta(threadA)); ok {
		t.Fatal("fixture resume unexpectedly succeeded")
	}
	if ok, text := call(t, cs, "vphone_note", hostMeta(threadA)); ok {
		t.Fatalf("a failed initial resume allowed another tool: %q", text)
	}
}
