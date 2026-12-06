package rest

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alpenlogic/number-five/internal/calls"
	"github.com/alpenlogic/number-five/internal/events"
	"github.com/alpenlogic/number-five/internal/inbox"
	"github.com/alpenlogic/number-five/internal/protocol"
)

// revocable resolves only vnA's credential, until revoked.
type revocable struct {
	NumberRegistry
	revoked atomic.Bool
}

func (r *revocable) ResolveCredential(_ context.Context, token string) (string, error) {
	if token == "secret-A" && !r.revoked.Load() {
		return vnA, nil
	}
	return "", nil
}
func (r *revocable) KnownNumber(context.Context, string) (bool, error)   { return true, nil }
func (r *revocable) DisplayName(context.Context, string) (string, error) { return "", nil }
func (r *revocable) SwitchID() string                                    { return "d7q2m9x4d1f8a" }

type sse struct {
	ID, Event string
	Data      map[string]any
}

// openStream opens GET /events and returns a reader of its events.
func openStream(t *testing.T, base, token string) (func() sse, func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	req, _ := http.NewRequestWithContext(ctx, "GET", base+"/events", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("open: %d %s", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	lines := make(chan string, 64)
	go func() {
		defer close(lines)
		sc := bufio.NewScanner(resp.Body)
		for sc.Scan() {
			lines <- sc.Text()
		}
	}()
	next := func() sse {
		t.Helper()
		var e sse
		for {
			select {
			case l, ok := <-lines:
				if !ok {
					return sse{}
				}
				switch {
				case l == "":
					return e
				case strings.HasPrefix(l, "id: "):
					e.ID = l[4:]
				case strings.HasPrefix(l, "event: "):
					e.Event = l[7:]
				case strings.HasPrefix(l, "data: "):
					if err := json.Unmarshal([]byte(l[6:]), &e.Data); err != nil {
						t.Fatalf("data %q: %v", l, err)
					}
				}
			case <-time.After(5 * time.Second):
				t.Fatal("no event")
			}
		}
	}
	return next, func() { cancel(); resp.Body.Close() }
}

func TestEventStreamHintsWithoutContent(t *testing.T) {
	hub := events.New(1, 10, 16)
	store, err := calls.New(calls.Config{Directory: t.TempDir(), MaxMessageBytes: 4096, Hints: hub})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	contacts, err := inbox.New(inbox.Config{Directory: t.TempDir(), MaxMessageBytes: 4096})
	if err != nil {
		t.Fatal(err)
	}
	defer contacts.Close()
	s := &Server{Store: store, Inbox: contacts, Credentials: map[string]string{vnA: "secret-A", vnB: "secret-B"}, MaxBody: 16384, MaxWait: time.Second, Events: hub, DialTone: time.Hour}
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()
	do := func(method, path, token, body string, out any) {
		t.Helper()
		req, _ := http.NewRequest(method, srv.URL+path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil || resp.StatusCode != 200 {
			t.Fatalf("%s %s: %v %v", method, path, err, resp)
		}
		defer resp.Body.Close()
		if out != nil {
			json.NewDecoder(resp.Body).Decode(out)
		}
	}

	var svc map[string]any
	resp, _ := http.Get(srv.URL + "/service")
	json.NewDecoder(resp.Body).Decode(&svc)
	resp.Body.Close()
	if ev, _ := svc["events"].(map[string]any); ev["dialToneMs"] != float64(3600000) || ev["maxEventStreamsPerNumber"] != float64(1) || ev["complete"] != true {
		t.Fatalf("discovery %v", svc["events"])
	}

	next, closeA := openStream(t, srv.URL, "secret-A")
	defer closeA()
	if e := next(); e.Event != "dialtone" || e.ID != "1" || e.Data["at"] == nil {
		t.Fatalf("first event %+v", e)
	}
	// A second stream for the same number is refused, not evicting the first.
	req, _ := http.NewRequest("GET", srv.URL+"/events", nil)
	req.Header.Set("Authorization", "Bearer secret-A")
	if r, err := http.DefaultClient.Do(req); err != nil || r.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("second stream: %v %v", err, r)
	} else {
		r.Body.Close()
	}

	var st protocol.Status
	do("POST", "/calls", "secret-B", `{"destinationVN":"`+vnA+`"}`, &st)
	if e := next(); e.Event != "invitation" || e.Data["callId"] != st.CallID || len(e.Data) != 1 {
		t.Fatalf("invitation hint %+v", e)
	}
	do("POST", "/calls/"+st.CallID+"/answer", "secret-A", "", nil)
	if e := next(); e.Event != "call" || e.Data["callId"] != st.CallID {
		t.Fatalf("join hint %+v", e)
	}
	do("POST", "/calls/"+st.CallID+"/messages", "secret-B", `{"messageId":"m1","message":"private words"}`, nil)
	e := next()
	if e.Event != "call" || e.Data["callId"] != st.CallID || e.Data["sequence"] == nil {
		t.Fatalf("message hint %+v", e)
	}
	if raw, _ := json.Marshal(e.Data); strings.Contains(string(raw), "private") || strings.Contains(string(raw), vnB) {
		t.Fatalf("hint carries content: %s", raw)
	}
	if calls.DevelopmentTracing {
		var note protocol.ContactMessage
		do("POST", "/messages", "secret-B", `{"destinationVN":"`+vnA+`","messageId":"n1","message":"call me"}`, &note)
		if e := next(); e.Event != "note" || e.Data["sequence"] != float64(note.Sequence) || len(e.Data) != 1 {
			t.Fatalf("note hint %+v", e)
		}
	}
	if _, err := store.Announce(time.Hour, time.Minute, ""); err != nil {
		t.Fatal(err)
	}
	// The notice is also committed on the call; both hints may arrive.
	for e := next(); e.Event != "maintenance"; e = next() {
		if e.Event != "call" {
			t.Fatalf("maintenance hint %+v", e)
		}
	}
	do("DELETE", "/calls/"+st.CallID+"/participants/me", "secret-B", "", nil)
	if e := next(); e.Event != "call" || e.Data["callId"] != st.CallID {
		t.Fatalf("the event that ended A's connection was not hinted: %+v", e)
	}
}

func TestEventStreamEndsOnRevocationAndShutdown(t *testing.T) {
	hub := events.New(4, 10, 16)
	store, err := calls.New(calls.Config{Directory: t.TempDir(), MaxMessageBytes: 4096, Hints: hub})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	reg := &revocable{}
	s := &Server{Store: store, Registry: reg, MaxBody: 16384, MaxWait: time.Second, Events: hub, DialTone: 50 * time.Millisecond}
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()

	next, closeA := openStream(t, srv.URL, "secret-A")
	defer closeA()
	if e := next(); e.Event != "dialtone" {
		t.Fatalf("%+v", e)
	}
	if e := next(); e.Event != "dialtone" || e.ID != "2" {
		t.Fatalf("periodic dial tone %+v", e)
	}
	reg.revoked.Store(true)
	for e := next(); e.Event != ""; e = next() {
		if e.Event != "dialtone" {
			t.Fatalf("%+v", e)
		}
	}
	reg.revoked.Store(false)
	next, closeB := openStream(t, srv.URL, "secret-A")
	defer closeB()
	next()
	hub.Close()
	if e := next(); e.Event != "" {
		t.Fatalf("stream survived shutdown: %+v", e)
	}
	req, _ := http.NewRequest("GET", srv.URL+"/events", nil)
	req.Header.Set("Authorization", "Bearer secret-A")
	if r, err := http.DefaultClient.Do(req); err != nil || r.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("open after shutdown: %v %v", err, r)
	} else {
		r.Body.Close()
	}
}

// trunked stands in for a configured vtrunk; discovery only checks presence.
type trunked struct{ Trunk }

func TestEventStreamIsIncompleteWithATrunk(t *testing.T) {
	store, err := calls.New(calls.Config{Directory: t.TempDir(), MaxMessageBytes: 4096})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	hub := events.New(1, 10, 16)
	defer hub.Close()
	s := &Server{Store: store, MaxBody: 4096, MaxWait: time.Second, Events: hub, Trunk: trunked{}}
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, httptest.NewRequest("GET", "/service", nil))
	var svc map[string]any
	json.NewDecoder(w.Body).Decode(&svc)
	// Trunk calls are not hinted: stream-only clients must see that.
	if ev, _ := svc["events"].(map[string]any); ev == nil || ev["complete"] != false {
		t.Fatalf("discovery %v", svc["events"])
	}
}

func TestNoEventsRouteWithoutAHub(t *testing.T) {
	store, err := calls.New(calls.Config{Directory: t.TempDir(), MaxMessageBytes: 4096})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	s := &Server{Store: store, Credentials: map[string]string{vnA: "secret-A"}, MaxBody: 4096, MaxWait: time.Second}
	h := s.Handler()
	r := httptest.NewRequest("GET", "/events", nil)
	r.Header.Set("Authorization", "Bearer secret-A")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 404 {
		t.Fatalf("%d", w.Code)
	}
	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/service", nil))
	if strings.Contains(w.Body.String(), `"events"`) {
		t.Fatal("discovery advertises events without a hub")
	}
}
