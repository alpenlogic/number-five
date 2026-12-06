package calls

import (
	"reflect"
	"sync"
	"testing"

	"github.com/alpenlogic/number-five/internal/events"
	"github.com/alpenlogic/number-five/internal/protocol"
)

type hintLog struct {
	mu  sync.Mutex
	got []string
}

func (l *hintLog) Publish(vn string, h events.Hint) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.got = append(l.got, vn+" "+h.Kind+" "+h.InvitationID)
}
func (l *hintLog) Broadcast(h events.Hint) { l.Publish("*", h) }
func (l *hintLog) take() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := l.got
	l.got = nil
	return out
}

func TestHintsReachTheRightNumbers(t *testing.T) {
	log := &hintLog{}
	s, err := New(Config{Directory: t.TempDir(), MaxMessageBytes: 4096, Hints: log})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	st, err := s.Create("A", protocol.Dial{DestinationVN: "B", RunID: "hints"})
	if err != nil {
		t.Fatal(err)
	}
	// Events committed before the call is published hint nobody.
	if got := log.take(); !reflect.DeepEqual(got, []string{"B invitation "}) {
		t.Fatalf("dial: %v", got)
	}
	if _, err := s.Answer(st.CallID, "B"); err != nil {
		t.Fatal(err)
	}
	log.take()
	if _, err := say(s, st.CallID, "A", "m1", "hello"); err != nil {
		t.Fatal(err)
	}
	if got := log.take(); !reflect.DeepEqual(got, []string{"B call "}) {
		t.Fatalf("a member's own message hinted it: %v", got)
	}
	if _, err := invite(s, st.CallID, "A", "C", "inv-c", ""); err != nil {
		t.Fatal(err)
	}
	got := log.take()
	if len(got) != 3 || got[2] != "C invitation inv-c" {
		t.Fatalf("bridge invitation: %v", got)
	}
	if _, err := s.Leave(st.CallID, "B"); err != nil {
		t.Fatal(err)
	}
	got = log.take()
	hinted := map[string]bool{}
	for _, g := range got {
		hinted[g] = true
	}
	if !hinted["B call "] || !hinted["A call "] {
		t.Fatalf("departure hints %v", got)
	}
	if _, err := s.Announce(3600e9, 60e9, ""); err != nil {
		t.Fatal(err)
	}
	got = log.take()
	if got[len(got)-1] != "* maintenance " {
		t.Fatalf("maintenance: %v", got)
	}
}
