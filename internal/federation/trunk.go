package federation

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/alpenlogic/number-five/internal/address"
	"github.com/alpenlogic/number-five/internal/protocol"
)

// Engine is the call store's side of a trunk: owner methods for calls this
// switch owns and home primitives lending its own subscribers' counters.
type Engine interface {
	AnswerRemote(id, vn string, generation uint64) (protocol.Status, error)
	EndRemote(id, vn string, generation uint64) (protocol.Status, error)
	CheckRemote(id, vn string, generation uint64) error
	Probe(id, vn string) string
	Status(id, vn string) (protocol.Status, error)
	Speak(id, vn string, m protocol.Message) (protocol.Event, error)
	Events(ctx context.Context, id, vn string, after uint64, wait time.Duration) (protocol.Events, error)
	Abandon(id, caller, cause string)
	AdmitRemoteOffer(vn, key string) error
	SettleRemoteOffer(vn, key string)
	ReserveRemoteSlot(vn string) error
	ReleaseRemoteSlot(vn string)
	// UnansweredRemote ends a call this switch owns whose remote callee's
	// home settled the ring unanswered; ended is false if the call is
	// already ending for another reason.
	UnansweredRemote(id, vn string, generation uint64, d *protocol.MessageDeposit) (st protocol.Status, ended bool, err error)
	// DepositRing leaves an unanswered ring's message for a local callee
	// as the caller's note; RecordMissed records the missed call, once per
	// Call ID however often it is retried. RefuseBusy does both for a busy
	// refusal and returns the busy error to give the owner.
	DepositRing(caller, callee string, m *protocol.DialMessage) *protocol.MessageDeposit
	RecordMissed(caller, callee, callID, reason string) error
	RefuseBusy(caller, callee string, m *protocol.DialMessage) error
}

// Options are what a trunk needs from the rest of the switch.
type Options struct {
	SwitchID, InstanceID string
	Profile              Profile
	Engine               Engine
	// Known reports whether a local VN is in service.
	Known func(context.Context, string) (bool, error)
	// ErrorFor maps an engine error to its HTTP status and body.
	ErrorFor func(error) (int, protocol.APIError)
	// Intercept is the not-in-service message.
	Intercept string
	// Note stores a note a peer forwards for a local VN, as a local sender's
	// note is stored; nil, on a switch without notes, refuses them.
	Note func(source string, r protocol.ContactRequest) (protocol.ContactMessage, error)
	// Log receives rate-limited, metadata-only lines.
	Log io.Writer
	now func() time.Time
}

// Bounds from §12.
const (
	controlDeadline   = 5 * time.Second
	maxInFlight       = 64
	maxIdle           = 8
	envelopeBytes     = 64 << 10
	offerHorizon      = 10 * time.Second
	maxClockSkew      = 30 * time.Second
	tombstoneTTL      = 10 * time.Minute
	helloInterval     = 5 * time.Minute
	offerProbeEvery   = 60 * time.Second
	answerRetryFor    = 30 * time.Second
	cancelTries       = 5
	departureTries    = 5
	maxInbound        = 64  // concurrent requests a peer may have here
	maxBackground     = 16  // cancel and departure deliveries per peer
	maxIDBytes        = 128 // Call, instance and request identifiers
	tombstoneFactor   = 4
	closingProbeFirst = 5 * time.Second
	closingProbeMax   = 60 * time.Second
	// ringHeadStart brings the home's ring deadline ahead of the owner's,
	// so the home normally decides; correctness never depends on it.
	ringHeadStart = 500 * time.Millisecond
)

type peer struct {
	cfg    Peer
	client *http.Client
	slots  chan struct{} // in-flight requests
	// inbound bounds the peer's concurrent requests here; background bounds
	// this switch's cancel and departure deliveries to it.
	inbound, background chan struct{}
	// Under Trunk.mu: the last verified hello's owner instance, whether the
	// peer is usable, when it was checked, and calls this switch owns with
	// a callee there.
	instance string
	usable   bool
	checked  time.Time
	owned    map[string]bool
	// offering holds calls whose offer has not yet returned: a ring report
	// for one is refused as offer_pending.
	offering map[string]bool
}

// Trunk is a switch's vtrunks: the server peers call, the clients it dials
// and the forwarding entries for its subscribers' calls owned elsewhere.
type Trunk struct {
	opt     Options
	cfg     Config
	cert    tls.Certificate
	peers   map[string]*peer // by switch ID
	byPin   map[string]string
	mu      sync.Mutex
	entries map[string]*entry           // forwarding entries by Call ID
	tombs   map[string]map[string]*tomb // per peer: settled Call IDs until expiry
	changed chan struct{}
	stop    chan struct{}
	// disclose adds this switch's classification and its own maintenance
	// and license notices to a status it owns before a peer relays it; the
	// subscriber REST server installs it.
	disclose atomic.Pointer[func(any) any]
	logMu    sync.Mutex
	logged   time.Time
	logs     int
}

// New loads the trunk certificate and prepares a client per peer.
func New(cfg Config, opt Options) (*Trunk, error) {
	if opt.now == nil {
		opt.now = time.Now
	}
	cert, err := tls.LoadX509KeyPair(cfg.CertFile, cfg.KeyFile)
	if err != nil {
		return nil, fmt.Errorf("trunk: %w", err)
	}
	t := &Trunk{opt: opt, cfg: cfg, cert: cert, peers: map[string]*peer{}, byPin: map[string]string{}, entries: map[string]*entry{}, tombs: map[string]map[string]*tomb{}, changed: make(chan struct{}), stop: make(chan struct{})}
	ids := []string{}
	for _, p := range cfg.Peers {
		ids = append(ids, p.SwitchID)
	}
	if e, ok := opt.Engine.(interface{ SetTrunkPeers([]string) }); ok {
		// Only these switches' VNs are remote; every other VN stays local.
		e.SetTrunkPeers(ids)
	}
	for _, p := range cfg.Peers {
		tr := &http.Transport{
			Proxy:                 nil,
			TLSClientConfig:       clientTLS(cert, p.SPKISHA256, opt.now),
			DialContext:           (&net.Dialer{Timeout: controlDeadline}).DialContext,
			TLSHandshakeTimeout:   controlDeadline,
			MaxIdleConnsPerHost:   maxIdle,
			MaxConnsPerHost:       maxInFlight,
			ResponseHeaderTimeout: 0, // per-request deadlines bound every exchange
			ForceAttemptHTTP2:     false,
		}
		client := &http.Client{Transport: tr, CheckRedirect: func(*http.Request, []*http.Request) error { return errors.New("trunk: redirects are refused") }}
		t.peers[p.SwitchID] = &peer{cfg: p, client: client, slots: make(chan struct{}, maxInFlight), inbound: make(chan struct{}, maxInbound), background: make(chan struct{}, maxBackground), owned: map[string]bool{}, offering: map[string]bool{}}
		t.byPin[p.SPKISHA256] = p.SwitchID
	}
	return t, nil
}

// SetDisclose installs the subscriber REST server's status disclosure.
func (t *Trunk) SetDisclose(f func(any) any) { t.disclose.Store(&f) }

// Listener wraps a listener with the pinned mTLS server configuration.
func (t *Trunk) Listener(l net.Listener) net.Listener {
	return tls.NewListener(l, serverTLS(t.cert, t.byPin, t.opt.now))
}

// Run checks peers and forwarding entries until Close.
func (t *Trunk) Run() {
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		select {
		case <-t.stop:
			return
		case <-tick.C:
			t.maintain()
		}
	}
}

// Close stops background work.
func (t *Trunk) Close() { close(t.stop) }

func (t *Trunk) logf(format string, args ...any) {
	if t.opt.Log == nil {
		return
	}
	t.logMu.Lock()
	defer t.logMu.Unlock()
	now := t.opt.now()
	if now.Sub(t.logged) > time.Minute {
		t.logged, t.logs = now, 0
	}
	if t.logs++; t.logs <= 60 {
		fmt.Fprintf(t.opt.Log, "trunk: "+format+"\n", args...)
	}
}

func (t *Trunk) notify() {
	close(t.changed)
	t.changed = make(chan struct{})
}

// Changed is closed at the next change to forwarded invitations.
func (t *Trunk) Changed() <-chan struct{} {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.changed
}

// prefix is a VN's switch ID.
func prefix(vn string) string {
	id, _, _ := address.ParseVN(vn)
	return id
}

// Routes reports whether a configured peer is vn's home.
func (t *Trunk) Routes(vn string) bool {
	return t.peers[prefix(vn)] != nil
}

// --- client side ---

// errTransport is an ambiguous result: no definite answer from the peer.
// errNotSent and errCongested are the provable cases within it: nothing
// reached the peer.
var (
	errTransport = errors.New(CodeUnavailable)
	errNotSent   = fmt.Errorf("%w: not sent", errTransport)
	errCongested = fmt.Errorf("%w: at the in-flight bound", errNotSent)
)

// call sends one trunk request and decodes a JSON reply into out. A
// non-2xx reply decodes into a Result's Error; transport failures are
// errTransport, or errNotSent when the request's headers were never
// written, so the peer cannot have acted on it.
func (t *Trunk) call(ctx context.Context, p *peer, method, path string, body, out any, deadline time.Duration) (int, error) {
	select {
	case p.slots <- struct{}{}:
	default:
		return 0, errCongested
	}
	defer func() { <-p.slots }()
	ctx, cancel := context.WithTimeout(ctx, deadline)
	defer cancel()
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return 0, err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(p.cfg.URL, "/")+path, rd)
	if err != nil {
		return 0, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	var wrote atomic.Bool
	req = req.WithContext(httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{WroteHeaders: func() { wrote.Store(true) }}))
	resp, err := p.client.Do(req)
	if err != nil {
		if !wrote.Load() {
			return 0, errNotSent
		}
		return 0, errTransport
	}
	defer resp.Body.Close()
	limit := int64(t.opt.Profile.ReplayWindowBytes + envelopeBytes)
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil || int64(len(data)) > limit {
		return 0, errTransport
	}
	if out != nil && len(data) > 0 {
		if err := json.Unmarshal(data, out); err != nil {
			return 0, errTransport
		}
	}
	return resp.StatusCode, nil
}

// hello verifies a peer, marking it usable or not, and reports whether its
// owner instance changed since the last verified hello.
func (t *Trunk) hello(p *peer) {
	var h Hello
	status, err := t.call(context.Background(), p, http.MethodGet, "/trunk/v1/hello", nil, &h, controlDeadline)
	now := t.opt.now()
	reason := ""
	switch {
	case err != nil || status != http.StatusOK:
		reason = "unreachable"
	case h.SwitchID != p.cfg.SwitchID:
		reason = "switch ID mismatch"
	case h.TrunkVersion != TrunkVersion || h.ProtocolVersion != 3:
		reason = "version mismatch"
	case !capable(h.Capabilities):
		reason = "capabilities mismatch"
	case h.InstanceID == "":
		reason = "no instance ID"
	case h.Now.Sub(now) > maxClockSkew || now.Sub(h.Now) > maxClockSkew:
		reason = "clock skew"
	case h.Profile != t.opt.Profile:
		reason = "profile mismatch"
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	p.checked = now
	if reason != "" {
		if p.usable {
			t.logf("peer %s unusable: %s", p.cfg.SwitchID, reason)
		}
		p.usable = false
		return
	}
	if p.instance != "" && p.instance != h.InstanceID {
		t.logf("peer %s restarted", p.cfg.SwitchID)
		t.ownerRestarted(p.cfg.SwitchID, p.instance)
	}
	p.instance, p.usable = h.InstanceID, true
}

// capable reports whether a peer's hello lists exactly what this switch
// speaks: messages is required, and nothing unknown is accepted, so old and
// new switches are unusable to each other in both directions.
func capable(caps []string) bool {
	return len(caps) == 1 && caps[0] == CapMessages
}

// ready returns a usable peer, checking it first if it is stale.
func (t *Trunk) ready(switchID string) (*peer, string, bool) {
	p := t.peers[switchID]
	if p == nil {
		return nil, "", false
	}
	t.mu.Lock()
	stale := !p.usable || t.opt.now().Sub(p.checked) > helloInterval
	t.mu.Unlock()
	if stale {
		t.hello(p)
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return p, p.instance, p.usable
}

// --- owner side: dialing a remote callee ---

// Offer rings a remote callee for a call this switch just created, for ring
// and with the dial's message, which the callee's home deposits if the ring
// goes unanswered. It returns 0 on success, or the status and body to give
// the caller, after which the caller's REST layer abandons the call before
// answering it.
func (t *Trunk) Offer(ctx context.Context, st protocol.Status, callerName string, ring time.Duration, m *protocol.DialMessage) (int, *protocol.APIError) {
	p, _, ok := t.ready(prefix(st.Callee))
	if !ok {
		return http.StatusServiceUnavailable, &protocol.APIError{Code: CodeUnavailable}
	}
	t.mu.Lock()
	if len(p.owned)+t.forwardedLocked(p.cfg.SwitchID) >= p.cfg.MaxCalls {
		t.mu.Unlock()
		return http.StatusServiceUnavailable, &protocol.APIError{Code: CodeCongestion}
	}
	p.owned[st.CallID], p.offering[st.CallID] = true, true
	t.mu.Unlock()
	o := Offer{CallID: st.CallID, OwnerInstanceID: t.opt.InstanceID, CallerVN: st.Caller, CallerName: callerName, CalleeVN: st.Callee, NotAfter: t.opt.now().Add(offerHorizon), RingMs: ring.Milliseconds(), Message: m}
	var r Result
	status, err := t.call(ctx, p, http.MethodPost, "/trunk/v1/offers", o, &r, controlDeadline)
	t.mu.Lock()
	delete(p.offering, st.CallID)
	if err == nil && status == http.StatusCreated {
		t.mu.Unlock()
		return 0, nil
	}
	delete(p.owned, st.CallID)
	t.mu.Unlock()
	switch {
	case errors.Is(err, errCongested):
		return http.StatusServiceUnavailable, &protocol.APIError{Code: CodeCongestion}
	case errors.Is(err, errNotSent):
		// Nothing reached the home: as for a peer known to be unusable.
		return http.StatusServiceUnavailable, &protocol.APIError{Code: CodeUnavailable}
	}
	if err != nil {
		// Ambiguous: the home may hold the offer, and with a short ring may
		// already have deposited its message. Cancel it, boundedly.
		t.spawn(p, "cancel of "+st.CallID, func() { t.cancel(p, st.CallID) })
		e := &protocol.APIError{Code: CodeUnavailable}
		if m != nil {
			e.MessageDeposit, e.MessageID = &protocol.MessageDeposit{Outcome: protocol.DepositUnknown}, m.MessageID
		}
		return http.StatusServiceUnavailable, e
	}
	if r.Error == nil {
		r.Error = &protocol.APIError{Code: CodeUnavailable}
	}
	return status, r.Error
}

func (t *Trunk) cancel(p *peer, callID string) {
	delay := time.Second
	for range cancelTries {
		status, err := t.call(context.Background(), p, http.MethodDelete, "/trunk/v1/offers/"+callID+"?ownerInstanceId="+t.opt.InstanceID, nil, nil, controlDeadline)
		if err == nil && status/100 == 2 {
			return
		}
		select {
		case <-t.stop:
			return
		case <-time.After(delay):
		}
		delay *= 2
	}
	t.logf("cancel of %s to %s unconfirmed; the home's probe settles it", callID, p.cfg.SwitchID)
}

// spawn runs a background delivery to a peer within its bound; when the
// bound is full the delivery is dropped and logged, and the peer's probes
// settle the call instead.
func (t *Trunk) spawn(p *peer, what string, f func()) {
	select {
	case p.background <- struct{}{}:
		go func() {
			defer func() { <-p.background }()
			f()
		}()
	default:
		t.logf("%s to %s dropped: background deliveries at their bound", what, p.cfg.SwitchID)
	}
}

// offerPending reports whether callID's offer to p has not yet returned.
func (t *Trunk) offerPending(p *peer, callID string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return p.offering[callID]
}

// EndRing tells a remote callee's home that a call this switch owns ended
// before the callee connected, and returns what the home did with the ring:
// its deposit, and ok if the home settled it unanswered. The store calls it
// outside its locks, while the call is ending, and waits for one exchange.
// Without a definite reply, background retries continue the departure.
func (t *Trunk) EndRing(callID, vn, reason string, generation uint64) (*protocol.MessageDeposit, bool) {
	p := t.peers[prefix(vn)]
	if p == nil {
		return nil, false
	}
	t.mu.Lock()
	delete(p.owned, callID)
	t.mu.Unlock()
	d := Departure{CallID: callID, OwnerInstanceID: t.opt.InstanceID, VN: vn, Generation: generation, Reason: reason, Unanswered: true}
	var r Result
	status, err := t.call(context.Background(), p, http.MethodPost, "/trunk/v1/departures", d, &r, controlDeadline)
	if err != nil || status/100 != 2 {
		t.spawn(p, "departure of "+vn, func() { t.deliver(p, d) })
		return nil, false
	}
	return r.MessageDeposit, r.Disposition == DispositionUnanswered
}

// Departed tells a remote callee's home it is gone, with bounded retries.
// The store calls it outside its locks.
func (t *Trunk) Departed(callID, vn, reason string, generation uint64) {
	p := t.peers[prefix(vn)]
	if p == nil {
		return
	}
	t.mu.Lock()
	delete(p.owned, callID)
	t.mu.Unlock()
	d := Departure{CallID: callID, OwnerInstanceID: t.opt.InstanceID, VN: vn, Generation: generation, Reason: reason}
	t.spawn(p, "departure of "+vn, func() { t.deliver(p, d) })
}

func (t *Trunk) deliver(p *peer, d Departure) {
	delay := time.Second
	for range departureTries {
		status, err := t.call(context.Background(), p, http.MethodPost, "/trunk/v1/departures", d, nil, controlDeadline)
		if err == nil && status/100 == 2 {
			return
		}
		select {
		case <-t.stop:
			return
		case <-time.After(delay):
		}
		delay *= 2
	}
	t.logf("departure of %s from %s unconfirmed; the home's probe settles it", d.VN, d.CallID)
}
