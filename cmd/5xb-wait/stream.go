package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/alpenlogic/number-five/internal/onboarding"
	"github.com/alpenlogic/number-five/internal/ring"
)

var errFenced = errors.New("this chat no longer holds the number")

// useStream chooses the transport. It sets cfg.next when the waiter follows
// the event stream, leaves cfg alone to poll (auto, on a switch confirmed
// not to offer a complete stream), or returns an exit status (>= 0). A failed
// discovery is retried, never taken as a missing stream.
func useStream(ctx context.Context, e *onboarding.Endpoint, mode string, cfg *waitConfig, out io.Writer) int {
	started := time.Now()
	var caps onboarding.Capabilities
	for {
		if cfg.guard != nil {
			if err := cfg.guard(); err != nil {
				fmt.Fprintf(out, "5xb-wait: this chat no longer holds the number: %v\n", err)
				return exitRevoked
			}
		}
		var err error
		if caps, err = e.Discover(ctx); err == nil {
			break
		}
		if ctx.Err() != nil {
			return exitTimeout // run reports an interruption itself
		}
		if time.Since(started) >= unreachableAfter {
			fmt.Fprintf(out, "5xb-wait: the switch has been unreachable since %s: %v\n", started.UTC().Format(time.RFC3339), err)
			return exitUnreachable
		}
		select {
		case <-ctx.Done():
			return exitTimeout
		case <-time.After(cfg.retry):
		}
	}
	why := ""
	switch {
	case caps.Events == nil:
		why = "event stream unavailable on this switch"
	case !caps.Events.Complete:
		why = "event stream incomplete on this switch"
	}
	if why != "" {
		if mode == "auto" {
			fmt.Fprintf(out, "5xb-wait: %s; -ring-transport auto polls instead.\n", why)
			return -1
		}
		fmt.Fprintf(out, "5xb-wait: %s; -ring-transport stream does not poll. Use poll or auto.\n", why)
		return 1
	}
	rcv := &ring.Receiver{
		// The guard is checked before every open and reopen.
		Open: func(ctx context.Context) (io.ReadCloser, error) {
			if cfg.guard != nil {
				if err := cfg.guard(); err != nil {
					return nil, fmt.Errorf("%w: %v", errFenced, err)
				}
			}
			return e.OpenEvents(ctx)
		},
		Stop: func(err error) bool {
			return errors.Is(err, errFenced) || errors.Is(err, onboarding.ErrStreamRefused) || errors.Is(err, onboarding.ErrEventsUnsupported)
		},
	}
	if caps.Events.DialToneMs > 0 {
		rcv.Window = 3 * time.Duration(caps.Events.DialToneMs) * time.Millisecond
	}
	cfg.next = follow(ctx, rcv, cfg.guard, 5*time.Second, unreachableAfter, out)
	if cfg.slept != nil {
		// After a possible sleep the held line may be dead without having
		// failed: replace it; its first dial tone triggers the full read.
		cfg.slept.mu.Lock()
		cfg.slept.poke = rcv.Reconnect
		cfg.slept.mu.Unlock()
	}
	return -1
}

// follow runs rcv and returns the waiter's next: a read is due on a hint or
// on a connect's first dial tone (the full read); a dial tone alone is not.
// While idle it rechecks the local guard every check, and gives up when
// contact stays unconfirmed for lost.
func follow(ctx context.Context, rcv *ring.Receiver, guard func() error, check, lost time.Duration, out io.Writer) func(context.Context, bool) (time.Duration, int) {
	kick := make(chan struct{}, 1)
	poke := func() {
		select {
		case kick <- struct{}{}:
		default:
		}
	}
	rcv.Connected = poke
	rcv.OnHint = func(ring.Hint) { poke() }
	done := make(chan error, 1)
	go func() { done <- rcv.Run(ctx) }()
	started := time.Now()
	return func(ctx context.Context, retry bool) (time.Duration, int) {
		if retry {
			return 0, -1 // the hint is spent: read again now
		}
		t := time.NewTicker(check)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return 0, exitTimeout
			case <-kick:
				return 0, -1
			case err := <-done:
				if errors.Is(err, errFenced) {
					fmt.Fprintf(out, "5xb-wait: %v\n", err)
					return 0, exitRevoked
				}
				fmt.Fprintf(out, "5xb-wait: the event stream stopped: %v\n", err)
				return 0, 1
			case <-t.C:
				if guard != nil {
					if err := guard(); err != nil {
						fmt.Fprintf(out, "5xb-wait: this chat no longer holds the number: %v\n", err)
						return 0, exitRevoked
					}
				}
				h := rcv.Health()
				since := h.LastTone
				if since.IsZero() {
					since = started
				}
				if !h.Contact && time.Since(since) >= lost {
					fmt.Fprintf(out, "5xb-wait: contact with the switch unconfirmed since %s: %s\n", since.UTC().Format(time.RFC3339), h.LastErr)
					return 0, exitUnreachable
				}
			}
		}
	}
}
