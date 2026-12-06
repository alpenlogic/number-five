// Package ring holds a number's switch event stream open (§11, "Switch event
// stream and dial tone") and tracks contact with the switch. A hint only says
// when to read: the adapter that receives it reads authenticated state with
// its own guards. The dial tone updates health and nothing else.
package ring

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"math/rand/v2"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Hint kinds the receiver passes on; dial tones are consumed here.
const (
	Invitation  = "invitation"
	Note        = "note"
	Call        = "call"
	Maintenance = "maintenance"
	Resync      = "resync"
)

// Hint is one activity hint: identifiers only, never content.
type Hint struct {
	Kind         string
	CallID       string
	InvitationID string
	Sequence     uint64
}

// Health is the receiver's view of its line. Contact and the last error are
// separate facts: an error never erases a recent dial tone.
type Health struct {
	// Contact reports a valid dial tone within the contact window.
	Contact  bool
	LastTone time.Time
	LastErr  string
	ErrAt    time.Time
}

// Receiver reconnects its stream with bounded, jittered backoff until its
// context ends or the switch refuses the credential.
type Receiver struct {
	// Open opens the stream (onboarding.Endpoint.OpenEvents).
	Open func(context.Context) (io.ReadCloser, error)
	// Stop reports errors after which reconnecting cannot help, such as a
	// refused credential; Run returns them.
	Stop func(error) bool
	// Window is the contact window: no valid dial tone within it, counted
	// from the start of opening, means contact is unconfirmed and the
	// connection is replaced. Default 90 seconds.
	Window time.Duration
	// MinBackoff and MaxBackoff bound reconnect delays (1s and 60s).
	MinBackoff, MaxBackoff time.Duration
	// Connected runs after each connect's first dial tone: hints sent while
	// disconnected are gone, so the adapter does one full read.
	Connected func()
	// OnHint receives activity hints, including resync, in order.
	OnHint func(Hint)

	now func() time.Time

	mu     sync.Mutex
	health Health
	// drop cancels the open connection, if any. again asks Run to skip
	// its backoff, and wake interrupts a backoff already waiting. All three
	// are guarded by mu, so no request is lost between connections.
	drop  context.CancelFunc
	again bool
	wake  chan struct{}
}

// Reconnect drops the current connection and opens a new one at once, as
// after a possible sleep: a line held across one may be dead without having
// failed yet. Between connections it cuts any backoff short. The new
// connection's first dial tone runs Connected, so the adapter does a full
// read.
func (r *Receiver) Reconnect() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.again = true
	if r.drop != nil {
		r.drop()
	}
	select {
	case r.waker() <- struct{}{}:
	default:
	}
}

// waker is the backoff interrupt; callers hold mu.
func (r *Receiver) waker() chan struct{} {
	if r.wake == nil {
		r.wake = make(chan struct{}, 1)
	}
	return r.wake
}

func (r *Receiver) clock() time.Time {
	if r.now != nil {
		return r.now()
	}
	return time.Now()
}

func (r *Receiver) window() time.Duration {
	if r.Window > 0 {
		return r.Window
	}
	return 90 * time.Second
}

// Health reports the current contact state.
func (r *Receiver) Health() Health {
	r.mu.Lock()
	defer r.mu.Unlock()
	h := r.health
	h.Contact = !h.LastTone.IsZero() && r.clock().Sub(h.LastTone) < r.window()
	return h
}

func (r *Receiver) fail(err error) {
	r.mu.Lock()
	r.health.LastErr, r.health.ErrAt = err.Error(), r.clock()
	r.mu.Unlock()
}

// Run holds the stream open until ctx ends (returning nil) or Stop accepts
// an error (returning it).
func (r *Receiver) Run(ctx context.Context) error {
	lo, hi := r.MinBackoff, r.MaxBackoff
	if lo <= 0 {
		lo = time.Second
	}
	if hi < lo {
		hi = max(lo, 60*time.Second)
	}
	delay := lo
	for ctx.Err() == nil {
		toned, err := r.session(ctx)
		if ctx.Err() != nil {
			return nil
		}
		if err != nil {
			r.fail(err)
			if r.Stop != nil && r.Stop(err) {
				return err
			}
		}
		if toned {
			delay = lo // the line worked; start backing off again from the floor
		}
		r.mu.Lock()
		again, wake := r.again, r.waker()
		r.again = false
		r.mu.Unlock()
		if again {
			delay = lo
			continue
		}
		// Full jitter keeps many receivers from reconnecting in step.
		wait := time.Duration(rand.Int64N(int64(delay)) + 1)
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(wait):
		case <-wake:
			delay = lo
			continue
		}
		delay = min(delay*2, hi)
	}
	return nil
}

// Bounds on what one connection may send: hints are a few identifiers, so
// anything larger is a broken or hostile line.
const (
	maxLine  = 8 << 10
	maxFrame = 16 << 10
)

// session reads one connection until it fails, reporting whether a valid
// dial tone arrived on it.
func (r *Receiver) session(ctx context.Context) (toned bool, err error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	// This connection opens after any earlier request, so it satisfies it.
	r.mu.Lock()
	r.drop, r.again = cancel, false
	select {
	case <-r.waker():
	default:
	}
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		r.drop = nil
		r.mu.Unlock()
	}()
	// The contact deadline covers opening too, and only a valid dial tone
	// renews it: a line that never answers, or sends anything but tones,
	// is replaced.
	tone := make(chan struct{}, 1)
	var silent atomic.Bool
	go func() {
		t := time.NewTimer(r.window())
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tone:
				t.Reset(r.window())
			case <-t.C:
				silent.Store(true)
				cancel()
				return
			}
		}
	}()
	quiet := func(err error) error {
		if silent.Load() {
			return errors.New("no dial tone within the contact window")
		}
		return err
	}
	body, err := r.Open(ctx)
	if err != nil {
		return false, quiet(err)
	}
	defer body.Close()
	go func() { <-ctx.Done(); body.Close() }()
	var last uint64
	ev := frame{}
	sc := bufio.NewScanner(body)
	sc.Buffer(make([]byte, 4096), maxLine)
	for sc.Scan() {
		line := sc.Text()
		if line != "" {
			if !ev.add(line) {
				return toned, quiet(errors.New("event too large"))
			}
			continue
		}
		e := ev
		ev = frame{}
		if e.kind == "" {
			continue
		}
		// IDs restart with each stream; a repeat within one is dropped.
		if e.id != 0 && e.id <= last {
			continue
		}
		last = max(last, e.id)
		if e.kind == "dialtone" {
			if !e.validTone() {
				continue
			}
			select {
			case tone <- struct{}{}:
			default:
			}
			r.mu.Lock()
			r.health.LastTone = r.clock()
			r.mu.Unlock()
			if !toned {
				toned = true
				if r.Connected != nil {
					r.Connected()
				}
			}
			continue
		}
		if h, ok := e.hint(); ok && toned && r.OnHint != nil {
			r.OnHint(h)
		}
	}
	if silent.Load() {
		return toned, errors.New("no dial tone within the contact window")
	}
	if errors.Is(sc.Err(), bufio.ErrTooLong) {
		return toned, errors.New("event too large")
	}
	if sc.Err() != nil {
		return toned, errors.New("event stream interrupted")
	}
	return toned, errors.New("event stream closed")
}

// frame accumulates one SSE event's fields.
type frame struct {
	id      uint64
	kind    string
	data    string
	hasData bool
	size    int
}

// add takes one field line, reporting false once the frame passes maxFrame.
func (f *frame) add(line string) bool {
	f.size += len(line) + 1
	if f.size > maxFrame {
		return false
	}
	name, value, _ := strings.Cut(line, ":")
	value = strings.TrimPrefix(value, " ")
	switch name {
	case "id":
		f.id, _ = strconv.ParseUint(value, 10, 64)
	case "event":
		f.kind = value
	case "data":
		// SSE joins repeated data fields with newlines.
		if f.hasData {
			f.data += "\n"
		}
		f.data += value
		f.hasData = true
	}
	return true
}

// validTone reports a dial tone with its switch timestamp: anything else
// confirms nothing.
func (f frame) validTone() bool {
	var d struct {
		At string `json:"at"`
	}
	if json.Unmarshal([]byte(f.data), &d) != nil {
		return false
	}
	_, err := time.Parse(time.RFC3339, d.At)
	return err == nil
}

// hint decodes an activity event; unknown kinds are ignored so a newer
// switch can add them.
func (f frame) hint() (Hint, bool) {
	switch f.kind {
	case Invitation, Note, Call, Maintenance, Resync:
	default:
		return Hint{}, false
	}
	var d struct {
		CallID       string `json:"callId"`
		InvitationID string `json:"invitationId"`
		Sequence     uint64 `json:"sequence"`
	}
	if f.data != "" && json.Unmarshal([]byte(f.data), &d) != nil {
		return Hint{}, false
	}
	return Hint{Kind: f.kind, CallID: d.CallID, InvitationID: d.InvitationID, Sequence: d.Sequence}, true
}
