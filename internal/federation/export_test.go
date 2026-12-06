package federation

import "time"

// WithClock gives a trunk a test clock.
func WithClock(o Options, now func() time.Time) Options {
	o.now = now
	return o
}
