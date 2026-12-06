//go:build !production

package calls

import (
	"slices"
	"testing"
)

// Cross-check the production test source against actual development evidence,
// so renamed/missing observer transitions cannot silently weaken assertions.
func TestLifecycleCaptureMatchesDevelopmentDepartureJournal(t *testing.T) {
	for _, scenario := range []string{"bridge-and-hangup", "lease-expiry"} {
		t.Run(scenario, func(t *testing.T) {
			s, clock := leaseStore(t)
			id := connectPair(t, s, "A", "B")
			if scenario == "bridge-and-hangup" {
				bridge(t, s, id, "A", "C", "cross-check", "")
				if _, err := s.Leave(id, "C"); err != nil {
					t.Fatal(err)
				}
				if _, err := s.Leave(id, "A"); err != nil {
					t.Fatal(err)
				}
			} else {
				clock.Advance(testLease)
				s.sweep(clock.Now())
			}
			var captured []string
			for _, e := range capturedDepartures(t, s, id) {
				captured = append(captured, e.Type+" "+e.SourceVN+" "+e.Reason)
			}
			journal := eventsOf(t, s, id)
			if len(journal) == 0 || !slices.Equal(captured, journal) {
				t.Fatalf("observer %v; journal %v", captured, journal)
			}
		})
	}
}
