package calls

import (
	"testing"
	"time"

	"github.com/alpenlogic/number-five/internal/protocol"
)

func TestMissedCallOnlyForAnUnansweredLocalCallee(t *testing.T) {
	missed := make(chan [3]string, 4)
	s, err := New(Config{Directory: t.TempDir(), MaxMessageBytes: 4096, MissedCall: func(caller, callee, id, _ string) error { missed <- [3]string{caller, callee, id}; return nil }})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	rang, err := s.Create("A", protocol.Dial{DestinationVN: "B"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Leave(rang.CallID, "A"); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-missed:
		if got != [3]string{"A", "B", rang.CallID} {
			t.Fatalf("missed %v", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("an unanswered call was not reported")
	}
	answered, err := s.Create("A", protocol.Dial{DestinationVN: "B"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Answer(answered.CallID, "B"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Leave(answered.CallID, "A"); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-missed:
		t.Fatalf("an answered call was reported missed: %v", got)
	case <-time.After(200 * time.Millisecond):
	}
}
