package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alpenlogic/number-five/internal/onboarding"
	"github.com/alpenlogic/number-five/internal/protocol"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const streamTone = `{"at":"2026-11-08T00:00:00Z"}`

// streamSwitch is a fake switch: /service advertises events as given, each
// GET /events hands the test a writer, and the inbox serves notes added so far.
type streamSwitch struct {
	events  string
	mu      sync.Mutex
	counts  map[string]int
	notes   []string
	streams chan *io.PipeWriter
	reports chan string
}

func (f *streamSwitch) count(path string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.counts[path]
}

func (f *streamSwitch) addNote(seq int, text string) {
	f.mu.Lock()
	f.notes = append(f.notes, fmt.Sprintf(`{"sequence":%d,"sourceVN":"d7q2m9x4d1f8a:00000000-0000-4000-8000-000000000001","message":%q}`, seq, text))
	f.mu.Unlock()
}

func streamHarness(t *testing.T, ctx context.Context, events, transport string, guard func() error) (*streamSwitch, mcp.Connection) {
	f, conn, _ := streamRinger(t, ctx, events, transport, guard)
	return f, conn
}

func streamRinger(t *testing.T, ctx context.Context, events, transport string, guard func() error) (*streamSwitch, mcp.Connection, *Ringer) {
	t.Helper()
	f := &streamSwitch{events: events, counts: map[string]int{}, streams: make(chan *io.PipeWriter, 4), reports: make(chan string, 16)}
	client := &http.Client{Transport: testTransport(func(r *http.Request) (*http.Response, error) {
		f.mu.Lock()
		f.counts[r.URL.Path]++
		notes := strings.Join(f.notes, ",")
		f.mu.Unlock()
		w := httptest.NewRecorder()
		switch r.URL.Path {
		case "/healthz":
		case "/service":
			svc := `{"protocolVersion":3,"switchId":"d7q2m9x4d1f8a","authentication":"bearer","participantLeaseMs":600`
			if f.events != "" {
				svc += `,"events":` + f.events
			}
			io.WriteString(w, svc+"}")
		case "/events":
			pr, pw := io.Pipe()
			go func() { <-r.Context().Done(); pw.CloseWithError(r.Context().Err()) }()
			f.streams <- pw
			res := w.Result()
			res.Header.Set("Content-Type", "text/event-stream")
			res.Body = pr
			return res, nil
		case "/invitations":
			io.WriteString(w, `[]`)
		case "/inbox":
			io.WriteString(w, `{"messages":[`+notes+`]}`)
		case "/calls/c1/events":
			io.WriteString(w, `{"events":[]}`)
		default:
			w.WriteHeader(404)
		}
		return w.Result(), nil
	})}
	dir := t.TempDir()
	e, err := onboarding.Open(onboarding.Config{StateDir: dir, SwitchURL: "http://127.0.0.1:18087", Client: client})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { e.Close() })
	saveTestIdentity(t, dir)
	if err := os.WriteFile(filepath.Join(dir, "processed-cursors.json"), []byte(`{"inboxAfter":0,"calls":{}}`), 0600); err != nil {
		t.Fatal(err)
	}
	serverT, clientT := mcp.NewInMemoryTransports()
	ringer := NewRinger(serverT)
	ringer.Transport, ringer.Guard = transport, guard
	ringer.Report = func(line string) { f.reports <- line }
	startRinger(t, ctx, e, ringer)
	go NewChannel(e, ringer).Run(ctx, ringer)
	conn, err := clientT.Connect(ctx)
	if err != nil {
		t.Fatal(err)
	}
	id, _ := jsonrpc.MakeID(float64(1))
	conn.Write(ctx, &jsonrpc.Request{ID: id, Method: "initialize", Params: json.RawMessage(`{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"test","version":"1"}}`)})
	if _, err := conn.Read(ctx); err != nil {
		t.Fatal(err)
	}
	conn.Write(ctx, &jsonrpc.Request{Method: "notifications/initialized", Params: json.RawMessage(`{}`)})
	return f, conn, ringer
}

// rings gathers ring kinds and sequences for d.
func rings(ctx context.Context, conn mcp.Connection, d time.Duration) []string {
	var got []string
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		readCtx, done := context.WithDeadline(ctx, deadline)
		msg, err := conn.Read(readCtx)
		done()
		if err != nil {
			break
		}
		if req, ok := msg.(*jsonrpc.Request); ok && req.Method == channelNotification {
			var ev struct{ Meta map[string]string }
			json.Unmarshal(req.Params, &ev)
			got = append(got, ev.Meta["kind"]+":"+ev.Meta["sequence"])
		}
	}
	return got
}

func (f *streamSwitch) stream(t *testing.T) *io.PipeWriter {
	t.Helper()
	select {
	case w := <-f.streams:
		return w
	case <-time.After(5 * time.Second):
		t.Fatal("the ringer never opened the event stream")
		return nil
	}
}

func (f *streamSwitch) report(t *testing.T, want string) {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		select {
		case line := <-f.reports:
			if strings.Contains(line, want) {
				return
			}
		case <-deadline:
			t.Fatalf("no report containing %q", want)
		}
	}
}

func TestStreamRingsOnHintsAndDialTonesReadNothing(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	f, conn := streamHarness(t, ctx, `{"dialToneMs":30000,"maxEventStreamsPerNumber":8,"complete":true}`, RingStream, nil)
	f.addNote(1, "before the stream")
	w := f.stream(t)
	fmt.Fprintf(w, "id: 1\nevent: dialtone\ndata: %s\n\n", streamTone)
	// The connect's first tone starts one full read.
	if got := rings(ctx, conn, time.Second); len(got) != 1 || got[0] != "note:1" {
		t.Fatalf("after connect rang %v; want the waiting note", got)
	}
	reads := f.count("/inbox")
	for id := 2; id < 5; id++ {
		fmt.Fprintf(w, "id: %d\nevent: dialtone\ndata: %s\n\n", id, streamTone)
	}
	time.Sleep(300 * time.Millisecond)
	if f.count("/inbox") != reads {
		t.Fatal("a dial tone triggered a read")
	}
	f.addNote(2, "new")
	fmt.Fprint(w, "id: 5\nevent: note\ndata: {\"sequence\":2}\n\n")
	if got := rings(ctx, conn, time.Second); len(got) != 1 || got[0] != "note:2" {
		t.Fatalf("after a note hint rang %v; want note 2 once", got)
	}
	if f.count("/events") != 1 {
		t.Fatalf("opened %d streams", f.count("/events"))
	}
}

func TestStreamModeNeverPollsAnIncompleteOrAbsentStream(t *testing.T) {
	for name, events := range map[string]string{"incomplete": `{"dialToneMs":30000,"maxEventStreamsPerNumber":8,"complete":false}`, "unavailable": ""} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			f, conn := streamHarness(t, ctx, events, RingStream, nil)
			f.addNote(1, "waiting")
			f.report(t, "event stream "+name+" on this switch; stream mode does not poll")
			if got := rings(ctx, conn, 500*time.Millisecond); len(got) != 0 || f.count("/inbox") != 0 || f.count("/events") != 0 {
				t.Fatalf("stream mode fell back: rang %v, %d inbox reads, %d streams", got, f.count("/inbox"), f.count("/events"))
			}
		})
	}
}

func TestAutoPollsOnlyWhenTheSwitchConfirmsNoCompleteStream(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	f, conn := streamHarness(t, ctx, `{"dialToneMs":30000,"maxEventStreamsPerNumber":8,"complete":false}`, RingAuto, nil)
	f.addNote(1, "waiting")
	f.report(t, "event stream incomplete on this switch; polling")
	if got := rings(ctx, conn, time.Second); len(got) != 1 || f.count("/events") != 0 {
		t.Fatalf("auto on an incomplete stream rang %v with %d streams; want polling", got, f.count("/events"))
	}
}

func TestStreamGuardFencesBeforeOpening(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var mu sync.Mutex
	fenced := false
	guard := func() error {
		mu.Lock()
		defer mu.Unlock()
		if fenced {
			return ErrFenced
		}
		return nil
	}
	f, conn := streamHarness(t, ctx, `{"dialToneMs":30000,"maxEventStreamsPerNumber":8,"complete":true}`, RingStream, guard)
	w := f.stream(t)
	fmt.Fprintf(w, "id: 1\nevent: dialtone\ndata: %s\n\n", streamTone)
	rings(ctx, conn, 300*time.Millisecond)
	mu.Lock()
	fenced = true
	mu.Unlock()
	f.addNote(1, "after the release")
	fmt.Fprint(w, "id: 2\nevent: note\ndata: {\"sequence\":1}\n\n")
	w.Close() // the line drops: reopening must check the guard first
	if got := rings(ctx, conn, 2*time.Second); len(got) != 0 {
		t.Fatalf("rang %v after the guard fenced", got)
	}
	if f.count("/events") != 1 {
		t.Fatalf("reopened the stream after the guard fenced: %d opens", f.count("/events"))
	}
}

func TestStreamRenewsTheLeaseOfAJoinedCallWithoutHints(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	f, conn, ringer := streamRinger(t, ctx, `{"dialToneMs":30000,"maxEventStreamsPerNumber":8,"complete":true}`, RingStream, nil)
	w := f.stream(t)
	fmt.Fprintf(w, "id: 1\nevent: dialtone\ndata: %s\n\n", streamTone)
	rings(ctx, conn, 300*time.Millisecond)
	idle := f.count("/calls/c1/events")
	time.Sleep(500 * time.Millisecond)
	if f.count("/calls/c1/events") != idle || idle != 0 {
		t.Fatal("read a call it is not on")
	}
	ringer.join(protocol.Status{CallID: "c1", ConnectionID: "k1"})
	// A 600 ms lease is renewed at least every 200 ms, with no hint at all.
	time.Sleep(time.Second)
	if n := f.count("/calls/c1/events"); n < 3 {
		t.Fatalf("%d call reads in a second; the participant lease would lapse", n)
	}
}
