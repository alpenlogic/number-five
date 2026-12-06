package calls

import (
	"github.com/alpenlogic/number-five/internal/protocol"
	"testing"
)

func TestLifecycleReportsShutdownAndNothingOnRestart(t *testing.T) {
	var observed []LifecycleRecord
	cfg := Config{Directory: t.TempDir(), MaxMessageBytes: 4096, ObserveLifecycle: func(e LifecycleRecord) { observed = append(observed, e) }}
	s, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	call, err := s.Create("A", protocol.Dial{DestinationVN: "B"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Answer(call.CallID, "B"); err != nil {
		t.Fatal(err)
	}
	// Simulate abrupt process exit: close the file without logical departures.
	if err = s.calls[call.CallID].journal.close(); err != nil {
		t.Fatal(err)
	}
	observed = nil
	recovered, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer recovered.Close()
	// Nothing is restored, so a restart reports nothing for the lost call.
	if len(observed) != 0 {
		t.Fatal("restart replayed or closed calls from old journals", observed)
	}
	if _, err = recovered.Create("A", protocol.Dial{DestinationVN: "B"}); err != nil {
		t.Fatal(err)
	}
	observed = nil
	if err = recovered.Close(); err != nil {
		t.Fatal(err)
	}
	if len(observed) != 2 || observed[0].Action != "call.disconnected" || observed[1].Action != "call.ended" {
		t.Fatal("shutdown lifecycle missing")
	}
	for _, e := range observed {
		if e.Reason != "server_shutdown" {
			t.Fatal("missing shutdown reason")
		}
	}
}
