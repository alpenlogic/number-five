package service

import (
	"os"
	"time"
)

// Maintainer is the part of the call store the supervisor drives.
type Maintainer interface {
	// Drain begins an irreversible shutdown within the period.
	Drain(within time.Duration) error
	// CommitRestart reports, and commits atomically with any change to the
	// warning, that the switch must stop now.
	CommitRestart() bool
	EndAll(reason string) error
}

// Supervise decides when the switch stops, and returns a channel that then
// delivers why: true for an announced restart, false for a shutdown signal.
// A signal's drain also ends through the restart deadline, but it is a stop
// the operator asked for, so it reports false. When an announced restart's time comes it ends the remaining calls
// with drain_deadline. A shutdown signal with drain > 0 starts an
// irreversible drain: new calls are refused, participants are warned, and
// the switch stops once no call remains or the drain ends. A second signal,
// or any signal with no drain, stops at once.
//
// Stopping is not restarting: the process exits, and a supervisor such as a
// container restart policy or a service manager starts it again. Calls are
// never restored; participants redial into new calls.
func Supervise(store Maintainer, signals <-chan os.Signal, drain time.Duration, logf func(format string, args ...any)) <-chan bool {
	done := make(chan bool, 1)
	go func() {
		draining := false
		defer close(done)
		tick := time.NewTicker(time.Second)
		defer tick.Stop()
		for {
			select {
			case <-signals:
				if drain <= 0 || draining {
					logf("5xb: stopping now")
					return
				}
				draining = true
				if err := store.Drain(drain); err != nil {
					logf("5xb: could not start the drain: %v; stopping now", err)
					return
				}
				logf("5xb: draining for up to %v; new calls are refused, a second signal stops at once", drain)
			case <-tick.C:
				if store.CommitRestart() {
					if err := store.EndAll("drain_deadline"); err != nil {
						logf("5xb: ending calls at the restart: %v", err)
					}
					logf("5xb: stopping for the restart")
					done <- !draining
					return
				}
			}
		}
	}()
	return done
}
