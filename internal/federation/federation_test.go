package federation_test

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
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
	"github.com/alpenlogic/number-five/internal/inbox"
	"github.com/alpenlogic/number-five/internal/protocol"
	"github.com/alpenlogic/number-five/internal/transport/rest"
)

// side is one switch in a two-switch test: its store, subscriber REST
// server, trunk and two subscribers with static credentials.
type side struct {
	id     string
	store  *calls.Store
	trunk  *federation.Trunk
	api    *httptest.Server
	vns    []string
	tokens map[string]string
	certs  [2]string // cert and key files
	pin    string
	ln     net.Listener
	limit  int
	notes  *inbox.Store
	// beforeNote, when set, runs as a forwarded note is stored here and may
	// fail it instead.
	beforeNote func() error
	// beforeMissed, when set, runs as a missed call is recorded here and
	// may fail it instead.
	beforeMissed func() error
	srv          *http.Server
	// instance overrides the switch's instance ID; stop stops its trunk and
	// listener once.
	instance string
	stop     func()
	// clock, when set, is the trunk's clock; wrap, when set, wraps its
	// trunk handler; after, when set, schedules the store's ring timers.
	clock *testClock
	wrap  func(http.Handler) http.Handler
	after func(time.Duration, func()) *time.Timer
}

// testClock is real time moved forward by advance, shared by both sides.
type testClock struct{ ahead atomic.Int64 }

func (c *testClock) now() time.Time { return time.Now().Add(time.Duration(c.ahead.Load())) }

func (c *testClock) advance(d time.Duration) { c.ahead.Add(int64(d)) }

func newVN(t *testing.T, id string) string {
	sub, err := address.NewSubscriber()
	if err != nil {
		t.Fatal(err)
	}
	return address.VN(id, sub)
}

func writeCert(t *testing.T, dir, name string) (string, string, string) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, pub, priv)
	if err != nil {
		t.Fatal(err)
	}
	cert, _ := x509.ParseCertificate(der)
	key, _ := x509.MarshalPKCS8PrivateKey(priv)
	cf, kf := filepath.Join(dir, name+".crt"), filepath.Join(dir, name+".key")
	os.WriteFile(cf, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600)
	os.WriteFile(kf, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: key}), 0o600)
	return cf, kf, federation.Pin(cert)
}

func newSide(t *testing.T, name string, limit int) *side {
	id, err := address.NewSwitchID()
	if err != nil {
		t.Fatal(err)
	}
	s := &side{id: id, tokens: map[string]string{}, limit: limit}
	for range 2 {
		vn := newVN(t, id)
		s.vns = append(s.vns, vn)
		s.tokens[vn] = "token-" + vn
	}
	dir := t.TempDir()
	s.certs[0], s.certs[1], s.pin = writeCert(t, dir, name)
	s.ln, err = net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// connect starts both switches with a trunk to each other.
func connect(t *testing.T, a, b *side, profile func(*federation.Profile)) {
	start(t, a, b, nil)
	start(t, b, a, profile)
}

// start runs s with a trunk to other, its profile changed by profile.
func start(t *testing.T, s, other *side, profile func(*federation.Profile)) {
	instance := s.instance
	if instance == "" {
		instance = "instance-" + s.id
	}
	var departed func(calls.RemoteDeparture)
	var endRing func(calls.RemoteDeparture) (*protocol.MessageDeposit, bool)
	store, err := calls.New(calls.Config{Directory: t.TempDir(), MaxMessageBytes: 4096, SwitchID: s.id, InstanceID: instance, ParticipantLease: 30 * time.Second,
		ActiveCallLimit: func(context.Context, string) (int, error) { return s.limit, nil },
		AfterFunc:       s.after,
		DepositDialMessage: func(caller, callee string, m protocol.DialMessage) (uint64, error) {
			n, err := s.notes.Post(caller, protocol.ContactRequest{DestinationVN: callee, MessageID: m.MessageID, Message: m.Message})
			return n.Sequence, err
		},
		MissedCall: func(caller, callee, callID, reason string) error {
			if s.beforeMissed != nil {
				if err := s.beforeMissed(); err != nil {
					return err
				}
			}
			_, err := s.notes.PostMissedCall(caller, callee, callID, reason)
			return err
		},
		BusyCall: func(caller, callee string) string {
			_, attempt, _ := s.notes.PostBusyCall(caller, callee)
			return attempt
		},
		RemoteDeparture: func(d calls.RemoteDeparture) { departed(d) },
		EndRemoteRing:   func(d calls.RemoteDeparture) (*protocol.MessageDeposit, bool) { return endRing(d) }})
	if err != nil {
		t.Fatal(err)
	}
	s.store = store
	t.Cleanup(func() { store.Close() })
	p := federation.Profile{NetworkType: "private", DevelopmentTracing: calls.DevelopmentTracing, ParticipantLeaseMs: store.ParticipantLease().Milliseconds(), MaxWaitMs: 5000, MaxMessageBytes: store.MaxMessageBytes(), ReplayWindowBytes: store.ReplayWindowBytes(), RetryWindowMs: store.RetryWindow().Milliseconds()}
	if profile != nil {
		profile(&p)
	}
	cfg := federation.Config{Address: s.ln.Addr().String(), CertFile: s.certs[0], KeyFile: s.certs[1], Peers: []federation.Peer{{SwitchID: other.id, URL: "https://" + other.ln.Addr().String(), SPKISHA256: other.pin, MaxCalls: 2}}}
	if err := cfg.Validate(s.id, "private"); err != nil {
		t.Fatal(err)
	}
	tokens := s.tokens
	notes, err := inbox.New(inbox.Config{Directory: t.TempDir(), MaxMessageBytes: 4096})
	if err != nil {
		t.Fatal(err)
	}
	s.notes = notes
	t.Cleanup(func() { notes.Close() })
	api := &rest.Server{Store: store, Inbox: notes, Credentials: s.tokens, MaxWait: 5 * time.Second, MaxBody: 1 << 20, NetworkType: "private"}
	side := s
	opt := federation.Options{SwitchID: s.id, InstanceID: instance, Profile: p, Engine: store,
		Known:    func(_ context.Context, vn string) (bool, error) { _, ok := tokens[vn]; return ok, nil },
		ErrorFor: rest.ErrorFor, Intercept: rest.Intercept,
		Note: func(source string, r protocol.ContactRequest) (protocol.ContactMessage, error) {
			if side.beforeNote != nil {
				if err := side.beforeNote(); err != nil {
					return protocol.ContactMessage{}, err
				}
			}
			return api.PostNote(source, r)
		}}
	if s.clock != nil {
		opt = federation.WithClock(opt, s.clock.now)
	}
	if os.Getenv("TRUNK_TEST_LOG") != "" {
		opt.Log = os.Stderr
	}
	tr, err := federation.New(cfg, opt)
	if err != nil {
		t.Fatal(err)
	}
	s.trunk = tr
	departed = func(d calls.RemoteDeparture) { tr.Departed(d.CallID, d.VN, d.Reason, d.Generation) }
	endRing = func(d calls.RemoteDeparture) (*protocol.MessageDeposit, bool) {
		return tr.EndRing(d.CallID, d.VN, d.Reason, d.Generation)
	}
	var h http.Handler = tr.Handler()
	if s.wrap != nil {
		h = s.wrap(h)
	}
	srv := &http.Server{Handler: h}
	s.srv = srv
	go srv.Serve(tr.Listener(s.ln))
	go tr.Run()
	var once sync.Once
	s.stop = func() { once.Do(func() { tr.Close(); srv.Close() }) }
	t.Cleanup(s.stop)
	api.Trunk = tr
	s.api = httptest.NewServer(api.Handler())
	t.Cleanup(s.api.Close)
}

// do makes a subscriber request and decodes the reply.
func (s *side) do(t *testing.T, vn, method, path string, body any, out any) int {
	t.Helper()
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, s.api.URL+path, rd)
	req.Header.Set("Authorization", "Bearer "+s.tokens[vn])
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	if out != nil {
		if err := json.Unmarshal(data, out); err != nil {
			t.Fatalf("%s %s: %d %s", method, path, resp.StatusCode, data)
		}
	}
	return resp.StatusCode
}

func code(t *testing.T, s *side, vn, method, path string, body any) (int, string) {
	t.Helper()
	var e protocol.APIError
	status := s.do(t, vn, method, path, body, &e)
	return status, e.Code
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatal("timed out waiting for " + what)
}

func TestCallAcrossTrunk(t *testing.T) {
	alpha, gamma := newSide(t, "alpha", 1), newSide(t, "gamma", 1)
	connect(t, alpha, gamma, nil)
	a, c := alpha.vns[0], gamma.vns[0]

	var st protocol.Status
	if status := alpha.do(t, a, "POST", "/calls", protocol.Dial{DestinationVN: c}, &st); status != 200 {
		t.Fatalf("dial: %d", status)
	}
	var ringing []protocol.Status
	gamma.do(t, c, "GET", "/invitations?waitMs=2000", nil, &ringing)
	if len(ringing) != 1 || ringing[0].CallID != st.CallID || ringing[0].Caller != a || ringing[0].NetworkType != "private" {
		t.Fatalf("invitations at the home: %+v", ringing)
	}
	var answered protocol.Status
	if status := gamma.do(t, c, "POST", "/calls/"+st.CallID+"/answer", nil, &answered); status != 200 || !answered.Connected[c] {
		t.Fatalf("answer: %d %+v", status, answered)
	}
	if answered.NetworkType != "private" {
		t.Fatalf("a forwarded answer lacks the switch's classification: %+v", answered)
	}
	var said protocol.Event
	if status := gamma.do(t, c, "POST", "/calls/"+st.CallID+"/messages", protocol.Message{Message: "hello from gamma", MessageID: "m1"}, &said); status != 200 {
		t.Fatalf("remote message: %d", status)
	}
	alpha.do(t, a, "POST", "/calls/"+st.CallID+"/messages", protocol.Message{Message: "hello from alpha", MessageID: "m2"}, nil)
	var evs protocol.Events
	gamma.do(t, c, "GET", fmt.Sprintf("/calls/%s/events?after=0&waitMs=1000", st.CallID), nil, &evs)
	var texts []string
	for _, e := range evs.Events {
		if e.Type == "MESSAGE" {
			texts = append(texts, e.Message)
		}
	}
	if strings.Join(texts, "|") != "hello from gamma|hello from alpha" {
		t.Fatalf("remote read: %v", texts)
	}
	// The remote callee's local slot is held: a local call to it is busy.
	if status, c2 := code(t, gamma, gamma.vns[1], "POST", "/calls", protocol.Dial{DestinationVN: c}); status != 409 || c2 != "busy" {
		t.Fatalf("local dial to a callee on a trunk call: %d %s", status, c2)
	}
	// Bridging is not carried.
	if status, c2 := code(t, alpha, a, "POST", "/calls/"+st.CallID+"/invitations", protocol.Invite{DestinationVN: alpha.vns[1], InvitationID: "i1"}); status != 403 || c2 != "federation_unsupported" {
		t.Fatalf("bridge into a trunk call: %d %s", status, c2)
	}
	// The remote callee hangs up: the call ends at the owner and the home
	// releases its slot once the owner confirms.
	gamma.do(t, c, "DELETE", "/calls/"+st.CallID+"/participants/me", nil, nil)
	eventually(t, "owner end", func() bool {
		// The caller may read the ended call until it goes idle; production
		// keeps no ended call, so there it is gone at once.
		var now protocol.Status
		code := alpha.do(t, a, "GET", "/calls/"+st.CallID, nil, &now)
		return code == 200 && now.Ended || code == 404 && !calls.DevelopmentTracing
	})
	eventually(t, "home release", func() bool {
		var s2 protocol.Status
		status := gamma.do(t, gamma.vns[1], "POST", "/calls", protocol.Dial{DestinationVN: c}, &s2)
		if status == 200 {
			gamma.do(t, gamma.vns[1], "DELETE", "/calls/"+s2.CallID+"/participants/me", nil, nil)
		}
		return status == 200
	})
}

func TestRemoteCallerHangupReleasesHome(t *testing.T) {
	alpha, gamma := newSide(t, "alpha", 1), newSide(t, "gamma", 1)
	connect(t, alpha, gamma, nil)
	a, c := alpha.vns[0], gamma.vns[0]
	var st protocol.Status
	alpha.do(t, a, "POST", "/calls", protocol.Dial{DestinationVN: c}, &st)
	gamma.do(t, c, "POST", "/calls/"+st.CallID+"/answer", nil, nil)
	alpha.do(t, a, "DELETE", "/calls/"+st.CallID+"/participants/me", nil, nil)
	eventually(t, "home release after the owner's departure notice", func() bool {
		return !gamma.trunk.Forwards(st.CallID, c)
	})
	if status, _ := code(t, gamma, c, "GET", "/calls/"+st.CallID, nil); status != 404 {
		t.Fatalf("a settled trunk call: %d", status)
	}
}

func TestBusyAndNotInService(t *testing.T) {
	alpha, gamma := newSide(t, "alpha", 1), newSide(t, "gamma", 1)
	connect(t, alpha, gamma, nil)
	a, c, d := alpha.vns[0], gamma.vns[0], gamma.vns[1]
	// c is on a local call at its home, so a trunk dial to it is busy.
	var local protocol.Status
	gamma.do(t, d, "POST", "/calls", protocol.Dial{DestinationVN: c}, &local)
	gamma.do(t, c, "POST", "/calls/"+local.CallID+"/answer", nil, nil)
	if status, c2 := code(t, alpha, a, "POST", "/calls", protocol.Dial{DestinationVN: c}); status != 409 || c2 != "busy" {
		t.Fatalf("trunk dial to a busy callee: %d %s", status, c2)
	}
	// The caller's slot was released when the refused call was abandoned.
	if status, c2 := code(t, alpha, a, "POST", "/calls", protocol.Dial{DestinationVN: newVN(t, gamma.id)}); status != 404 || c2 != "not_in_service" {
		t.Fatalf("unknown remote number: %d %s", status, c2)
	}
	other, _ := address.NewSwitchID()
	if status, c2 := code(t, alpha, a, "POST", "/calls", protocol.Dial{DestinationVN: newVN(t, other)}); status != 404 || c2 != "not_in_service" {
		t.Fatalf("number on an unconfigured switch: %d %s", status, c2)
	}
}

func TestHangupBeforeAnswerEndsTheCall(t *testing.T) {
	alpha, gamma := newSide(t, "alpha", 1), newSide(t, "gamma", 1)
	connect(t, alpha, gamma, nil)
	a, c := alpha.vns[0], gamma.vns[0]
	var st protocol.Status
	alpha.do(t, a, "POST", "/calls", protocol.Dial{DestinationVN: c}, &st)
	gamma.do(t, c, "DELETE", "/calls/"+st.CallID+"/participants/me", nil, nil)
	eventually(t, "owner end", func() bool {
		// The caller may read the ended call until it goes idle; production
		// keeps no ended call, so there it is gone at once.
		var now protocol.Status
		code := alpha.do(t, a, "GET", "/calls/"+st.CallID, nil, &now)
		return code == 200 && now.Ended || code == 404 && !calls.DevelopmentTracing
	})
	// A delayed answer for that callee can never connect it.
	if _, err := alpha.store.AnswerRemote(st.CallID, c, 1); err == nil {
		t.Fatal("a late answer connected a callee that hung up")
	}
	eventually(t, "home settled", func() bool { return !gamma.trunk.Forwards(st.CallID, c) })
}

func TestProfileMismatchRefused(t *testing.T) {
	alpha, gamma := newSide(t, "alpha", 1), newSide(t, "gamma", 1)
	connect(t, alpha, gamma, func(p *federation.Profile) { p.MaxWaitMs = 6000 })
	if status, c2 := code(t, alpha, alpha.vns[0], "POST", "/calls", protocol.Dial{DestinationVN: gamma.vns[0]}); status != 503 || c2 != "trunk_unavailable" {
		t.Fatalf("dial over a mismatched trunk: %d %s", status, c2)
	}
}

func TestUnpinnedClientRefused(t *testing.T) {
	alpha, gamma := newSide(t, "alpha", 1), newSide(t, "gamma", 1)
	connect(t, alpha, gamma, nil)
	cf, kf, _ := writeCert(t, t.TempDir(), "stranger")
	cert, _ := tls.LoadX509KeyPair(cf, kf)
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{Certificates: []tls.Certificate{cert}, InsecureSkipVerify: true}}}
	_, err := client.Get("https://" + gamma.ln.Addr().String() + "/trunk/v1/hello")
	if err == nil {
		t.Fatal("an unpinned client completed a trunk request")
	}
}

// trunkClient speaks to a side's trunk listener as the given peer.
func trunkClient(t *testing.T, as *side) *http.Client {
	cert, err := tls.LoadX509KeyPair(as.certs[0], as.certs[1])
	if err != nil {
		t.Fatal(err)
	}
	return &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{Certificates: []tls.Certificate{cert}, InsecureSkipVerify: true}}}
}

func TestTombstoneBoundRefusesNewState(t *testing.T) {
	alpha, gamma := newSide(t, "alpha", 1), newSide(t, "gamma", 1)
	connect(t, alpha, gamma, nil)
	client := trunkClient(t, alpha)
	cancel := func(id string) int {
		req, _ := http.NewRequest("DELETE", "https://"+gamma.ln.Addr().String()+"/trunk/v1/offers/"+id+"?ownerInstanceId=instance-"+alpha.id, nil)
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	// maxCalls 2: live entries plus tombstones may not exceed 8.
	for i := range 8 {
		if status := cancel(fmt.Sprintf("unknown-%d", i)); status != 200 {
			t.Fatalf("cancel %d: %d", i, status)
		}
	}
	if status := cancel("unknown-8"); status != 503 {
		t.Fatalf("a cancel beyond the tombstone bound: %d; want 503 trunk_congestion", status)
	}
	if status := cancel("unknown-3"); status != 200 {
		t.Fatalf("repeating a remembered cancel: %d", status)
	}
	// A new offer is refused too while the bound is full.
	if status, c := code(t, alpha, alpha.vns[0], "POST", "/calls", protocol.Dial{DestinationVN: gamma.vns[0]}); status != 503 || c != "trunk_congestion" {
		t.Fatalf("dial at the tombstone bound: %d %s", status, c)
	}
}

func TestMaxCallsCountsBothDirections(t *testing.T) {
	alpha, gamma := newSide(t, "alpha", 1), newSide(t, "gamma", 1)
	connect(t, alpha, gamma, nil)
	// maxCalls 2 per trunk: one call each way fills it.
	var out, in protocol.Status
	if status := alpha.do(t, alpha.vns[0], "POST", "/calls", protocol.Dial{DestinationVN: gamma.vns[0]}, &out); status != 200 {
		t.Fatalf("alpha to gamma: %d", status)
	}
	if status := gamma.do(t, gamma.vns[1], "POST", "/calls", protocol.Dial{DestinationVN: alpha.vns[1]}, &in); status != 200 {
		t.Fatalf("gamma to alpha: %d", status)
	}
	for _, s := range []*side{alpha, gamma} {
		other := gamma
		if s == gamma {
			other = alpha
		}
		caller := newVN(t, s.id)
		s.tokens[caller] = "token-" + caller
		if status, c := code(t, s, caller, "POST", "/calls", protocol.Dial{DestinationVN: other.vns[0]}); status != 503 || c != "trunk_congestion" {
			t.Fatalf("third trunk call from %s: %d %s; want trunk_congestion", s.id, status, c)
		}
	}
}

// note sends a note from s's vn and decodes the reply as a note or an error.
func (s *side) note(t *testing.T, vn, to, id, text string) (int, protocol.ContactMessage, protocol.APIError) {
	t.Helper()
	var raw json.RawMessage
	status := s.do(t, vn, "POST", "/messages", protocol.ContactRequest{DestinationVN: to, MessageID: id, Message: text}, &raw)
	var m protocol.ContactMessage
	var e protocol.APIError
	if status == 200 {
		json.Unmarshal(raw, &m)
	} else {
		json.Unmarshal(raw, &e)
	}
	return status, m, e
}

func requireNotes(t *testing.T) {
	t.Helper()
	if !calls.DevelopmentTracing {
		t.Skip("the production profile keeps no notes")
	}
}

func TestNoteAcrossTrunkLivesOnTheRecipientsSwitch(t *testing.T) {
	requireNotes(t)
	alpha, gamma := newSide(t, "alpha", 1), newSide(t, "gamma", 1)
	connect(t, alpha, gamma, nil)
	a, c := alpha.vns[0], gamma.vns[0]
	status, m, e := alpha.note(t, a, c, "n1", "hello from alpha")
	if status != 200 || m.Sequence == 0 || m.SourceVN != a || m.DestinationVN != c || m.Type != "CONTACT_MESSAGE" {
		t.Fatalf("note: %d %+v %+v", status, m, e)
	}
	// Stored at gamma, for gamma's subscriber; alpha keeps nothing.
	got, _ := gamma.notes.List(c, 0)
	if len(got.Messages) != 1 || got.Messages[0].Message != "hello from alpha" || got.Messages[0].SourceVN != a {
		t.Fatalf("gamma inbox: %+v", got)
	}
	if mine, _ := alpha.notes.List(c, 0); len(mine.Messages) != 0 {
		t.Fatalf("alpha kept the note: %+v", mine)
	}
	// A retry with the same ID is stored once; different text is refused.
	if status, again, _ := alpha.note(t, a, c, "n1", "hello from alpha"); status != 200 || again.Sequence != m.Sequence {
		t.Fatalf("retry: %d %+v", status, again)
	}
	if status, _, e := alpha.note(t, a, c, "n1", "changed"); status != 409 || e.Delivery != "refused" || e.MessageID != "n1" {
		t.Fatalf("conflict: %d %+v", status, e)
	}
	if got, _ := gamma.notes.List(c, 0); len(got.Messages) != 1 {
		t.Fatalf("stored twice: %+v", got)
	}
	// A number gamma does not have is not in service, and nothing is stored.
	if status, _, e := alpha.note(t, a, newVN(t, gamma.id), "n2", "anyone?"); status != 404 || e.Code != "not_in_service" || e.Delivery != "refused" {
		t.Fatalf("unknown number: %d %+v", status, e)
	}
	// And the other way.
	if status, m, _ := gamma.note(t, c, a, "n3", "hello from gamma"); status != 200 || m.SourceVN != c {
		t.Fatalf("reply: %d %+v", status, m)
	}
}

func TestNoteToAStoppedSwitchIsNotSent(t *testing.T) {
	requireNotes(t)
	alpha, gamma := newSide(t, "alpha", 1), newSide(t, "gamma", 1)
	connect(t, alpha, gamma, nil)
	gamma.srv.Close() // its listener and every open connection
	status, _, e := alpha.note(t, alpha.vns[0], gamma.vns[0], "n1", "are you there?")
	if status != 503 || e.Code != federation.CodeUnavailable || e.Delivery != "not_sent" || e.MessageID != "n1" || !strings.Contains(e.Message, "Nothing was queued") {
		t.Fatalf("stopped peer: %d %+v", status, e)
	}
	if got, _ := alpha.notes.List(gamma.vns[0], 0); len(got.Messages) != 0 {
		t.Fatalf("queued at the sender: %+v", got)
	}
}

func TestNoteDeliveryUnknownAfterAPossibleWrite(t *testing.T) {
	requireNotes(t)
	alpha, gamma := newSide(t, "alpha", 1), newSide(t, "gamma", 1)
	connect(t, alpha, gamma, nil)
	a, c := alpha.vns[0], gamma.vns[0]
	unknown := func(what string) {
		t.Helper()
		status, _, e := alpha.note(t, a, c, "n1", "maybe")
		if status != 504 || e.Code != federation.CodeDeliveryUnknown || e.Delivery != "unknown" || e.MessageID != "n1" {
			t.Fatalf("%s: %d %+v", what, status, e)
		}
	}
	// The home's write began and failed: it may be in the file.
	gamma.beforeNote = func() error { return calls.ErrWriteUncertain }
	unknown("uncertain write")
	// The connection drops after the request was written.
	gamma.beforeNote = func() error { panic(http.ErrAbortHandler) }
	unknown("reset after write")
	// The home stores it but the reply is lost: the retry finds it.
	stored := 0
	gamma.beforeNote = func() error { stored++; return nil }
	if status, m, _ := alpha.note(t, a, c, "n1", "maybe"); status != 200 || stored != 1 {
		t.Fatalf("store: %d %+v", status, m)
	}
	gamma.beforeNote = nil
	if status, m, _ := alpha.note(t, a, c, "n1", "maybe"); status != 200 {
		t.Fatalf("retry after unknown: %d %+v", status, m)
	}
	if got, _ := gamma.notes.List(c, 0); len(got.Messages) != 1 {
		t.Fatalf("stored %d times", len(got.Messages))
	}
}

func TestNoteRefusedBeforeAnyWriteIsDefinite(t *testing.T) {
	requireNotes(t)
	alpha, gamma := newSide(t, "alpha", 1), newSide(t, "gamma", 1)
	connect(t, alpha, gamma, nil)
	gamma.beforeNote = func() error { return calls.ErrUnavailable }
	status, _, e := alpha.note(t, alpha.vns[0], gamma.vns[0], "n1", "hi")
	if status != 503 || e.Code != "unavailable" || e.Delivery != "refused" {
		t.Fatalf("refused: %d %+v", status, e)
	}
}

func TestNoteToAStalledSwitchIsUnknown(t *testing.T) {
	requireNotes(t)
	if testing.Short() {
		t.Skip("waits out the trunk's 5 s control deadline")
	}
	alpha, gamma := newSide(t, "alpha", 1), newSide(t, "gamma", 1)
	connect(t, alpha, gamma, nil)
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	gamma.beforeNote = func() error { <-release; return nil }
	status, _, e := alpha.note(t, alpha.vns[0], gamma.vns[0], "n1", "slow")
	if status != 504 || e.Delivery != "unknown" {
		t.Fatalf("stalled: %d %+v", status, e)
	}
}

// rawPeer is a client holding from's trunk certificate that talks to to's
// trunk listener directly, bypassing from's own trunk and its bounds.
func rawPeer(t *testing.T, from, to *side) *http.Client {
	t.Helper()
	cert, err := tls.LoadX509KeyPair(from.certs[0], from.certs[1])
	if err != nil {
		t.Fatal(err)
	}
	tr := &http.Transport{MaxConnsPerHost: 0, TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{cert}, InsecureSkipVerify: true,
		VerifyConnection: func(cs tls.ConnectionState) error {
			if len(cs.PeerCertificates) == 0 || federation.Pin(cs.PeerCertificates[0]) != to.pin {
				return fmt.Errorf("not the expected peer")
			}
			return nil
		}}}
	t.Cleanup(tr.CloseIdleConnections)
	return &http.Client{Transport: tr}
}

func rawNote(c *http.Client, to *side, source, id string) (*http.Response, error) {
	body := fmt.Sprintf(`{"sourceVN":%q,"destinationVN":%q,"messageId":%q,"message":"raw"}`, source, to.vns[0], id)
	return c.Post("https://"+to.ln.Addr().String()+"/trunk/v1/messages", "application/json", strings.NewReader(body))
}

func TestANoteFromAMismatchedPeerIsRefused(t *testing.T) {
	requireNotes(t)
	alpha, gamma := newSide(t, "alpha", 1), newSide(t, "gamma", 1)
	connect(t, alpha, gamma, func(p *federation.Profile) { p.MaxWaitMs++ })
	resp, err := rawNote(rawPeer(t, alpha, gamma), gamma, alpha.vns[0], "profile-check")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var r federation.Result
	json.NewDecoder(resp.Body).Decode(&r)
	got, _ := gamma.notes.List(gamma.vns[0], 0)
	if resp.StatusCode != 503 || r.Delivery != "refused" || len(got.Messages) != 0 {
		t.Fatalf("a pinned peer with another profile stored a note: %d %+v, %d stored", resp.StatusCode, r, len(got.Messages))
	}
}

// hold blocks gamma's note storage until released, counting arrivals.
func hold(t *testing.T, s *side) (arrived *atomic.Int32, release func()) {
	arrived = new(atomic.Int32)
	gate := make(chan struct{})
	var once sync.Once
	release = func() { once.Do(func() { close(gate) }) }
	t.Cleanup(release)
	s.beforeNote = func() error { arrived.Add(1); <-gate; return nil }
	return arrived, release
}

func TestANoteBeyondTheSendersInFlightBoundIsNotSent(t *testing.T) {
	requireNotes(t)
	alpha, gamma := newSide(t, "alpha", 1), newSide(t, "gamma", 1)
	connect(t, alpha, gamma, nil)
	arrived, release := hold(t, gamma)
	var wg sync.WaitGroup
	for i := range 64 {
		wg.Go(func() { alpha.note(t, alpha.vns[0], gamma.vns[0], fmt.Sprint("held-", i), "held") })
	}
	eventually(t, "64 notes in flight", func() bool { return arrived.Load() == 64 })
	status, _, e := alpha.note(t, alpha.vns[0], gamma.vns[0], "one-more", "too many")
	if status != 503 || e.Code != federation.CodeCongestion || e.Delivery != "not_sent" {
		t.Fatalf("beyond the bound: %d %+v", status, e)
	}
	release()
	wg.Wait()
	got, _ := gamma.notes.List(gamma.vns[0], 0)
	for _, m := range got.Messages {
		if m.MessageID == "one-more" {
			t.Fatal("a note refused at the sender's bound was stored")
		}
	}
}

func TestANoteBeyondTheHomesInboundBoundIsRefused(t *testing.T) {
	requireNotes(t)
	alpha, gamma := newSide(t, "alpha", 1), newSide(t, "gamma", 1)
	connect(t, alpha, gamma, nil)
	// The sender's own trunk has room; gamma's inbound bound for alpha is
	// full with notes alpha's key sent directly.
	alpha.note(t, alpha.vns[0], gamma.vns[0], "warm", "hello") // a fresh hello both ways
	arrived, release := hold(t, gamma)
	raw := rawPeer(t, alpha, gamma)
	var wg sync.WaitGroup
	for i := range 64 {
		wg.Go(func() {
			if resp, err := rawNote(raw, gamma, alpha.vns[0], fmt.Sprint("raw-", i)); err == nil {
				resp.Body.Close()
			}
		})
	}
	eventually(t, "64 raw notes held", func() bool { return arrived.Load() == 64 })
	// The home refused it before reading it: definite, nothing stored.
	status, _, e := alpha.note(t, alpha.vns[0], gamma.vns[0], "one-more", "too many")
	if status != 503 || e.Code != federation.CodeCongestion || e.Delivery != "refused" || e.MessageID != "one-more" {
		t.Fatalf("beyond the home's bound: %d %+v", status, e)
	}
	if arrived.Load() != 64 {
		t.Fatal("the refused note reached storage")
	}
	release()
	wg.Wait()
}

func TestANoteFromAPeerWithoutMessagesIsRefused(t *testing.T) {
	requireNotes(t)
	for _, caps := range [][]string{{}, {federation.CapMessages}} {
		alpha, gamma := newSide(t, "alpha", 1), newSide(t, "gamma", 1)
		start(t, gamma, alpha, nil)
		// Alpha answers only the hello, listing caps: [] is an older switch.
		cert, err := tls.LoadX509KeyPair(alpha.certs[0], alpha.certs[1])
		if err != nil {
			t.Fatal(err)
		}
		g := gamma.store
		hello := federation.Hello{SwitchID: alpha.id, InstanceID: "alpha", TrunkVersion: federation.TrunkVersion, ProtocolVersion: 3, Capabilities: caps,
			Profile: federation.Profile{NetworkType: "private", DevelopmentTracing: calls.DevelopmentTracing, ParticipantLeaseMs: g.ParticipantLease().Milliseconds(), MaxWaitMs: 5000, MaxMessageBytes: g.MaxMessageBytes(), ReplayWindowBytes: g.ReplayWindowBytes(), RetryWindowMs: g.RetryWindow().Milliseconds()}}
		fake := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/trunk/v1/hello" {
				http.NotFound(w, r)
				return
			}
			h := hello
			h.Now = time.Now().UTC()
			json.NewEncoder(w).Encode(h)
		}), TLSConfig: &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{cert}, ClientAuth: tls.RequireAnyClientCert}}
		go fake.ServeTLS(alpha.ln, "", "")
		t.Cleanup(func() { fake.Close() })
		resp, err := rawNote(rawPeer(t, alpha, gamma), gamma, alpha.vns[0], "n1")
		if err != nil {
			t.Fatal(err)
		}
		var r federation.Result
		json.NewDecoder(resp.Body).Decode(&r)
		resp.Body.Close()
		got, _ := gamma.notes.List(gamma.vns[0], 0)
		if len(caps) == 0 && (resp.StatusCode != 503 || r.Delivery != "refused" || len(got.Messages) != 0) {
			t.Fatalf("a peer without messages stored a note: %d %+v, %d stored", resp.StatusCode, r, len(got.Messages))
		}
		if len(caps) == 1 && (resp.StatusCode != 200 || len(got.Messages) != 1) {
			t.Fatalf("the same peer with messages: %d %+v", resp.StatusCode, r)
		}
	}
}
