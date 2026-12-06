package federation

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"time"

	"github.com/alpenlogic/number-five/internal/calls"
	"github.com/alpenlogic/number-five/internal/protocol"
)

// A forwarding entry's states (§12).
const (
	offered = iota
	answering
	connected
	closing
	// settling: claimed as an unanswered ring while its writes run outside
	// t.mu. It is neither answered, forwarded nor listed.
	settling
)

// tomb is a settled Call ID, kept until expiry so a delayed offer cannot
// recreate it, with what became of the ring if it settled unanswered, or
// the refusal of a busy offer.
type tomb struct {
	until       time.Time
	disposition string // DispositionUnanswered, or "" for no evidence
	deposit     *protocol.MessageDeposit
	// missed is the missed-call record's state for an unanswered ring:
	// written, or still owed to a retried cancel or departure; ring names
	// it for that retry.
	missed   bool
	retrying bool
	ring     ringFacts
	retryAt  time.Time
	backoff  time.Duration
	// A busy refusal: the offer refused, and the refusal it got, which an
	// identical retry replays once done is closed.
	offer   *Offer
	status  int
	refusal *protocol.APIError
	done    chan struct{}
}

// ringFacts are what a missed-call record names.
type ringFacts struct{ callerVN, vn, callID, reason string }

// result is the tombstone's answer to a cancel or departure.
func (b *tomb) result() Result {
	if b == nil || b.disposition == "" {
		return Result{Disposition: DispositionNone}
	}
	return Result{Disposition: b.disposition, MessageDeposit: b.deposit}
}

// replayLocked answers a cancel or departure from a tombstone, retrying a
// missed-call write that failed when the ring settled (§11). An expired
// tombstone is no evidence. The caller holds t.mu, which is released while
// the write runs.
func (t *Trunk) replayLocked(b *tomb) Result {
	if b != nil && t.opt.now().After(b.until) {
		return Result{Disposition: DispositionNone}
	}
	t.retryMissedLocked(b)
	return b.result()
}

// tombLocked is peerID's unexpired tombstone for callID, or nil; an expired
// one is dropped, with its evidence. The caller holds t.mu.
func (t *Trunk) tombLocked(peerID, callID string) *tomb {
	b := t.tombs[peerID][callID]
	if b != nil && t.opt.now().After(b.until) {
		delete(t.tombs[peerID], callID)
		return nil
	}
	return b
}

// retryMissedLocked writes a missed-call record still owed to b, outside
// t.mu, unless another retry is already writing it. The record is keyed by
// Call ID, so it is written once however often this runs. The caller holds
// t.mu, which is held again on return.
func (t *Trunk) retryMissedLocked(b *tomb) {
	if b == nil || b.disposition != DispositionUnanswered || b.missed || b.retrying || t.opt.now().After(b.until) {
		return // nothing owed, already writing, or expired with its tombstone
	}
	b.retrying = true
	f := b.ring
	t.mu.Unlock()
	err := t.opt.Engine.RecordMissed(f.callerVN, f.vn, f.callID, f.reason)
	t.mu.Lock()
	b.missed, b.retrying = err == nil, false
	if !b.missed {
		b.backoff = min(max(2*b.backoff, time.Second), closingProbeMax)
		b.retryAt = t.opt.now().Add(b.backoff)
		t.logf("missed call %s for %s not recorded; retrying", f.callID, f.vn)
	}
}

// entry is the remote home's bounded record of its subscriber's call owned
// elsewhere. It never holds events or payloads.
type entry struct {
	callID, vn, peer, owner  string // owner is the owner's instance ID
	callerVN, callerName     string
	state                    int
	generation               uint64
	pending, slot            bool // an invitation or call slot held
	offer                    Offer
	lastOK, probed, closedAt time.Time
	probeEvery               time.Duration
	// deadline is when the ring settles unanswered if still offered:
	// acceptance + ringMs - ringHeadStart (§11). settled is closed once a
	// settling entry is a tombstone.
	deadline time.Time
	settled  chan struct{}
	busy     bool // a probe in flight
	// inflight counts forwarded requests in progress: a long poll waiting
	// at the owner keeps the subscriber's lease alive there, so the entry
	// is not closed for inactivity meanwhile.
	inflight int
}

// settledLocked releases an entry's counters and leaves a tombstone with no
// disposition. An entry settling as unanswered is left to that settlement.
// The caller holds t.mu.
func (t *Trunk) settledLocked(e *entry, why string) {
	if e.state != settling {
		t.settleLocked(e, why, &tomb{})
	}
}

// unansweredLocked settles a ring the callee cannot have answered: it
// deposits the dial's message as the caller's note, then records the
// missed call, as for a local call, and keeps both on the tombstone. A
// dial_failed cancel deposits nothing. The entry is claimed under t.mu and
// the writes run without it, so other calls never wait on this one's
// storage; a second settlement of the same entry waits for the first. The
// caller holds t.mu, which is held again on return.
func (t *Trunk) unansweredLocked(e *entry, reason string) *tomb {
	if e.state == settling {
		done := e.settled
		t.mu.Unlock()
		<-done
		t.mu.Lock()
		return t.tombs[e.peer][e.callID]
	}
	e.state, e.settled = settling, make(chan struct{})
	b := &tomb{disposition: DispositionUnanswered, missed: true, ring: ringFacts{e.callerVN, e.vn, e.callID, reason}}
	t.notify() // no longer listed as ringing
	t.mu.Unlock()
	if reason != "dial_failed" {
		if e.offer.Message != nil {
			b.deposit = t.opt.Engine.DepositRing(e.callerVN, e.vn, e.offer.Message)
		}
		b.missed = t.opt.Engine.RecordMissed(e.callerVN, e.vn, e.callID, reason) == nil
	}
	t.mu.Lock()
	if !b.missed {
		b.backoff = time.Second
		b.retryAt = t.opt.now().Add(b.backoff)
	}
	t.settleLocked(e, "unanswered: "+reason, b)
	close(e.settled)
	return b
}

func (t *Trunk) settleLocked(e *entry, why string, b *tomb) {
	if e.slot {
		t.opt.Engine.ReleaseRemoteSlot(e.vn)
		e.slot = false
	}
	if e.pending {
		t.opt.Engine.SettleRemoteOffer(e.vn, e.callID)
		e.pending = false
	}
	delete(t.entries, e.callID)
	if t.tombs[e.peer] == nil {
		t.tombs[e.peer] = map[string]*tomb{}
	}
	b.until = t.opt.now().Add(tombstoneTTL)
	t.tombs[e.peer][e.callID] = b
	t.logf("call %s owner %s vn %s settled: %s", e.callID, e.peer, e.vn, why)
	t.notify()
}

// validID bounds an identifier a peer asks this switch to remember.
func validID(s string) bool { return s != "" && len(s) <= maxIDBytes }

// usedLocked counts a peer's live entries and unexpired tombstones.
func (t *Trunk) usedLocked(peerID string) (live, all int) {
	now := t.opt.now()
	for id, b := range t.tombs[peerID] {
		if now.After(b.until) {
			delete(t.tombs[peerID], id)
		}
	}
	for _, e := range t.entries {
		if e.peer == peerID {
			live++
		}
	}
	return live, live + len(t.tombs[peerID])
}

func (t *Trunk) congested(w http.ResponseWriter) {
	// Refused before reading the request: a note was not stored.
	t.reply(w, http.StatusServiceUnavailable, Result{Error: &protocol.APIError{Code: CodeCongestion}, Delivery: protocol.DeliveryRefused})
}

func (t *Trunk) serveOffer(w http.ResponseWriter, r *http.Request) {
	var o Offer
	if !t.decode(w, r, &o) {
		return
	}
	peerID, now := t.from(r), t.opt.now()
	if prefix(o.CallerVN) != peerID || prefix(o.CalleeVN) != t.opt.SwitchID || !validID(o.OwnerInstanceID) || !validID(o.CallID) || len(o.CallerName) > maxIDBytes {
		t.hidden(w)
		return
	}
	// A pin authenticates the peer's key, not its profile: check its current
	// hello too, outside every lock, before admitting anything it offers.
	if _, instance, ok := t.ready(peerID); !ok || instance != o.OwnerInstanceID {
		t.reply(w, http.StatusServiceUnavailable, Result{Error: &protocol.APIError{Code: CodeUnavailable}})
		return
	}
	// Checked as an integer: converted first, a huge value could wrap.
	if o.RingMs < calls.MinRingTimeout.Milliseconds() || o.RingMs > calls.MaxRingTimeout.Milliseconds() {
		t.reply(w, http.StatusBadRequest, Result{Error: &protocol.APIError{Code: calls.ErrInvalid.Error()}})
		return
	}
	ring := time.Duration(o.RingMs) * time.Millisecond
	if now.After(o.NotAfter) || o.NotAfter.After(now.Add(offerHorizon+maxClockSkew)) {
		t.reply(w, http.StatusBadRequest, Result{Error: &protocol.APIError{Code: "offer_expired"}})
		return
	}
	known, err := t.opt.Known(r.Context(), o.CalleeVN)
	if err != nil {
		t.reply(w, http.StatusServiceUnavailable, Result{Error: &protocol.APIError{Code: "unavailable"}})
		return
	}
	if !known {
		t.reply(w, http.StatusNotFound, Result{Error: &protocol.APIError{Code: "not_in_service", Message: t.opt.Intercept}})
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if e := t.entries[o.CallID]; e != nil {
		// An identical retry keeps the original ring deadline.
		if e.peer == peerID && e.offer.same(o) {
			t.reply(w, http.StatusCreated, Result{})
			return
		}
		t.reply(w, http.StatusConflict, Result{Error: &protocol.APIError{Code: calls.ErrConflict.Error()}})
		return
	}
	if b := t.tombLocked(peerID, o.CallID); b != nil {
		if b.offer != nil && b.offer.same(o) {
			// An identical retry of a busy offer gets its original refusal,
			// never a new ring.
			done := b.done
			t.mu.Unlock()
			<-done
			t.mu.Lock()
			t.reply(w, b.status, Result{Error: b.refusal})
			return
		}
		t.reply(w, http.StatusConflict, Result{Error: &protocol.APIError{Code: calls.ErrConflict.Error()}})
		return
	}
	p := t.peers[peerID]
	if live, all := t.usedLocked(peerID); live+len(p.owned) >= p.cfg.MaxCalls || all >= tombstoneFactor*p.cfg.MaxCalls {
		t.congested(w)
		return
	}
	if err := t.opt.Engine.AdmitRemoteOffer(o.CalleeVN, o.CallID); err != nil {
		if !errors.Is(err, calls.ErrBusy) {
			t.fail(w, 0, err)
			return
		}
		// Busy is a missed call here, with the message deposited, as for a
		// local caller. The refusal is kept, so a retry replays it; its
		// writes run outside t.mu.
		if t.tombs[peerID] == nil {
			t.tombs[peerID] = map[string]*tomb{}
		}
		b := &tomb{until: now.Add(tombstoneTTL), offer: &o, done: make(chan struct{})}
		t.tombs[peerID][o.CallID] = b
		t.mu.Unlock()
		status, body := t.opt.ErrorFor(t.opt.Engine.RefuseBusy(o.CallerVN, o.CalleeVN, o.Message))
		t.mu.Lock()
		b.status, b.refusal = status, &body
		close(b.done)
		t.reply(w, status, Result{Error: &body})
		return
	}
	t.entries[o.CallID] = &entry{callID: o.CallID, vn: o.CalleeVN, peer: peerID, owner: o.OwnerInstanceID, callerVN: o.CallerVN, callerName: o.CallerName, state: offered, pending: true, offer: o, lastOK: now, probed: now, deadline: now.Add(ring - ringHeadStart)}
	t.logf("call %s owner %s vn %s offered", o.CallID, peerID, o.CalleeVN)
	t.notify()
	t.reply(w, http.StatusCreated, Result{})
}

func (t *Trunk) serveCancel(w http.ResponseWriter, r *http.Request) {
	peerID, id, instance := t.from(r), r.PathValue("id"), r.URL.Query().Get("ownerInstanceId")
	if !validID(id) || !validID(instance) {
		t.hidden(w)
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if e := t.entries[id]; e != nil {
		if e.peer != peerID || e.owner != instance {
			t.hidden(w)
			return
		}
		// The owner's dial failed: nothing is deposited.
		t.reply(w, http.StatusOK, t.unansweredLocked(e, "dial_failed").result())
		return
	}
	if b := t.tombLocked(peerID, id); b != nil {
		t.reply(w, http.StatusOK, t.replayLocked(b))
		return
	}
	// A cancel before its offer: remember it, within the same bound.
	if _, all := t.usedLocked(peerID); all >= tombstoneFactor*t.peers[peerID].cfg.MaxCalls {
		t.congested(w)
		return
	}
	if t.tombs[peerID] == nil {
		t.tombs[peerID] = map[string]*tomb{}
	}
	t.tombs[peerID][id] = &tomb{until: t.opt.now().Add(tombstoneTTL)}
	t.reply(w, http.StatusOK, Result{Disposition: DispositionNone})
}

func (t *Trunk) serveDeparture(w http.ResponseWriter, r *http.Request) {
	var d Departure
	if !t.decode(w, r, &d) {
		return
	}
	peerID := t.from(r)
	if !validID(d.CallID) || !validID(d.OwnerInstanceID) || len(d.Reason) > maxIDBytes {
		t.hidden(w)
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	e := t.entries[d.CallID]
	if e == nil {
		// Already settled: replay what became of the ring, or say there is
		// no evidence (never offered, restarted, or the tombstone expired).
		t.reply(w, http.StatusOK, t.replayLocked(t.tombLocked(peerID, d.CallID)))
		return
	}
	if e.peer != peerID || e.owner != d.OwnerInstanceID || e.vn != d.VN {
		t.hidden(w)
		return
	}
	switch {
	case d.Unanswered || e.state == settling:
		// The owner never connected the callee, so whatever this entry's
		// state, the ring went unanswered; or it is already settling so.
		t.reply(w, http.StatusOK, t.unansweredLocked(e, d.Reason).result())
		return
	case d.Generation == e.generation:
		t.settledLocked(e, "departed: "+d.Reason)
	}
	t.reply(w, http.StatusOK, Result{})
}

// ownerRestarted settles every entry a restarted owner instance held: its
// calls are gone (§7). The caller holds t.mu.
func (t *Trunk) ownerRestarted(peerID, instance string) {
	for _, e := range t.entries {
		if e.peer == peerID && e.owner == instance {
			t.settledLocked(e, "owner restarted")
		}
	}
}

// --- forwarding for this switch's subscribers ---

// Forwards reports whether vn's request about callID goes over a trunk.
func (t *Trunk) Forwards(callID, vn string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	e := t.entries[callID]
	return e != nil && e.vn == vn
}

// Invitations lists vn's ringing trunk calls as invitation statuses.
func (t *Trunk) Invitations(vn string) []protocol.Status {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := []protocol.Status{}
	for _, e := range t.entries {
		if e.vn == vn && e.state == offered {
			out = append(out, protocol.Status{CallID: e.callID, Caller: e.callerVN, Callee: e.vn, CallerName: e.callerName, Connected: map[string]bool{e.callerVN: true}})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CallID < out[j].CallID })
	return out
}

// Serve forwards one subscriber operation on a trunk call and writes the
// owner's reply, or the local outcome, to w. op is "status", "answer",
// "message", "events" or "hangup"; disclose adds this switch's notices and
// classification to call statuses, as for local calls.
func (t *Trunk) Serve(w http.ResponseWriter, r *http.Request, callID, vn, op string, disclose func(any) any) {
	switch op {
	case "answer":
		t.answer(w, r, callID, vn, disclose)
	case "hangup":
		t.hangup(w, callID, vn, disclose)
	default:
		t.forward(w, r, callID, vn, op, disclose)
	}
}

func notFound(w http.ResponseWriter) {
	write(w, http.StatusNotFound, protocol.APIError{Code: calls.ErrNotFound.Error()})
}

func write(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// relay writes an owner Result to the subscriber.
func relay(w http.ResponseWriter, status int, r Result, disclose func(any) any) {
	switch {
	case r.Error != nil:
		write(w, status, *r.Error)
	case r.Status != nil:
		// The owner's status, with the owner's notices: never this home's.
		write(w, http.StatusOK, *r.Status)
	case r.Event != nil:
		write(w, http.StatusOK, *r.Event)
	case r.Events != nil:
		write(w, http.StatusOK, *r.Events)
	default:
		write(w, status, struct{}{})
	}
}

func unavailable(w http.ResponseWriter) {
	write(w, http.StatusServiceUnavailable, protocol.APIError{Code: CodeUnavailable})
}

// snapshot returns a copy of the entry's correlation, or false if it is not
// vn's or no longer forwards.
func (t *Trunk) snapshot(callID, vn string) (entry, *peer, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	e := t.entries[callID]
	if e == nil || e.vn != vn || e.state == closing || e.state == settling {
		return entry{}, nil, false
	}
	return *e, t.peers[e.peer], true
}

// current reports whether a reply still applies: same entry, owner instance
// and generation.
func (t *Trunk) currentLocked(callID string, generation uint64, owner string) *entry {
	e := t.entries[callID]
	if e == nil || e.generation != generation || e.owner != owner {
		return nil
	}
	return e
}

func (t *Trunk) forward(w http.ResponseWriter, r *http.Request, callID, vn, op string, disclose func(any) any) {
	e, p, ok := t.snapshot(callID, vn)
	if !ok {
		notFound(w)
		return
	}
	t.mu.Lock()
	if cur := t.entries[callID]; cur != nil {
		cur.inflight++
	}
	t.mu.Unlock()
	defer func() {
		t.mu.Lock()
		if cur := t.entries[callID]; cur != nil && cur.inflight > 0 {
			cur.inflight--
		}
		t.mu.Unlock()
	}()
	q := url.Values{"vn": {vn}, "generation": {strconv.FormatUint(e.generation, 10)}, "ownerInstanceId": {e.owner}}
	var (
		res    Result
		status int
		err    error
	)
	switch op {
	case "status":
		status, err = t.call(r.Context(), p, http.MethodGet, "/trunk/v1/calls/"+callID+"?"+q.Encode(), nil, &res, controlDeadline)
	case "message":
		var m protocol.Message
		body, rerr := io.ReadAll(http.MaxBytesReader(w, r.Body, int64(t.opt.Profile.MaxMessageBytes*6+envelopeBytes)))
		if rerr != nil || json.Unmarshal(body, &m) != nil {
			write(w, http.StatusBadRequest, protocol.APIError{Code: "invalid_json"})
			return
		}
		status, err = t.call(r.Context(), p, http.MethodPost, "/trunk/v1/calls/"+callID+"/messages", Said{Act: Act{VN: vn, Generation: e.generation, OwnerInstanceID: e.owner}, Message: m}, &res, controlDeadline)
	case "events":
		wait := int64(0)
		if v := r.URL.Query().Get("waitMs"); v != "" {
			wait, _ = strconv.ParseInt(v, 10, 64)
		}
		wait = min(max(wait, 0), t.opt.Profile.MaxWaitMs)
		q.Set("after", r.URL.Query().Get("after"))
		if q.Get("after") == "" {
			q.Set("after", "0")
		}
		q.Set("waitMs", strconv.FormatInt(wait, 10))
		status, err = t.call(r.Context(), p, http.MethodGet, "/trunk/v1/calls/"+callID+"/events?"+q.Encode(), nil, &res, time.Duration(wait)*time.Millisecond+controlDeadline)
	default:
		notFound(w)
		return
	}
	if err != nil {
		unavailable(w)
		return
	}
	t.mu.Lock()
	cur := t.currentLocked(callID, e.generation, e.owner)
	if cur == nil || res.OwnerInstanceID != e.owner || res.Generation != e.generation {
		t.mu.Unlock()
		notFound(w)
		return
	}
	if status == http.StatusNotFound && cur.state == connected {
		// The owner no longer knows the call: confirmed ended.
		t.settledLocked(cur, "owner reports unknown")
	} else if status/100 == 2 {
		cur.lastOK = t.opt.now()
	}
	t.mu.Unlock()
	relay(w, status, res, disclose)
}

func (t *Trunk) answer(w http.ResponseWriter, r *http.Request, callID, vn string, disclose func(any) any) {
	t.mu.Lock()
	e := t.entries[callID]
	switch {
	case e == nil || e.vn != vn || e.state == closing:
		t.mu.Unlock()
		notFound(w)
		return
	case e.state == connected:
		t.mu.Unlock()
		// A retried answer gets the current status.
		t.forward(w, r, callID, vn, "status", disclose)
		return
	case e.state == answering:
		t.mu.Unlock()
		write(w, http.StatusConflict, protocol.APIError{Code: calls.ErrConflict.Error()})
		return
	case e.state == settling:
		t.mu.Unlock()
		write(w, http.StatusGone, protocol.APIError{Code: CodeCallEnded})
		return
	case !t.opt.now().Before(e.deadline):
		// Rung out: settle here rather than answer late.
		t.mu.Unlock()
		t.ringOut(e)
		write(w, http.StatusGone, protocol.APIError{Code: CodeCallEnded})
		return
	}
	if err := t.opt.Engine.ReserveRemoteSlot(vn); err != nil {
		t.mu.Unlock()
		status, body := t.opt.ErrorFor(err)
		write(w, status, body)
		return
	}
	e.slot, e.state = true, answering
	e.generation++
	g, owner, p := e.generation, e.owner, t.peers[e.peer]
	t.mu.Unlock()

	deadline := t.opt.now().Add(answerRetryFor)
	for {
		var res Result
		status, err := t.call(context.Background(), p, http.MethodPost, "/trunk/v1/calls/"+callID+"/answer", Act{VN: vn, Generation: g, OwnerInstanceID: owner}, &res, controlDeadline)
		if err == nil && (res.OwnerInstanceID != owner || res.Generation != g) {
			err = errTransport // not a reply to this answer
		}
		t.mu.Lock()
		cur := t.currentLocked(callID, g, owner)
		if cur == nil || cur.state != answering {
			t.mu.Unlock()
			notFound(w)
			return
		}
		switch {
		case err == nil && status == http.StatusOK:
			cur.state, cur.lastOK = connected, t.opt.now()
			if cur.pending {
				t.opt.Engine.SettleRemoteOffer(vn, callID)
				cur.pending = false
			}
			t.notify()
			t.mu.Unlock()
			relay(w, status, res, disclose)
			return
		case err == nil && status == http.StatusGone && res.Error != nil && res.Error.Code == CodeCallEnded:
			// The owner is ending the call: the callee never connected.
			// The owner's departure, or the deadline, settles the ring.
			t.opt.Engine.ReleaseRemoteSlot(vn)
			cur.slot, cur.state = false, offered
			t.mu.Unlock()
			relay(w, status, res, disclose)
			return
		case err == nil && status == http.StatusConflict && res.Error != nil && res.Error.Code == calls.ErrCallLimit.Error():
			// Refused for capacity: the invitation keeps ringing.
			t.opt.Engine.ReleaseRemoteSlot(vn)
			cur.slot, cur.state = false, offered
			t.mu.Unlock()
			relay(w, status, res, disclose)
			return
		case err == nil:
			// Definite: the call ended or is not ours to answer.
			t.settledLocked(cur, "answer refused")
			t.mu.Unlock()
			relay(w, status, res, disclose)
			return
		case t.opt.now().After(deadline):
			t.closeLocked(cur, "answer unresolved")
			t.mu.Unlock()
			unavailable(w)
			return
		}
		t.mu.Unlock()
		time.Sleep(time.Second)
	}
}

// closeLocked stops forwarding for an entry and keeps its counters until
// the owner confirms the subscriber is gone. The caller holds t.mu.
func (t *Trunk) closeLocked(e *entry, why string) {
	if e.state == closing {
		return
	}
	e.state, e.closedAt, e.probeEvery = closing, t.opt.now(), closingProbeFirst
	e.probed = time.Time{}
	t.logf("call %s owner %s vn %s closing: %s", e.callID, e.peer, e.vn, why)
	t.notify()
	go t.sendHangup(e.callID, e.generation, e.owner, t.peers[e.peer], e.vn)
}

func (t *Trunk) hangup(w http.ResponseWriter, callID, vn string, disclose func(any) any) {
	t.mu.Lock()
	e := t.entries[callID]
	if e == nil || e.vn != vn {
		t.mu.Unlock()
		notFound(w)
		return
	}
	// Hanging up on a ringing call declines it: the owner ends the call.
	st := protocol.Status{CallID: callID, Caller: e.callerVN, Callee: vn, Ended: true, Connected: map[string]bool{vn: false}, NetworkType: t.opt.Profile.NetworkType}
	if e.state == settling {
		t.mu.Unlock()
		write(w, http.StatusOK, st)
		return
	}
	if e.state == offered {
		// No answer is in flight, so the callee cannot have connected:
		// settle the ring here, then tell the owner.
		g, owner, p := e.generation, e.owner, t.peers[e.peer]
		t.unansweredLocked(e, "declined")
		t.mu.Unlock()
		t.spawn(p, "decline of "+callID, func() { t.sendDecline(callID, g, owner, p, vn) })
		write(w, http.StatusOK, st)
		return
	}
	t.closeLocked(e, "subscriber hung up")
	t.mu.Unlock()
	write(w, http.StatusOK, st)
}

// sendHangup sends the subscriber's terminal hangup once; probes confirm.
func (t *Trunk) sendHangup(callID string, generation uint64, owner string, p *peer, vn string) {
	q := url.Values{"generation": {strconv.FormatUint(generation, 10)}, "ownerInstanceId": {owner}}
	var res Result
	status, err := t.call(context.Background(), p, http.MethodDelete, "/trunk/v1/calls/"+callID+"/participants/"+vn+"?"+q.Encode(), nil, &res, controlDeadline)
	if err != nil || res.OwnerInstanceID != owner || res.Generation != generation {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if cur := t.currentLocked(callID, generation, owner); cur != nil && (res.Terminal || status == http.StatusNotFound) {
		t.settledLocked(cur, "hangup confirmed")
	}
}

// sendDecline sends a ringing subscriber's decline for a ring already
// settled here, with bounded retries. If it is lost, the owner's backup
// timer ends the call and its departure gets the tombstone's result.
func (t *Trunk) sendDecline(callID string, generation uint64, owner string, p *peer, vn string) {
	q := url.Values{"generation": {strconv.FormatUint(generation, 10)}, "ownerInstanceId": {owner}}
	delay := time.Second
	for range departureTries {
		status, err := t.call(context.Background(), p, http.MethodDelete, "/trunk/v1/calls/"+callID+"/participants/"+vn+"?"+q.Encode(), nil, nil, controlDeadline)
		if err == nil && status/100 != 5 {
			return
		}
		select {
		case <-t.stop:
			return
		case <-time.After(delay):
		}
		delay *= 2
	}
}

// ringOut settles e at its ring deadline, if it is still ringing, and
// reports it to the owner.
func (t *Trunk) ringOut(e *entry) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.entries[e.callID] != e || e.state != offered {
		return
	}
	a, p, callID := Act{VN: e.vn, Generation: e.generation, OwnerInstanceID: e.owner}, t.peers[e.peer], e.callID
	b := t.unansweredLocked(e, "no_answer")
	t.spawn(p, "ring report of "+callID, func() { t.report(p, callID, Unanswered{Act: a, MessageDeposit: b.deposit}) })
}

// report tells the owner a ring settled unanswered here, retrying until the
// owner replies definitely or the tombstone would have expired. Until the
// owner has the offer's reply, it refuses the report as offer_pending.
func (t *Trunk) report(p *peer, callID string, u Unanswered) {
	delay := time.Second
	for until := t.opt.now().Add(tombstoneTTL); t.opt.now().Before(until); {
		var res Result
		status, err := t.call(context.Background(), p, http.MethodPost, "/trunk/v1/calls/"+callID+"/unanswered", u, &res, controlDeadline)
		pending := err == nil && status == http.StatusConflict && res.Error != nil && res.Error.Code == CodeOfferPending
		if err == nil && !pending && status/100 != 5 {
			return // recorded, already ending, or unknown there
		}
		if pending {
			delay = time.Second
		}
		select {
		case <-t.stop:
			return
		case <-time.After(delay):
		}
		delay = min(delay*2, closingProbeMax)
	}
	t.logf("ring report of %s to %s unconfirmed", callID, p.cfg.SwitchID)
}

// maintain re-checks peers and probes entries that need it.
func (t *Trunk) maintain() {
	now := t.opt.now()
	for _, p := range t.peers {
		t.mu.Lock()
		active := len(p.owned) > 0 || t.peerHasEntriesLocked(p.cfg.SwitchID)
		due := active && (now.Sub(p.checked) > helloInterval || !p.usable && now.Sub(p.checked) > 10*time.Second)
		t.mu.Unlock()
		if due {
			go t.hello(p)
		}
	}
	lease := time.Duration(t.opt.Profile.ParticipantLeaseMs) * time.Millisecond
	t.mu.Lock()
	defer t.mu.Unlock()
	for peerID, tombs := range t.tombs {
		t.usedLocked(peerID) // drops expired tombstones, and with them any owed retry
		for _, b := range tombs {
			if b.disposition == DispositionUnanswered && !b.missed && !b.retrying && !now.Before(b.retryAt) {
				go func() {
					t.mu.Lock()
					defer t.mu.Unlock()
					t.retryMissedLocked(b)
				}()
			}
		}
	}
	for _, e := range t.entries {
		switch {
		case e.state == offered && !now.Before(e.deadline):
			go t.ringOut(e) // its writes never hold up this loop
		case e.busy:
		case e.state == connected && e.inflight == 0 && now.Sub(e.lastOK) > lease:
			t.closeLocked(e, "no successful request for one lease")
		case e.state == offered && now.Sub(e.probed) >= offerProbeEvery,
			e.state == closing && now.Sub(e.probed) >= e.probeEvery:
			e.busy, e.probed = true, now
			if e.state == closing {
				e.probeEvery = min(e.probeEvery*2, closingProbeMax)
			}
			go t.probe(e.callID, e.vn, e.generation, e.owner, e.state, t.peers[e.peer])
		}
	}
}

// forwardedLocked counts a peer's live forwarding entries: calls it owns
// with a callee here. With the calls this switch owns there, they share the
// peer's maxCalls. The caller holds t.mu.
func (t *Trunk) forwardedLocked(peerID string) int {
	n := 0
	for _, e := range t.entries {
		if e.peer == peerID {
			n++
		}
	}
	return n
}

func (t *Trunk) peerHasEntriesLocked(peerID string) bool {
	for _, e := range t.entries {
		if e.peer == peerID {
			return true
		}
	}
	return false
}

// probe asks the owner, without renewing anything, whether the subscriber
// is still on the call; the result applies only if nothing changed meanwhile.
func (t *Trunk) probe(callID, vn string, generation uint64, owner string, state int, p *peer) {
	q := url.Values{"vn": {vn}, "generation": {strconv.FormatUint(generation, 10)}}
	var res Result
	status, err := t.call(context.Background(), p, http.MethodGet, "/trunk/v1/calls/"+callID+"/probe?"+q.Encode(), nil, &res, controlDeadline)
	t.mu.Lock()
	defer t.mu.Unlock()
	cur := t.entries[callID]
	if cur == nil || cur.generation != generation || cur.owner != owner {
		return
	}
	cur.busy = false
	if err != nil || status != http.StatusOK || cur.state != state || res.Generation != generation {
		return // temporary or not a reply to this probe: probe again
	}
	switch {
	case res.OwnerInstanceID != owner:
		// Possibly a restart; only a verified hello settles on that.
		go t.hello(p)
	case res.Membership == "unknown" || res.Membership == "departed":
		t.settledLocked(cur, "probe: "+res.Membership)
	case state == closing:
		// Still invited or connected at the owner: the terminal hangup was
		// lost. Send it again; it is idempotent there.
		go t.sendHangup(callID, generation, owner, p, cur.vn)
	}
}
