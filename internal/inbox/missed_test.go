package inbox

import (
	"testing"
	"time"

	"github.com/alpenlogic/number-five/internal/protocol"
)

func TestMissedCallRecordIsTypedIdempotentAndSurvivesReopen(t *testing.T) {
	dir := t.TempDir()
	s, err := New(Config{Directory: dir, MaxMessageBytes: 4096})
	if err != nil {
		t.Fatal(err)
	}
	// A sender's own note with the same ID neither blocks nor replaces it.
	if _, err := s.Post("caller", protocol.ContactRequest{DestinationVN: "callee", MessageID: "missed-call:c1", Message: "fake"}); err != nil {
		t.Fatal(err)
	}
	m, err := s.PostMissedCall("caller", "callee", "c1", "hangup")
	if err != nil {
		t.Fatal(err)
	}
	if m.Type != MissedCall || m.Reason != "unanswered" || m.SourceVN != "caller" || m.DestinationVN != "callee" || m.Sequence != 2 {
		t.Fatalf("record %+v", m)
	}
	again, err := s.PostMissedCall("caller", "callee", "c1", "hangup")
	if err != nil || again.Sequence != m.Sequence {
		t.Fatalf("repeat: %+v %v", again, err)
	}
	s.Close()
	s, err = New(Config{Directory: dir, MaxMessageBytes: 4096})
	if err != nil {
		t.Fatalf("reopen with a missed-call record: %v", err)
	}
	defer s.Close()
	list, err := s.List("callee", 0)
	if err != nil || len(list.Messages) != 2 || list.Messages[1].Type != MissedCall {
		t.Fatalf("list %+v %v", list, err)
	}
}

func TestBusyRecordOncePerPairWithinTheCooldown(t *testing.T) {
	s, err := New(Config{Directory: t.TempDir(), MaxMessageBytes: 4096})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	m, attempt, err := s.PostBusyCall("caller", "callee")
	if err != nil || attempt == "" || m.Type != MissedCall || m.Reason != "busy" || m.MessageID != "missed-call:"+attempt || m.Sequence != 1 {
		t.Fatalf("first busy %+v %q %v", m, attempt, err)
	}
	// A redial inside the cooldown writes nothing and names the same record.
	again, same, err := s.PostBusyCall("caller", "callee")
	if err != nil || same != attempt || again.Sequence != 0 {
		t.Fatalf("redial %+v %q %v", again, same, err)
	}
	// Another caller, or the same caller to another callee, gets its own.
	other, otherAttempt, err := s.PostBusyCall("someone", "callee")
	if err != nil || otherAttempt == attempt || other.Sequence != 2 {
		t.Fatalf("other caller %+v %q %v", other, otherAttempt, err)
	}
	// After the cooldown a new record is written.
	s.busyMu.Lock()
	s.busy[[2]string{"caller", "callee"}] = busyRecord{attempt: attempt, at: time.Now().Add(-BusyCooldown)}
	s.busyMu.Unlock()
	later, laterAttempt, err := s.PostBusyCall("caller", "callee")
	if err != nil || laterAttempt == attempt || later.Sequence != 3 {
		t.Fatalf("after cooldown %+v %q %v", later, laterAttempt, err)
	}
}

func TestMissedCallReasonNoAnswer(t *testing.T) {
	s, err := New(Config{Directory: t.TempDir(), MaxMessageBytes: 4096})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	m, err := s.PostMissedCall("caller", "callee", "c2", "no_answer")
	if err != nil || m.Reason != "no_answer" {
		t.Fatalf("%+v %v", m, err)
	}
}
