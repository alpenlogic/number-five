//go:build !production

package calls

import (
	"testing"
	"time"

	"github.com/alpenlogic/number-five/internal/protocol"
)

func TestReviewJournalFailureCancelsRingTimer(t *testing.T) {
	var timer *time.Timer
	s, err := New(Config{Directory: t.TempDir(), MaxMessageBytes: 4096, AfterFunc: func(d time.Duration, f func()) *time.Timer { timer = time.AfterFunc(d, f); return timer }})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	st, err := s.Create("A", protocol.Dial{DestinationVN: "B"})
	if err != nil {
		t.Fatal(err)
	}
	c, err := s.lookup(st.CallID, "A")
	if err != nil {
		t.Fatal(err)
	}
	err = c.journal.close()
	c.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Speak(st.CallID, "A", protocol.Message{MessageID: "fail", Message: "before answer"}); err == nil {
		t.Fatal("closed journal did not fail")
	}
	if timer.Stop() {
		t.Fatal("failed live call left its ring timer and captured call live")
	}
}
