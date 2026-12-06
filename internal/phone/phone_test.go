//go:build !production

package phone

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alpenlogic/number-five/internal/address"
	"github.com/alpenlogic/number-five/internal/adminstore"
	"github.com/alpenlogic/number-five/internal/calls"
	"github.com/alpenlogic/number-five/internal/events"
	"github.com/alpenlogic/number-five/internal/identity"
	"github.com/alpenlogic/number-five/internal/inbox"
	"github.com/alpenlogic/number-five/internal/onboarding"
	"github.com/alpenlogic/number-five/internal/protocol"
	"github.com/alpenlogic/number-five/internal/transport/rest"
)

// world is a real switch with a phone's number and an agent's.
type world struct {
	t       *testing.T
	ctx     context.Context
	inbox   *inbox.Store
	me      string
	agent   string
	line    *onboarding.Endpoint
	peer    *onboarding.Endpoint
	dir     string
	store   *Store
	phone   *Service
	api     *httptest.Server
	token   string
	dropped atomic.Bool // lose the next reply to a note after the switch stored it
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func newWorld(t *testing.T) *world {
	t.Helper()
	w := &world{t: t, ctx: t.Context()}
	dir := t.TempDir()
	store, err := calls.New(calls.Config{Directory: dir, MaxMessageBytes: 4096})
	must(t, err)
	w.inbox, err = inbox.New(inbox.Config{Directory: dir, MaxMessageBytes: 4096})
	must(t, err)
	registry, err := adminstore.Open(w.ctx, adminstore.Config{Path: filepath.Join(dir, "admin.sqlite")})
	must(t, err)
	hub := events.New(4, 16, 64)
	sw := httptest.NewServer((&rest.Server{Store: store, Inbox: w.inbox, Registry: registry, AllowRegistration: true, MaxBody: 8192, MaxWait: time.Second, Events: hub}).Handler())
	open := func(client *http.Client) *onboarding.Endpoint {
		e, err := onboarding.Open(onboarding.Config{StateDir: t.TempDir(), SwitchURL: sw.URL, Client: client})
		must(t, err)
		return e
	}
	owner := open(nil)
	_, err = owner.CreateAccount(w.ctx, identity.AccountDetails{FirstName: "Ada", LastName: "Lovelace", Email: "ada@example.org", Country: "GB", PostalCode: "SW1A 1AA"})
	must(t, err)
	_, credential, err := owner.AccountCredential()
	must(t, err)
	w.line = open(&http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		res, err := http.DefaultTransport.RoundTrip(r)
		if err == nil && r.URL.Path == "/messages" && w.dropped.CompareAndSwap(true, false) {
			res.Body.Close()
			return nil, errors.New("reply lost")
		}
		return res, err
	})})
	w.peer = open(nil)
	_, err = w.line.Enroll(w.ctx, credential, "phone")
	must(t, err)
	_, err = w.peer.Enroll(w.ctx, credential, "agent")
	must(t, err)
	w.me, _ = w.line.VN()
	w.agent, _ = w.peer.VN()
	w.dir = filepath.Join(t.TempDir(), "state")
	must(t, mkdir(w.dir))
	w.store, err = OpenStore(w.ctx, w.dir, w.me)
	must(t, err)
	w.phone = &Service{Number: w.me, Store: w.store, Line: w.line}
	w.api = httptest.NewServer(w.phone.Handler())
	w.token, err = w.store.AddClient(w.ctx, "tester")
	must(t, err)
	t.Cleanup(func() {
		w.phone.Stop()
		w.api.Close()
		hub.Close()
		sw.Close()
		w.store.Close()
		owner.Close()
		w.line.Close()
		w.peer.Close()
		registry.Close()
		w.inbox.Close()
		store.Close()
	})
	return w
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func (w *world) do(method, path string, in, out any) int {
	w.t.Helper()
	b, _ := json.Marshal(in)
	if raw, ok := in.(string); ok {
		b = []byte(raw)
	}
	r, _ := http.NewRequestWithContext(w.ctx, method, w.api.URL+path, bytes.NewReader(b))
	r.Header.Set("Authorization", "Bearer "+w.token)
	res, err := http.DefaultClient.Do(r)
	must(w.t, err)
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	if out != nil {
		if err := json.Unmarshal(body, out); err != nil {
			w.t.Fatalf("%s %s: %d %s", method, path, res.StatusCode, body)
		}
	}
	return res.StatusCode
}

func (w *world) contact() (c Contact) {
	w.t.Helper()
	if code := w.do("GET", "/v1/contacts/"+w.agent, nil, &c); code != 200 {
		w.t.Fatalf("contact: %d", code)
	}
	return
}

func (w *world) messages(query string) []Message {
	w.t.Helper()
	var out struct{ Messages []Message }
	if code := w.do("GET", "/v1/contacts/"+w.agent+"/messages"+query, nil, &out); code != 200 {
		w.t.Fatalf("messages: %d", code)
	}
	return out.Messages
}

func (w *world) hear(text string) {
	w.t.Helper()
	_, err := w.peer.Note(w.ctx, w.me, text, "", "")
	must(w.t, err)
	must(w.t, w.phone.Sync(w.ctx))
}

func (w *world) send(id, text string) (m Message, code int) {
	w.t.Helper()
	code = w.do("POST", "/v1/messages", map[string]string{"to": w.agent, "messageId": id, "text": text}, &m)
	return
}

func (w *world) delivered() int {
	w.t.Helper()
	in, err := w.inbox.List(w.agent, 0)
	must(w.t, err)
	return len(in.Messages)
}

func TestAConversation(t *testing.T) {
	w := newWorld(t)
	w.hear("which branch?")
	c := w.contact()
	if c.Unread != 1 || !c.AwaitingReply || c.LastHeardAt == nil || c.Label != "" {
		t.Fatalf("after hearing: %+v", c)
	}
	if m, code := w.send("m1", "develop"); code != 200 || m.Status != Sent || m.Client != "tester" || m.Contact != w.agent {
		t.Fatalf("send: %d %+v", code, m)
	}
	if w.delivered() != 1 {
		t.Fatal("not delivered")
	}
	if c = w.contact(); c.AwaitingReply || c.Unread != 1 {
		t.Fatalf("after replying: %+v", c)
	}
	m := w.messages("")
	if len(m) != 2 || m[0].Direction != In || m[0].Text != "which branch?" || m[1].Direction != Out {
		t.Fatalf("messages: %+v", m)
	}
	if m = w.messages("?before=2&limit=1"); len(m) != 1 || m[0].ID != 1 {
		t.Fatalf("page: %+v", m)
	}
	// Reading only moves forward and never past what exists.
	read := func(n int64) int {
		return w.do("POST", "/v1/contacts/"+w.agent+"/read", map[string]int64{"through": n}, nil)
	}
	if read(2) != 200 || read(1) != 200 || w.contact().ReadThrough != 2 || w.contact().Unread != 0 {
		t.Fatalf("read: %+v", w.contact())
	}
	if read(3) != 400 {
		t.Fatal("read past the end")
	}
	if code := w.do("PUT", "/v1/contacts/"+w.agent, map[string]string{"label": "builder"}, nil); code != 200 || w.contact().Label != "builder" || w.contact().Unread != 0 {
		t.Fatalf("label: %d %+v", code, w.contact())
	}
}

func TestALostReplyIsUncertainAndRetryingNeverSendsTwice(t *testing.T) {
	w := newWorld(t)
	w.dropped.Store(true)
	if m, code := w.send("m1", "hello"); code != 200 || m.Status != Uncertain || m.Error == "" {
		t.Fatalf("lost reply: %d %+v", code, m)
	}
	for range 2 {
		if m, _ := w.send("m1", "hello"); m.Status != Sent || m.Error != "" {
			t.Fatalf("retry: %+v", m)
		}
	}
	if w.delivered() != 1 || len(w.messages("")) != 1 {
		t.Fatal("the retry was a second message")
	}
	if _, code := w.send("m1", "something else"); code != 409 {
		t.Fatalf("reused ID: %d", code)
	}
}

// events opens the event stream: its data lines, and the next of them.
func (w *world) events() (<-chan string, func() string) {
	w.t.Helper()
	r, _ := http.NewRequestWithContext(w.ctx, "GET", w.api.URL+"/v1/events", nil)
	r.Header.Set("Authorization", "Bearer "+w.token)
	res, err := http.DefaultClient.Do(r)
	must(w.t, err)
	w.t.Cleanup(func() { res.Body.Close() })
	lines := make(chan string, 64)
	go func() {
		defer close(lines)
		for sc := bufio.NewScanner(res.Body); sc.Scan(); {
			if strings.HasPrefix(sc.Text(), "data:") {
				lines <- sc.Text()
			}
		}
	}()
	return lines, func() string {
		w.t.Helper()
		select {
		case l := <-lines:
			return l
		case <-time.After(10 * time.Second):
			w.t.Fatal("no event")
		}
		return ""
	}
}

type refusingLine struct{ Line }

func (refusingLine) Note(context.Context, string, string, string, string) (protocol.ContactMessage, error) {
	return protocol.ContactMessage{}, onboarding.ErrNotInService
}

func TestARefusedRetryDoesNotSettleAnUncertainSend(t *testing.T) {
	w := newWorld(t)
	w.dropped.Store(true)
	if m, _ := w.send("m1", "hello"); m.Status != Uncertain || w.delivered() != 1 {
		t.Fatalf("lost reply: %+v delivered %d", m, w.delivered())
	}
	w.phone.Line = refusingLine{w.line}
	for range 2 {
		if m, _ := w.send("m1", "hello"); m.Status != Uncertain || m.Error == "" {
			t.Fatalf("refused retry: %+v", m)
		}
	}
	// A restart during a retry keeps it too.
	_, send, err := w.store.Begin(w.ctx, w.agent, "m1", "hello", "tester")
	must(t, err)
	if !send {
		t.Fatal("not claimed")
	}
	must(t, w.store.Recover(w.ctx))
	if m, _ := w.send("m1", "hello"); m.Status != Uncertain {
		t.Fatalf("after restart: %+v", m)
	}
	// So does an interruption of a send that had only been refused.
	if m, _ := w.send("m2", "other"); m.Status != Failed {
		t.Fatalf("refused: %+v", m)
	}
	_, _, err = w.store.Begin(w.ctx, w.agent, "m2", "other", "tester")
	must(t, err)
	must(t, w.store.Recover(w.ctx))
	if m, _ := w.send("m2", "other"); m.Status != Uncertain {
		t.Fatalf("refused after an interrupted retry: %+v", m)
	}
	w.phone.Line = w.line
	if m, _ := w.send("m1", "hello"); m.Status != Sent || m.Error != "" || w.delivered() != 1 {
		t.Fatalf("successful retry: %+v delivered %d", m, w.delivered())
	}
}

func TestTheFirstSyncTellsEventReadersItConnected(t *testing.T) {
	w := newWorld(t)
	_, next := w.events()
	if l := next(); !strings.Contains(l, `"connected":false`) {
		t.Fatalf("before the first sync: %s", l)
	}
	changed := w.phone.Changed()
	must(t, w.phone.Sync(w.ctx))
	select {
	case <-changed:
	default:
		t.Fatal("connected without notice")
	}
	if l := next(); !strings.Contains(l, `"connected":true`) {
		t.Fatalf("after the first sync: %s", l)
	}
	changed = w.phone.Changed()
	must(t, w.phone.Sync(w.ctx))
	select {
	case <-changed:
		t.Fatal("notice without a change")
	default:
	}
}

func TestADefiniteRefusalFailsAndDoesNotCountAsAReply(t *testing.T) {
	w := newWorld(t)
	w.hear("hello?")
	if m, _ := w.send("big", strings.Repeat("x", 5000)); m.Status != Failed {
		t.Fatalf("oversized: %+v", m)
	}
	if m, _ := w.send("big", strings.Repeat("x", 5000)); m.Status != Failed || !w.contact().AwaitingReply {
		t.Fatalf("oversized again: %+v", m)
	}
	sub, _ := address.NewSubscriber()
	sw, _, _ := address.ParseVN(w.me)
	var m Message
	if code := w.do("POST", "/v1/messages", map[string]string{"to": address.VN(sw, sub), "messageId": "m2", "text": "hi"}, &m); code != 200 || m.Status != Failed {
		t.Fatalf("no such number: %d %+v", code, m)
	}
	// A failed send to the agent leaves it waiting.
	_, send, err := w.store.Begin(w.ctx, w.agent, "m3", "x", "tester")
	must(t, err)
	if !send {
		t.Fatal("not claimed")
	}
	_, err = w.store.Finish(w.ctx, "m3", Failed, "refused")
	must(t, err)
	if !w.contact().AwaitingReply {
		t.Fatal("a failed send counted as a reply")
	}
}

func TestOnlyOneCallerSendsAndAnInterruptedSendBecomesUncertain(t *testing.T) {
	w := newWorld(t)
	_, first, err := w.store.Begin(w.ctx, w.agent, "m1", "x", "a")
	must(t, err)
	m, second, err := w.store.Begin(w.ctx, w.agent, "m1", "x", "a")
	must(t, err)
	if !first || second || m.Status != Sending {
		t.Fatalf("claims: %v %v %+v", first, second, m)
	}
	must(t, w.store.Recover(w.ctx))
	if m := w.messages("")[0]; m.Status != Uncertain {
		t.Fatalf("after restart: %+v", m)
	}
	if m, _ := w.send("m1", "x"); m.Status != Sent {
		t.Fatalf("retry: %+v", m)
	}
}

// A crash between storing and acknowledging repeats the read.
func TestRepeatedInboxReadsStoreOnce(t *testing.T) {
	w := newWorld(t)
	_, err := w.peer.Note(w.ctx, w.me, "once", "same", "")
	must(t, err)
	in, _, err := w.line.Inbox(w.ctx)
	must(t, err)
	must(t, second(w.store.Receive(w.ctx, in.Messages)))
	must(t, w.phone.Sync(w.ctx))
	must(t, w.phone.Sync(w.ctx))
	if len(w.messages("")) != 1 {
		t.Fatal("stored twice")
	}
	if in, _, _ := w.line.Inbox(w.ctx); len(in.Messages) != 0 {
		t.Fatal("not acknowledged")
	}
	// A sender cannot hide a missed call, or be hidden by one, by its ID.
	must(t, second(w.store.Receive(w.ctx, []protocol.ContactMessage{{Type: "MISSED_CALL", SourceVN: w.agent, MessageID: "same", Message: "Missed call", Reason: "no_answer", CommittedAt: time.Now()}})))
	if m := w.messages(""); len(m) != 2 || m[1].Kind != Missed || m[1].Reason != "no_answer" {
		t.Fatalf("missed call: %+v", m)
	}
}

func TestChangesAreCompleteAndPaged(t *testing.T) {
	w := newWorld(t)
	for _, text := range []string{"a", "b", "c"} {
		w.hear(text)
	}
	w.send("m1", "d")
	var seen []Change
	var cursor int64
	type page struct {
		Changes []Change
		Next    int64
		More    bool
	}
	read := func(after int64) (p page, code int) {
		b, _ := json.Marshal(after)
		code = w.do("GET", "/v1/changes?limit=2&after="+string(b), nil, &p)
		return
	}
	for {
		p, _ := read(cursor)
		seen = append(seen, p.Changes...)
		cursor = p.Next
		if !p.More {
			break
		}
	}
	messages, contacts := 0, 0
	for i, c := range seen {
		if i > 0 && c.Rev <= seen[i-1].Rev {
			t.Fatal("out of order")
		}
		if c.Message != nil {
			messages++
		} else {
			contacts++
		}
	}
	if messages != 4 || contacts != 1 {
		t.Fatalf("%d messages, %d contacts", messages, contacts)
	}
	if p, _ := read(cursor); len(p.Changes) != 0 || p.Next != cursor {
		t.Fatalf("at the end: %+v", p)
	}
	if code := w.do("GET", "/v1/changes?after=99999", nil, nil); code != 400 {
		t.Fatalf("future cursor: %d", code)
	}
	must(t, w.store.MarkRead(w.ctx, w.agent, 1))
	if p, _ := read(cursor); len(p.Changes) != 1 || p.Changes[0].Contact == nil || p.Changes[0].Contact.ReadThrough != 1 {
		t.Fatalf("read state: %+v", p)
	}
}

func TestEventsFollowTheSwitchAndEndWithTheToken(t *testing.T) {
	old := keepAlive
	keepAlive = 50 * time.Millisecond
	defer func() { keepAlive = old }()
	w := newWorld(t)
	run, stop := context.WithCancel(w.ctx)
	done := make(chan struct{})
	go func() { w.phone.Run(run); close(done) }()
	defer func() { stop(); <-done }()
	lines, next := w.events()
	next() // the first says where things stand
	// Wait until the switch stream is up, then rely on its hint, not the poll.
	deadline := time.Now().Add(5 * time.Second)
	for {
		st, err := w.phone.Status(w.ctx)
		must(t, err)
		if st.Connected {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("never connected")
		}
		time.Sleep(10 * time.Millisecond)
	}
	_, err := w.peer.Note(w.ctx, w.me, "hello", "", "")
	must(t, err)
	for !strings.Contains(next(), `"rev":2`) {
	}
	must(t, w.store.RemoveClient(w.ctx, "tester"))
	for {
		select {
		case _, ok := <-lines:
			if !ok {
				return
			}
		case <-time.After(5 * time.Second):
			t.Fatal("a revoked client kept its stream")
		}
	}
}

func TestRequestsAreChecked(t *testing.T) {
	w := newWorld(t)
	good := w.token
	for _, bad := range []string{"", "wrong"} {
		w.token = bad
		if code := w.do("GET", "/v1/status", nil, nil); code != 401 {
			t.Fatalf("token %q: %d", bad, code)
		}
	}
	w.token = good
	var st Status
	if code := w.do("GET", "/v1/status", nil, &st); code != 200 || st.Number != w.me || st.APIVersion != 1 || st.Connected {
		t.Fatalf("status: %d %+v", code, st)
	}
	for _, body := range []string{
		`{"to":"nobody","messageId":"a","text":"x"}`,
		`{"to":"` + w.me + `","messageId":"a","text":"x"}`,
		`{"to":"` + w.agent + `","text":"x"}`,
		`{"to":"` + w.agent + `","messageId":"a","text":" "}`,
		`{"to":"` + w.agent + `","messageId":"a","text":"x","from":"someone"}`,
		`{"to":"` + w.agent + `","messageId":"a","text":"x"}{}`,
	} {
		if code := w.do("POST", "/v1/messages", body, nil); code != 400 {
			t.Fatalf("%s: %d", body, code)
		}
	}
	for _, label := range []string{`{"label":"<b>"}`, `{}`, `{"label":" x"}`} {
		if code := w.do("PUT", "/v1/contacts/"+w.agent, label, nil); code != 400 {
			t.Fatalf("label %s: %d", label, code)
		}
	}
	if code := w.do("GET", "/v1/contacts/"+w.agent, nil, nil); code != 404 {
		t.Fatalf("unknown contact: %d", code)
	}
	if code := w.do("GET", "/v1/changes?limit=0", nil, nil); code != 400 {
		t.Fatalf("limit 0: %d", code)
	}
	if w.delivered() != 0 {
		t.Fatal("a refused request was sent")
	}
}

func TestTheStoreIsPrivateAndBelongsToOneNumber(t *testing.T) {
	w := newWorld(t)
	if _, err := OpenStore(w.ctx, w.dir, w.agent); err == nil {
		t.Fatal("another number opened the store")
	}
	again, err := OpenStore(w.ctx, w.dir, w.me)
	must(t, err)
	defer again.Close()
	if _, err := again.AddClient(w.ctx, "tester"); !errors.Is(err, ErrClient) {
		t.Fatalf("duplicate client: %v", err)
	}
	if _, err := again.AddClient(w.ctx, "Bad Name"); err == nil {
		t.Fatal("bad client name")
	}
	must(t, chmod(w.dir, 0755))
	if _, err := OpenStore(w.ctx, w.dir, w.me); err == nil {
		t.Fatal("opened in a directory others can read")
	}
}

func second(_ bool, err error) error { return err }

type noAckLine struct{ Line }

func (noAckLine) Ack(uint64, string, uint64) (uint64, error) {
	return 0, errors.New("cursor not saved")
}

func TestAStoredNoteIsAnnouncedEvenWhenItsAcknowledgementFails(t *testing.T) {
	w := newWorld(t)
	w.phone.Line = noAckLine{w.line}
	announced := func() bool {
		t.Helper()
		changed := w.phone.Changed()
		if err := w.phone.Sync(w.ctx); err == nil {
			t.Fatal("the failed acknowledgement was not reported")
		}
		select {
		case <-changed:
			return true
		default:
			return false
		}
	}
	for _, text := range []string{"first", "second"} {
		if _, err := w.peer.Note(w.ctx, w.me, text, text, ""); err != nil {
			t.Fatal(err)
		}
		if !announced() {
			t.Fatalf("%q was stored without notice", text)
		}
	}
	if announced() {
		t.Fatal("rereading stored notes was announced as a change")
	}
}
