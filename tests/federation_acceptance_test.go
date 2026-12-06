package tests

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alpenlogic/number-five/internal/address"
	"github.com/alpenlogic/number-five/internal/calls"
	"github.com/alpenlogic/number-five/internal/federation"
	"github.com/alpenlogic/number-five/internal/protocol"
	"github.com/alpenlogic/number-five/internal/transport/rest"
)

// These isolated HTTP/TLS fixtures use no running switch, account credentials,
// agent processes or experiment budget. Assertions exercise subscriber behavior
// across two independently owned engines, not federation's private table layout.
type federationFault struct {
	handle func(http.ResponseWriter, *http.Request) bool
}

type federationRuntime struct {
	store *calls.Store
	trunk *federation.Trunk
	api   http.Handler
	once  sync.Once
}

func (r *federationRuntime) close() {
	r.once.Do(func() { r.trunk.Close(); _ = r.store.Close() })
}

type federationSide struct {
	id, cert, key, pin string
	vns                []string
	tokens             map[string]string
	listener           net.Listener
	api                *httptest.Server
	current            atomic.Pointer[federationRuntime]
	fault              atomic.Pointer[federationFault]
	notify             atomic.Bool
}

func federationCertificate(t *testing.T) (string, string, string) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, pub, priv)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	key, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	cf, kf := filepath.Join(dir, "trunk.crt"), filepath.Join(dir, "trunk.key")
	if err := os.WriteFile(cf, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(kf, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: key}), 0600); err != nil {
		t.Fatal(err)
	}
	return cf, kf, federation.Pin(cert)
}

func newFederationSide(t *testing.T) *federationSide {
	t.Helper()
	id, err := address.NewSwitchID()
	if err != nil {
		t.Fatal(err)
	}
	s := &federationSide{id: id, tokens: map[string]string{}}
	for i := range 3 {
		sub, err := address.NewSubscriber()
		if err != nil {
			t.Fatal(err)
		}
		vn := address.VN(id, sub)
		s.vns = append(s.vns, vn)
		s.tokens[vn] = fmt.Sprintf("fixture-%d", i)
	}
	s.cert, s.key, s.pin = federationCertificate(t)
	s.listener, err = net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.listener.Close() })
	s.notify.Store(true)
	return s
}

func startFederationRuntime(t *testing.T, s, peer *federationSide, lease time.Duration, maxCalls int, instance string) *federationRuntime {
	t.Helper()
	store, err := calls.New(calls.Config{
		Directory: t.TempDir(), SwitchID: s.id, InstanceID: instance,
		ParticipantLease: lease, MaxMessageBytes: 4096,
		ActiveCallLimit: func(context.Context, string) (int, error) { return 1, nil },
		RemoteDeparture: func(d calls.RemoteDeparture) {
			if r := s.current.Load(); r != nil && s.notify.Load() {
				r.trunk.Departed(d.CallID, d.VN, d.Reason, d.Generation)
			}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	cfg := federation.Config{Address: s.listener.Addr().String(), CertFile: s.cert, KeyFile: s.key,
		Peers: []federation.Peer{{SwitchID: peer.id, URL: "https://" + peer.listener.Addr().String(), SPKISHA256: peer.pin, MaxCalls: maxCalls}}}
	if err := cfg.Validate(s.id, "private"); err != nil {
		t.Fatal(err)
	}
	profile := federation.Profile{NetworkType: "private", DevelopmentTracing: calls.DevelopmentTracing,
		ParticipantLeaseMs: lease.Milliseconds(), MaxWaitMs: 4000, MaxMessageBytes: store.MaxMessageBytes(),
		ReplayWindowBytes: store.ReplayWindowBytes(), RetryWindowMs: store.RetryWindow().Milliseconds()}
	trunk, err := federation.New(cfg, federation.Options{SwitchID: s.id, InstanceID: instance, Engine: store, Profile: profile,
		Known:    func(_ context.Context, vn string) (bool, error) { _, ok := s.tokens[vn]; return ok, nil },
		ErrorFor: rest.ErrorFor, Intercept: rest.Intercept})
	if err != nil {
		t.Fatal(err)
	}
	r := &federationRuntime{store: store, trunk: trunk}
	r.api = (&rest.Server{Store: store, Credentials: s.tokens, MaxBody: 1 << 20, MaxWait: 4 * time.Second, NetworkType: "private", Trunk: trunk}).Handler()
	s.current.Store(r)
	go trunk.Run()
	t.Cleanup(r.close)
	return r
}

func federationPair(t *testing.T, lease time.Duration, maxCalls int) (*federationSide, *federationSide) {
	t.Helper()
	a, b := newFederationSide(t), newFederationSide(t)
	for _, p := range [][2]*federationSide{{a, b}, {b, a}} {
		s, peer := p[0], p[1]
		r := startFederationRuntime(t, s, peer, lease, maxCalls, "first-"+s.id)
		server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			if fault := s.fault.Load(); fault != nil && fault.handle(w, req) {
				return
			}
			s.current.Load().trunk.Handler().ServeHTTP(w, req)
		}), ReadHeaderTimeout: time.Second}
		go func() { _ = server.Serve(r.trunk.Listener(s.listener)) }()
		t.Cleanup(func() { _ = server.Close() })
		s.api = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) { s.current.Load().api.ServeHTTP(w, req) }))
		t.Cleanup(s.api.Close)
	}
	return a, b
}

func (s *federationSide) request(t *testing.T, vn, method, path string, body, out any) int {
	t.Helper()
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, s.api.URL+path, rd)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+s.tokens[vn])
	client := &http.Client{Timeout: 8 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if out != nil {
		if err := json.Unmarshal(data, out); err != nil {
			t.Fatalf("%s %s: status %d: %v", method, path, resp.StatusCode, err)
		}
	}
	return resp.StatusCode
}

func establishFederation(t *testing.T, a, b *federationSide) protocol.Status {
	t.Helper()
	var call, answered protocol.Status
	if got := a.request(t, a.vns[0], "POST", "/calls", protocol.Dial{DestinationVN: b.vns[0]}, &call); got != 200 {
		t.Fatalf("dial status %d", got)
	}
	if got := b.request(t, b.vns[0], "POST", "/calls/"+call.CallID+"/answer", nil, &answered); got != 200 {
		t.Fatalf("answer status %d", got)
	}
	return answered
}

func federationEventually(t *testing.T, label string, limit time.Duration, check func() bool) {
	t.Helper()
	deadline := time.Now().Add(limit)
	for {
		if check() {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out: %s", label)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func keepFederationCallerAlive(t *testing.T, a *federationSide, id string) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		tick := time.NewTicker(100 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				_, _ = a.current.Load().store.Status(id, a.vns[0])
			}
		}
	}()
	t.Cleanup(func() { cancel(); <-done })
}

func TestFederationAcceptanceRemoteConnectionDisclosesPolicy(t *testing.T) {
	a, b := federationPair(t, 10*time.Second, 2)
	call := establishFederation(t, a, b)
	if call.NetworkType != "private" {
		t.Errorf("remote answer networkType = %q; need owning switch policy", call.NetworkType)
	}
	var status protocol.Status
	if got := b.request(t, b.vns[0], "GET", "/calls/"+call.CallID, nil, &status); got != 200 {
		t.Fatalf("status %d", got)
	}
	if status.NetworkType != "private" {
		t.Errorf("forwarded status networkType = %q", status.NetworkType)
	}
	if _, err := b.current.Load().store.Status(call.CallID, b.vns[0]); !errors.Is(err, calls.ErrNotFound) {
		t.Errorf("remote home owns a shadow call: %v", err)
	}
}

func TestFederationAcceptanceLongPollOutlivesLease(t *testing.T) {
	a, b := federationPair(t, time.Second, 2)
	call := establishFederation(t, a, b)
	keepFederationCallerAlive(t, a, call.CallID)
	var events protocol.Events
	path := fmt.Sprintf("/calls/%s/events?after=%d&waitMs=2500", call.CallID, call.LastSequence)
	if got := b.request(t, b.vns[0], "GET", path, nil, &events); got != 200 {
		t.Fatalf("parked read status %d", got)
	}
	if events.Ended {
		t.Fatal("home expired a remote participant while its authorized long poll was in flight")
	}
	if got := b.request(t, b.vns[0], "GET", "/calls/"+call.CallID, nil, nil); got != 200 {
		t.Fatalf("healthy call after parked read: %d", got)
	}
}

func TestFederationAcceptanceCapacityCountsBothDirections(t *testing.T) {
	a, b := federationPair(t, 10*time.Second, 1)
	_ = establishFederation(t, a, b)
	var refusal protocol.APIError
	status := b.request(t, b.vns[1], "POST", "/calls", protocol.Dial{DestinationVN: a.vns[1]}, &refusal)
	if status != 503 || refusal.Code != federation.CodeCongestion {
		t.Fatalf("second call in opposite direction bypassed shared maxCalls: status=%d code=%q", status, refusal.Code)
	}
}

func TestFederationAcceptanceLostHangupBeforeAnswerRecovers(t *testing.T) {
	a, b := federationPair(t, 10*time.Second, 2)
	var call protocol.Status
	if got := a.request(t, a.vns[0], "POST", "/calls", protocol.Dial{DestinationVN: b.vns[0]}, &call); got != 200 {
		t.Fatalf("dial %d", got)
	}
	keepFederationCallerAlive(t, a, call.CallID)
	var lost atomic.Bool
	a.fault.Store(&federationFault{handle: func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method == "DELETE" && strings.Contains(r.URL.Path, "/participants/") && lost.CompareAndSwap(false, true) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(503)
			_ = json.NewEncoder(w).Encode(federation.Result{Error: &protocol.APIError{Code: federation.CodeUnavailable}})
			return true
		}
		return false
	}})
	if got := b.request(t, b.vns[0], "DELETE", "/calls/"+call.CallID+"/participants/me", nil, nil); got != 200 {
		t.Fatalf("hangup %d", got)
	}
	federationEventually(t, "first hangup fault exercised", time.Second, lost.Load)
	federationEventually(t, "terminal hangup retried after transient loss", 8*time.Second, func() bool { return a.current.Load().store.Probe(call.CallID, b.vns[0]) == "unknown" })
	federationEventually(t, "home invitation released", time.Second, func() bool { return !b.current.Load().trunk.Forwards(call.CallID, b.vns[0]) })
}

func TestFederationAcceptancePartitionRetainsSlotUntilRecovery(t *testing.T) {
	a, b := federationPair(t, time.Second, 2)
	call := establishFederation(t, a, b)
	keepFederationCallerAlive(t, a, call.CallID)
	block := &federationFault{handle: func(w http.ResponseWriter, r *http.Request) bool { w.WriteHeader(503); return true }}
	a.fault.Store(block)
	b.fault.Store(block)
	federationEventually(t, "owner lease ends partitioned call", 4*time.Second, func() bool { return a.current.Load().store.Probe(call.CallID, b.vns[0]) == "unknown" })
	if !b.current.Load().trunk.Forwards(call.CallID, b.vns[0]) {
		t.Fatal("unconfirmed home reservation released during partition")
	}
	var busy protocol.APIError
	if got := b.request(t, b.vns[1], "POST", "/calls", protocol.Dial{DestinationVN: b.vns[0]}, &busy); got != 409 || busy.Code != "busy" {
		t.Fatalf("partition lost admission reservation: %d %q", got, busy.Code)
	}
	a.fault.Store(nil)
	b.fault.Store(nil)
	federationEventually(t, "recovery confirms release", 8*time.Second, func() bool { return !b.current.Load().trunk.Forwards(call.CallID, b.vns[0]) })
	if got := b.request(t, b.vns[0], "GET", "/calls/"+call.CallID, nil, nil); got != 404 {
		t.Fatalf("old call resumed after recovery: %d", got)
	}
}

func TestFederationAcceptanceOwnerRestartDoesNotRestoreCall(t *testing.T) {
	a, b := federationPair(t, time.Second, 2)
	call := establishFederation(t, a, b)
	a.notify.Store(false)
	a.current.Load().close()
	startFederationRuntime(t, a, b, time.Second, 2, "replacement-"+a.id)
	federationEventually(t, "new owner instance releases old home reservation", 8*time.Second, func() bool { return !b.current.Load().trunk.Forwards(call.CallID, b.vns[0]) })
	if got := a.request(t, a.vns[0], "GET", "/calls/"+call.CallID, nil, nil); got != 404 {
		t.Fatalf("owner recovered old live call: %d", got)
	}
}

func federationPeerClient(t *testing.T, as, to *federationSide) *http.Client {
	t.Helper()
	cert, err := tls.LoadX509KeyPair(as.cert, as.key)
	if err != nil {
		t.Fatal(err)
	}
	transport := &http.Transport{TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{cert}, InsecureSkipVerify: true,
		VerifyConnection: func(cs tls.ConnectionState) error {
			if len(cs.PeerCertificates) == 0 || federation.Pin(cs.PeerCertificates[0]) != to.pin {
				return errors.New("unexpected fixture peer")
			}
			return nil
		}}}
	t.Cleanup(transport.CloseIdleConnections)
	return &http.Client{Transport: transport, Timeout: 3 * time.Second}
}

func TestFederationAcceptanceTombstonePressurePreservesSettlement(t *testing.T) {
	a, b := federationPair(t, 10*time.Second, 1)
	client := federationPeerClient(t, a, b)
	call := func(method, path string, body any) int {
		t.Helper()
		var rd io.Reader
		if body != nil {
			data, err := json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
			rd = bytes.NewReader(data)
		}
		req, err := http.NewRequest(method, "https://"+b.listener.Addr().String()+path, rd)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		_, _ = io.Copy(io.Discard, resp.Body)
		return resp.StatusCode
	}
	id := fmt.Sprintf("%032x", 1)
	offer := federation.Offer{CallID: id, OwnerInstanceID: "first-" + a.id, CallerVN: a.vns[0], CalleeVN: b.vns[0], NotAfter: time.Now().Add(10 * time.Second), RingMs: 30000}
	if got := call("POST", "/trunk/v1/offers", offer); got != 201 {
		t.Fatalf("initial offer %d", got)
	}
	for i := 2; i <= 4; i++ {
		if got := call("DELETE", fmt.Sprintf("/trunk/v1/offers/%032x?ownerInstanceId=first-%s", i, a.id), nil); got != 200 {
			t.Fatalf("cancel %d: %d", i, got)
		}
	}
	if got := call("DELETE", fmt.Sprintf("/trunk/v1/offers/%032x?ownerInstanceId=first-%s", 5, a.id), nil); got != 503 {
		t.Fatalf("unknown cancel exceeded tombstone cap: %d", got)
	}
	if got := call("DELETE", "/trunk/v1/offers/"+id+"?ownerInstanceId=first-"+a.id, nil); got != 200 {
		t.Fatalf("known settlement refused at capacity: %d", got)
	}
	if got := call("POST", "/trunk/v1/offers", offer); got != 409 {
		t.Fatalf("pressure lost settled offer tombstone: %d", got)
	}
}

func TestFederationAcceptanceStaleProbeCannotReleaseReservation(t *testing.T) {
	a, b := federationPair(t, 10*time.Second, 2)
	call := establishFederation(t, a, b)
	var probed atomic.Bool
	a.fault.Store(&federationFault{handle: func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method == "DELETE" && strings.Contains(r.URL.Path, "/participants/") {
			w.WriteHeader(503)
			return true
		}
		if strings.HasSuffix(r.URL.Path, "/probe") {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(federation.Result{OwnerInstanceID: "first-" + a.id, Generation: 0, Membership: "departed"})
			probed.Store(true)
			return true
		}
		return false
	}})
	b.request(t, b.vns[0], "DELETE", "/calls/"+call.CallID+"/participants/me", nil, nil)
	federationEventually(t, "stale generation probe received", 3*time.Second, probed.Load)
	for deadline := time.Now().Add(250 * time.Millisecond); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if !b.current.Load().trunk.Forwards(call.CallID, b.vns[0]) {
			t.Fatal("stale generation probe released the current reservation without confirmation")
		}
	}
}

func TestFederationAcceptanceStaleHangupDoesNotFenceNewGeneration(t *testing.T) {
	a, b := federationPair(t, 10*time.Second, 2)
	var call protocol.Status
	if got := a.request(t, a.vns[0], "POST", "/calls", protocol.Dial{DestinationVN: b.vns[0]}, &call); got != 200 {
		t.Fatalf("dial %d", got)
	}
	owner := a.current.Load().store
	if _, err := owner.AnswerRemote(call.CallID, b.vns[0], 2); err != nil {
		t.Fatal(err)
	}
	if _, err := owner.EndRemote(call.CallID, b.vns[0], 1); !errors.Is(err, calls.ErrConflict) {
		t.Fatalf("stale generation hangup must be refused; got %v", err)
	}
	if got := owner.Probe(call.CallID, b.vns[0]); got != "connected" {
		t.Fatalf("stale cleanup disconnected current generation: %q", got)
	}
}

func TestFederationAcceptanceIncomingOfferRequiresMatchingProfile(t *testing.T) {
	a, b := federationPair(t, 10*time.Second, 2)
	a.fault.Store(&federationFault{handle: func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path != "/trunk/v1/hello" {
			return false
		}
		store := a.current.Load().store
		profile := federation.Profile{NetworkType: "private", DevelopmentTracing: calls.DevelopmentTracing,
			ParticipantLeaseMs: store.ParticipantLease().Milliseconds(), MaxWaitMs: 5000,
			MaxMessageBytes: store.MaxMessageBytes(), ReplayWindowBytes: store.ReplayWindowBytes(), RetryWindowMs: store.RetryWindow().Milliseconds()}
		_ = json.NewEncoder(w).Encode(federation.Hello{SwitchID: a.id, InstanceID: "first-" + a.id, TrunkVersion: 1, ProtocolVersion: 3,
			Capabilities: []string{}, Now: time.Now(), Profile: profile})
		return true
	}})
	offer := federation.Offer{CallID: fmt.Sprintf("%032x", 100), OwnerInstanceID: "first-" + a.id,
		CallerVN: a.vns[0], CalleeVN: b.vns[0], NotAfter: time.Now().Add(10 * time.Second), RingMs: 30000}
	data, err := json.Marshal(offer)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := federationPeerClient(t, a, b).Post("https://"+b.listener.Addr().String()+"/trunk/v1/offers", "application/json", bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 == 2 {
		t.Fatalf("pinned peer with incompatible hello created incoming invitation: %d", resp.StatusCode)
	}
	if got := b.current.Load().trunk.Invitations(b.vns[0]); len(got) != 0 {
		t.Fatal("unverified-profile offer published an invitation")
	}
}

func TestFederationAcceptanceOwnerMaintenanceStatusFallback(t *testing.T) {
	a, b := federationPair(t, 10*time.Second, 2)
	call := establishFederation(t, a, b)
	notice, err := a.current.Load().store.Announce(30*time.Second, time.Minute, "fixture maintenance")
	if err != nil {
		t.Fatal(err)
	}
	var status protocol.Status
	if got := b.request(t, b.vns[0], "GET", "/calls/"+call.CallID, nil, &status); got != 200 {
		t.Fatalf("forwarded status %d", got)
	}
	if status.Maintenance == nil || status.Maintenance.Hash != notice.Hash {
		t.Fatal("remote participant cannot verify owner's maintenance warning against call-status fallback")
	}
}

func TestFederationAcceptanceWithoutATrunkEveryKnownNumberIsLocal(t *testing.T) {
	// Known numbers whose prefix differs from the switch's own ID: with no
	// trunk configured they must still be local.
	id, err := address.NewSwitchID()
	if err != nil {
		t.Fatal(err)
	}
	a := "d7q2m9x4d1f8a:00000000-0000-4000-8000-000000000001"
	b := "d7q2m9x4d1f8a:00000000-0000-4000-8000-000000000002"
	store, err := calls.New(calls.Config{Directory: t.TempDir(), SwitchID: id, InstanceID: "no-trunk-demo", MaxMessageBytes: 4096,
		ActiveCallLimit: func(context.Context, string) (int, error) { return 1, nil }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	s := &federationSide{vns: []string{a, b}, tokens: map[string]string{a: "fixture-demo-a", b: "fixture-demo-b"}}
	s.api = httptest.NewServer((&rest.Server{Store: store, Credentials: s.tokens, MaxBody: 1 << 20, MaxWait: time.Second, NetworkType: "private"}).Handler())
	t.Cleanup(s.api.Close)
	var call protocol.Status
	if got := s.request(t, a, "POST", "/calls", protocol.Dial{DestinationVN: b}, &call); got != 200 {
		t.Fatalf("demo dial %d", got)
	}
	var invitations []protocol.Status
	if got := s.request(t, b, "GET", "/invitations", nil, &invitations); got != 200 {
		t.Fatalf("demo invitations %d", got)
	}
	if len(invitations) != 1 || invitations[0].CallID != call.CallID {
		t.Errorf("known fixed demo callee lost its local invitation with trunk disabled: %d invitations", len(invitations))
	}
	var refusal protocol.APIError
	if got := s.request(t, a, "POST", "/calls", protocol.Dial{DestinationVN: b}, &refusal); got != 409 || refusal.Code != "call_limit_reached" {
		t.Errorf("fixed demo caller bypassed local active-call limit: status=%d code=%q", got, refusal.Code)
	}
}
