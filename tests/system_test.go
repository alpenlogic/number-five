package tests

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alpenlogic/number-five/internal/adminstore"
	"github.com/alpenlogic/number-five/internal/calls"
	"github.com/alpenlogic/number-five/internal/config"
	"github.com/alpenlogic/number-five/internal/identity"
	"github.com/alpenlogic/number-five/internal/inbox"
	"github.com/alpenlogic/number-five/internal/protocol"
	"github.com/alpenlogic/number-five/internal/service"
	"github.com/alpenlogic/number-five/internal/transport/rest"
	"github.com/alpenlogic/number-five/internal/vphone"
)

type fixture struct {
	account      string // account credential, for enrolling numbers
	store        *calls.Store
	server       *testServer
	a, b         *vphone.Client
	directory    string
	switchOutput *bytes.Buffer
}

func requireDevelopmentTracing(t *testing.T) {
	t.Helper()
	if !calls.DevelopmentTracing {
		t.Skip("test requires the development journal or contact-note capability")
	}
}

func setup(t *testing.T) *fixture {
	t.Helper()
	dir := t.TempDir()
	switchOutput := &bytes.Buffer{}
	s, err := calls.New(calls.Config{Directory: dir, MaxMessageBytes: 16384, Output: switchOutput})
	if err != nil {
		t.Fatal(err)
	}
	contacts, err := inbox.New(inbox.Config{Directory: dir, MaxMessageBytes: 16384})
	if err != nil {
		t.Fatal(err)
	}
	registry, err := adminstore.Open(context.Background(), adminstore.Config{Path: filepath.Join(dir, "admin.sqlite")})
	if err != nil {
		t.Fatal(err)
	}
	account, err := registry.CreateAccount(context.Background(), identity.AccountDetails{FirstName: "Test", LastName: "Holder", Email: "holder@example.org", Country: "US", PostalCode: "94103"})
	if err != nil {
		t.Fatal(err)
	}
	h := (&rest.Server{Store: s, Inbox: contacts, Registry: registry, AllowRegistration: true, Credentials: map[string]string{"d7q2m9x4d1f8a:00000000-0000-4000-8000-000000000001": "test-secret-A", "d7q2m9x4d1f8a:00000000-0000-4000-8000-000000000002": "test-secret-B", "outsider": "test-secret-C"}, MaxWait: time.Second, MaxBody: 100000}).Handler()
	server := startHTTP(t, h)
	t.Cleanup(func() { _ = s.Close(); server.Close(); _ = contacts.Close(); _ = registry.Close() })
	return &fixture{store: s, server: server, a: server.phone("test-secret-A"), b: server.phone("test-secret-B"), directory: dir, switchOutput: switchOutput, account: account.Credential}
}
func TestRESTAuthenticationAndValidation(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	st, err := f.a.Dial(ctx, "d7q2m9x4d1f8a:00000000-0000-4000-8000-000000000002", "rest-test")
	if err != nil {
		t.Fatal(err)
	}
	for _, token := range []string{"", "bad", "test-secret-C"} {
		client := f.server.phone(token)
		_, err = client.Status(ctx, st.CallID)
		var api *vphone.Error
		if !errors.As(err, &api) {
			t.Fatalf("expected API error: %v", err)
		}
		want := 401
		if token == "test-secret-C" {
			want = 403
		}
		if api.Status != want {
			t.Fatalf("status %d want %d", api.Status, want)
		}
	}
	if _, err = f.a.Dial(ctx, "unknown", "x"); err == nil {
		t.Fatal("unknown destination accepted")
	}
	for _, path := range []string{"/calls/" + st.CallID + "/events?after=-1", "/calls/" + st.CallID + "/events?waitMs=1001", "/calls/" + st.CallID + "/events?after=no"} {
		req, _ := http.NewRequest("GET", f.server.URL+path, nil)
		req.Header.Set("Authorization", "Bearer test-secret-A")
		resp, e := f.server.Client.Do(req)
		if e != nil {
			t.Fatal(e)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != 400 {
			t.Fatalf("%s: %d", path, resp.StatusCode)
		}
	}
	for _, body := range []string{`{"destinationVN":"d7q2m9x4d1f8a:00000000-0000-4000-8000-000000000002","extra":1}`, `{"destinationVN":"d7q2m9x4d1f8a:00000000-0000-4000-8000-000000000002"} {}`, strings.Repeat("x", 100001)} {
		req, _ := http.NewRequest("POST", f.server.URL+"/calls", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer test-secret-A")
		resp, e := f.server.Client.Do(req)
		if e != nil {
			t.Fatal(e)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != 400 {
			t.Fatalf("invalid JSON: %d", resp.StatusCode)
		}
	}
	if calls.DevelopmentTracing {
		var transcript bytes.Buffer
		if err = f.b.Transcript(ctx, st.CallID, &transcript); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(transcript.String(), "test-secret") {
			t.Fatal("credential in transcript")
		}
	}
}
func TestVPhoneSubscriptionCursorAndFullDuplex(t *testing.T) {
	f := setup(t)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	st, err := f.a.Dial(ctx, "d7q2m9x4d1f8a:00000000-0000-4000-8000-000000000002", "cursor")
	if err != nil {
		t.Fatal(err)
	}
	sub := f.a.Subscribe(ctx, st.CallID, 0, 50*time.Millisecond, 2)
	first := <-sub.Batches
	if sub.Cursor() != 0 {
		t.Fatal("delivery advanced processing cursor")
	}
	if err = sub.Ack(999); err == nil {
		t.Fatal("acknowledged undelivered sequence")
	}
	if err = sub.Ack(first.Events[len(first.Events)-1].Sequence); err != nil {
		t.Fatal(err)
	}
	if _, err = f.b.Answer(ctx, st.CallID); err != nil {
		t.Fatal(err)
	}
	// Read and write are independent; an outstanding long poll cannot block speech.
	e, err := f.a.Speak(ctx, st.CallID, protocol.Message{Message: "duplex", MessageID: "duplex"})
	if err != nil {
		t.Fatal(err)
	}
	var cursor uint64
	for cursor < e.Sequence {
		select {
		case batch := <-sub.Batches:
			for _, v := range batch.Events {
				cursor = v.Sequence
			}
			if err = sub.Ack(cursor); err != nil {
				t.Fatal(err)
			}
		case <-ctx.Done():
			t.Fatal("background listener did not receive own outbound message")
		}
	}
	peer, err := f.b.Listen(ctx, st.CallID, 0, 0)
	if err != nil || peer.Events[0].Sequence != 1 {
		t.Fatal("peer cursor changed", err)
	}
	if err = sub.Ack(0); err == nil {
		t.Fatal("cursor moved backwards")
	}
}

// The journal of a whole conversation is one contiguous file that ends with
// the call, and the switch's terminal mirrors what was committed.
func TestAConversationIsJournaledAndMirroredInOrder(t *testing.T) {
	requireDevelopmentTracing(t)
	f := setup(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	const a, b = "d7q2m9x4d1f8a:00000000-0000-4000-8000-000000000001", "d7q2m9x4d1f8a:00000000-0000-4000-8000-000000000002"
	st, err := f.a.Dial(ctx, b, "conversation")
	if err != nil {
		t.Fatal(err)
	}
	// The caller may speak before the answer.
	said := map[uint64]string{}
	say := func(p *vphone.Client, id, text string) {
		t.Helper()
		e, err := p.Speak(ctx, st.CallID, protocol.Message{Message: text, MessageID: id})
		if err != nil {
			t.Fatal(err)
		}
		said[e.Sequence] = id
	}
	say(f.a, "proposal", "a proposal")
	if _, err = f.b.Answer(ctx, st.CallID); err != nil {
		t.Fatal(err)
	}
	say(f.b, "review", "a review")
	say(f.a, "final", "a final answer")
	if err = f.b.Disconnect(ctx, st.CallID); err != nil {
		t.Fatal(err)
	}
	paths, err := filepath.Glob(filepath.Join(f.directory, "call-*.jsonl"))
	if err != nil || len(paths) != 1 {
		t.Fatal("transcript not unique", err)
	}
	data, err := os.ReadFile(paths[0])
	if err != nil {
		t.Fatal(err)
	}
	messages := 0
	var last protocol.Event
	for i, line := range bytes.Split(bytes.TrimSpace(data), []byte("\n")) {
		last = protocol.Event{}
		if err = json.Unmarshal(line, &last); err != nil {
			t.Fatal(err)
		}
		if last.Sequence != uint64(i+1) {
			t.Fatal("sequence gap")
		}
		if last.Type == "MESSAGE" {
			messages++
			if said[last.Sequence] != last.MessageID {
				t.Fatalf("message %d is %q, want %q", last.Sequence, last.MessageID, said[last.Sequence])
			}
		}
	}
	if last.Type != "CALL_ENDED" || messages != len(said) {
		t.Fatalf("ended with %s after %d messages", last.Type, messages)
	}
	mirror := f.switchOutput.String()
	if strings.Count(mirror, " MESSAGE ") != len(said) {
		t.Fatal("the terminal did not mirror every message once")
	}
	for _, want := range []string{"CALL_ENDED", "MESSAGE " + a + " -> " + b, "MESSAGE " + b + " -> " + a} {
		if !strings.Contains(mirror, want) {
			t.Fatalf("the terminal did not show %q", want)
		}
	}
	if strings.Contains(mirror, "test-secret") || bytes.Contains(data, []byte("test-secret")) {
		t.Fatal("credential leaked")
	}
}

// Hanging up ends the call, as on a phone: a late reply is refused, and in
// a developer build the other party can still read how it ended.
func TestAReplyAfterThePeerHungUpFindsTheCallGone(t *testing.T) {
	f := setup(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	st, err := f.a.Dial(ctx, "d7q2m9x4d1f8a:00000000-0000-4000-8000-000000000002", "late")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.b.Answer(ctx, st.CallID); err != nil {
		t.Fatal(err)
	}
	if err = f.b.Disconnect(ctx, st.CallID); err != nil {
		t.Fatal(err)
	}
	var api *vphone.Error
	if _, err = f.a.Speak(ctx, st.CallID, protocol.Message{Message: "too late", MessageID: "late"}); !errors.As(err, &api) || api.Status != http.StatusNotFound {
		t.Fatalf("a late reply: %v", err)
	}
	got, err := f.a.Listen(ctx, st.CallID, 0, 0)
	if !calls.DevelopmentTracing {
		// A production switch keeps nothing once a call ends.
		if !errors.As(err, &api) || api.Status != http.StatusNotFound {
			t.Fatalf("reading an ended call in production: %+v, %v", got, err)
		}
		return
	}
	if err != nil || !got.Ended || len(got.Events) == 0 || got.Events[len(got.Events)-1].Type != "CALL_ENDED" {
		t.Fatalf("reading the end: %+v, %v", got, err)
	}
}

func TestGracefulShutdownWakesLongPollsAndPersistsEnd(t *testing.T) {
	dir := t.TempDir()
	var lifecycleMu sync.Mutex
	var lifecycle []calls.LifecycleRecord
	s, err := calls.New(calls.Config{Directory: dir, MaxMessageBytes: 4096, ObserveLifecycle: func(r calls.LifecycleRecord) {
		lifecycleMu.Lock()
		defer lifecycleMu.Unlock()
		lifecycle = append(lifecycle, r)
	}})
	if err != nil {
		t.Fatal(err)
	}
	l := newListener()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	h := (&rest.Server{Store: s, Credentials: map[string]string{"A": "secret"}, MaxWait: time.Minute, MaxBody: 10000}).Handler()
	go func() { done <- service.Serve(ctx, l, h, s) }()
	p := vphone.New("http://blackboard.test", "secret")
	p.HTTP = l.client()
	defer p.HTTP.CloseIdleConnections()
	st, err := s.Create("A", protocol.Dial{DestinationVN: "B"})
	if err != nil {
		t.Fatal(err)
	}
	response := make(chan error, 1)
	go func() {
		_, err := p.Listen(context.Background(), st.CallID, st.LastSequence, time.Minute)
		response <- err
	}()
	time.Sleep(25 * time.Millisecond)
	cancel()
	select {
	case err = <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("server shutdown hung")
	}
	select {
	case <-response:
	case <-time.After(time.Second):
		t.Fatal("long poll leaked")
	}
	if !calls.DevelopmentTracing {
		lifecycleMu.Lock()
		defer lifecycleMu.Unlock()
		found := false
		for _, r := range lifecycle {
			if r.CallID == st.CallID && r.Action == "call.ended" && r.Reason == "server_shutdown" {
				found = true
			}
		}
		if !found {
			t.Fatal("shutdown lifecycle end missing")
		}
		if files, _ := filepath.Glob(filepath.Join(dir, "call-*.jsonl")); len(files) != 0 {
			t.Fatal("production wrote a shutdown journal")
		}
	} else {
		data, err := os.ReadFile(filepath.Join(dir, "call-"+st.CallID+".jsonl"))
		if err != nil || !bytes.Contains(data, []byte(`"reason":"server_shutdown"`)) || !bytes.Contains(data, []byte(`"type":"CALL_ENDED"`)) {
			t.Fatal("shutdown not persisted", err)
		}
	}
}

func TestConfigRejectsUnknownFields(t *testing.T) {
	file := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(file, []byte(`{"vn":"A","typo":1}`), 0600); err != nil {
		t.Fatal(err)
	}
	var c struct {
		VN string `json:"vn"`
	}
	if err := config.Read(file, &c); err == nil {
		t.Fatal("unknown setting accepted")
	}
}
