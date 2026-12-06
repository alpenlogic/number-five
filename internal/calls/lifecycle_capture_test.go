package calls

import (
	"sync"
	"testing"

	"github.com/alpenlogic/number-five/internal/protocol"
)

// Production protocol assertions use the existing payload-free lifecycle hook,
// never a test-only payload recorder or an archive that production lacks.
type testLifecycleCapture struct {
	mu      sync.Mutex
	records []LifecycleRecord
}

var testLifecycleCaptures sync.Map

func observedTestStore(t *testing.T, cfg Config) (*Store, error) {
	t.Helper()
	capture := &testLifecycleCapture{}
	previous := cfg.ObserveLifecycle
	cfg.ObserveLifecycle = func(r LifecycleRecord) {
		capture.mu.Lock()
		capture.records = append(capture.records, r)
		capture.mu.Unlock()
		if previous != nil {
			previous(r)
		}
	}
	s, err := New(cfg)
	if err != nil {
		return nil, err
	}
	testLifecycleCaptures.Store(s, capture)
	// Each fixture registers Store.Close after this, so Close runs first.
	t.Cleanup(func() { testLifecycleCaptures.Delete(s) })
	return s, nil
}

func capturedDepartures(t *testing.T, s *Store, id string) []protocol.Event {
	t.Helper()
	value, ok := testLifecycleCaptures.Load(s)
	if !ok {
		t.Fatal("production fixture did not install lifecycle capture")
	}
	capture := value.(*testLifecycleCapture)
	capture.mu.Lock()
	defer capture.mu.Unlock()
	var out []protocol.Event
	for _, r := range capture.records {
		if r.CallID != id {
			continue
		}
		var kind string
		switch r.Action {
		case "call.disconnected":
			kind = "PARTICIPANT_LEFT"
		case "call.ended":
			kind = "CALL_ENDED"
		default:
			continue
		}
		out = append(out, protocol.Event{Type: kind, CallID: r.CallID, Sequence: r.Sequence, SourceVN: r.VN, Reason: r.Reason})
	}
	return out
}
