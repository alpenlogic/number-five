package mcpserver

import (
	"context"
	"errors"
	"io"
	"time"

	"github.com/alpenlogic/number-five/internal/onboarding"
	"github.com/alpenlogic/number-five/internal/ring"
)

// Ring transports (§11, "Transport choice").
const (
	RingPoll   = "poll"
	RingStream = "stream"
	RingAuto   = "auto"
)

// streamGuardEvery is how often an open stream rechecks the assignment guard.
const streamGuardEvery = 2 * time.Second

func (r *Ringer) report(line string) {
	if r.Report != nil {
		r.Report(line)
	}
}

// stream follows the switch event stream. A hint, a connect's first dial
// tone or a resync starts one guarded round with no wait, exactly the read
// a poll makes; the dial tone itself reads nothing. In auto mode a switch
// that confirms the stream absent or incomplete is polled instead; in
// stream mode it is reported and nothing polls. Errors never select polling.
func (g *ringRounds) stream(ctx context.Context) error {
	caps, err := g.discover(ctx)
	if err != nil || caps == nil {
		return nil // fenced or ctx ended
	}
	if why := streamGap(caps.Events); why != "" {
		if g.r.Transport == RingAuto {
			g.r.report(why + "; polling")
			return g.poll(ctx)
		}
		g.r.report(why + "; stream mode does not poll, so nothing rings")
		<-ctx.Done()
		return nil
	}
	// An open stream does not renew the participant lease (§7): while on a
	// call, a round's call reads do, at least every third of the lease.
	lease := time.Duration(caps.ParticipantLeaseMs) * time.Millisecond
	if lease <= 0 {
		lease = 10 * time.Minute
	}
	kick := make(chan struct{}, 1)
	poke := func() {
		select {
		case kick <- struct{}{}:
		default:
		}
	}
	rcv := &ring.Receiver{
		// The guard is checked before every open and reopen.
		Open: func(ctx context.Context) (io.ReadCloser, error) {
			ok, stop := g.r.admit()
			if stop {
				return nil, ErrFenced
			}
			if !ok {
				return nil, errNotAdmitted
			}
			return g.endpoint.OpenEvents(ctx)
		},
		Stop: func(err error) bool {
			return errors.Is(err, ErrFenced) || errors.Is(err, onboarding.ErrStreamRefused) || errors.Is(err, onboarding.ErrEventsUnsupported)
		},
		Connected: poke,
		OnHint:    func(ring.Hint) { poke() },
	}
	if caps.Events.DialToneMs > 0 {
		rcv.Window = 3 * time.Duration(caps.Events.DialToneMs) * time.Millisecond
	}
	g.sleepMu.Lock()
	g.reconnect = rcv.Reconnect
	g.sleepMu.Unlock()
	defer func() {
		g.sleepMu.Lock()
		g.reconnect = nil
		g.sleepMu.Unlock()
	}()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- rcv.Run(ctx) }()
	g.r.report("ringing from the switch event stream")
	renew := time.NewTicker(lease / 3)
	defer renew.Stop()
	// A healthy idle stream reads nothing, so the guard is also rechecked
	// on a timer: fencing closes the stream rather than waiting for a hint.
	guard := time.NewTicker(streamGuardEvery)
	defer guard.Stop()
	var retry <-chan time.Time
	for {
		select {
		case <-ctx.Done():
			return nil
		case err := <-done:
			if err != nil && !errors.Is(err, ErrFenced) {
				g.r.report("event stream stopped: " + err.Error() + "; nothing rings until restart")
			}
			return nil
		case <-guard.C:
			if _, stop := g.r.admit(); stop {
				return nil
			}
			continue
		case <-kick:
		case <-retry:
		case <-renew.C:
			if len(g.r.joinedCalls()) == 0 {
				continue
			}
		}
		retry = nil
		stop, err := g.round(ctx, 0)
		if stop {
			return nil
		}
		if err != nil && ctx.Err() == nil {
			// The hint is spent: read again later rather than wait for the
			// next one, which may never come.
			retry = time.After(15 * time.Second)
		}
	}
}

// discover reads the switch's capabilities, retrying failures: a failed
// discovery is not evidence that the stream is absent. It returns nil when
// the guard fences or ctx ends.
func (g *ringRounds) discover(ctx context.Context) (*onboarding.Capabilities, error) {
	reported := false
	for {
		ok, stop := g.r.admit()
		if stop {
			return nil, nil
		}
		if ok {
			c, err := g.endpoint.Discover(ctx)
			if err == nil {
				return &c, nil
			}
			if !reported && ctx.Err() == nil {
				g.r.report("switch discovery failed; retrying before choosing a ring transport")
				reported = true
			}
		}
		select {
		case <-ctx.Done():
			return nil, nil
		case <-time.After(15 * time.Second):
		}
	}
}

// streamGap explains why a switch's stream cannot carry every ring, or
// returns "" when it can.
func streamGap(c *onboarding.EventsCapability) string {
	switch {
	case c == nil:
		return "event stream unavailable on this switch"
	case !c.Complete:
		return "event stream incomplete on this switch"
	}
	return ""
}
