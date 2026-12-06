package calls

import (
	"errors"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/alpenlogic/number-five/internal/protocol"
)

type testRecorder struct {
	mu      sync.Mutex
	records []AuditRecord
	refuse  atomic.Bool
}

func (r *testRecorder) Record(a AuditRecord) {
	r.mu.Lock()
	defer r.mu.Unlock()
	a.Line = append([]byte(nil), a.Line...)
	r.records = append(r.records, a)
}

func (r *testRecorder) Admit() error {
	if r.refuse.Load() {
		return ErrAuditUnavailable
	}
	return nil
}

func TestAuditRecorderIsOnlyAcceptedByThePrivateAuditBuild(t *testing.T) {
	r := &testRecorder{}
	s, err := New(Config{Directory: t.TempDir(), MaxMessageBytes: 4096, Audit: r})
	if !PrivateAudit {
		// Injecting a recorder cannot turn recording on in any other build.
		if err == nil {
			s.Close()
			t.Fatal("a build without private audit accepted a recorder")
		}
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	id := connectPair(t, s, "A", "B")
	if _, err := say(s, id, "A", "m1", "audited"); err != nil {
		t.Fatal(err)
	}
	// While audit cannot write, new dials and invitations are refused, and
	// the call in progress continues.
	r.refuse.Store(true)
	if _, err := s.Create("C", protocol.Dial{DestinationVN: "D"}); !errors.Is(err, ErrAuditUnavailable) {
		t.Fatalf("dial while audit fails: %v", err)
	}
	if _, err := s.Invite(id, "A", protocol.Invite{DestinationVN: "C", InvitationID: "i1"}, ""); !errors.Is(err, ErrAuditUnavailable) {
		t.Fatalf("invitation while audit fails: %v", err)
	}
	if _, err := say(s, id, "B", "m2", "still talking"); err != nil {
		t.Fatalf("message while audit fails: %v", err)
	}
	if _, err := s.Leave(id, "A"); err != nil {
		t.Fatal(err)
	}
	r.refuse.Store(false)
	if _, err := s.Create("C", protocol.Dial{DestinationVN: "D"}); err != nil {
		t.Fatalf("dial after recovery: %v", err)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	var seq uint64
	var types []string
	for _, a := range r.records {
		if a.CallID != id {
			continue
		}
		seq++
		if a.Sequence != seq || len(a.Line) == 0 || a.Line[len(a.Line)-1] != '\n' {
			t.Fatalf("record %d: %+v", seq, a)
		}
		types = append(types, a.Type)
	}
	if len(types) == 0 || types[len(types)-1] != "CALL_ENDED" {
		t.Fatalf("recorded %v", types)
	}
}
