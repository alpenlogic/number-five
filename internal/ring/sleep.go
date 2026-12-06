package ring

import (
	"context"
	"time"
)

// SleepWatch notices a possible sleep without an OS subscription: the wall
// clock keeps running while the machine sleeps, but on macOS and Linux the
// monotonic clock does not, so a wall gap well beyond the monotonic one
// suggests the machine slept. A manual wall-clock change looks the same, so
// a detection is "a possible sleep or clock change", never an asserted
// sleep. Where the monotonic clock runs through sleep, nothing is detected.
type SleepWatch struct {
	// Every is how often the clocks are compared (default 5 seconds).
	Every time.Duration
	// Gap is how far the wall clock must outrun the monotonic one to count
	// (default 20 seconds).
	Gap time.Duration
	// OnSleep receives the last wall time before the gap and the first
	// after it.
	OnSleep func(from, to time.Time)

	// Clocks, replaced in tests: wall time without its monotonic reading,
	// and monotonic time since the watch started.
	wall func() time.Time
	mono func() time.Duration
}

// Run compares the clocks until ctx ends.
func (w *SleepWatch) Run(ctx context.Context) {
	every, gap := w.Every, w.Gap
	if every <= 0 {
		every = 5 * time.Second
	}
	if gap <= 0 {
		gap = 20 * time.Second
	}
	start := time.Now()
	wall, mono := w.wall, w.mono
	if wall == nil {
		wall = func() time.Time { return time.Now().Round(0) }
	}
	if mono == nil {
		mono = func() time.Duration { return time.Since(start) }
	}
	lastWall, lastMono := wall(), mono()
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		nowWall, nowMono := wall(), mono()
		if nowWall.Sub(lastWall)-(nowMono-lastMono) > gap && w.OnSleep != nil {
			w.OnSleep(lastWall, nowWall)
		}
		lastWall, lastMono = nowWall, nowMono
	}
}
