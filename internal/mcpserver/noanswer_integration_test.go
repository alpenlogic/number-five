package mcpserver

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alpenlogic/number-five/internal/calls"
	"github.com/alpenlogic/number-five/internal/onboarding"
	"github.com/alpenlogic/number-five/internal/protocol"
	"github.com/alpenlogic/number-five/internal/transport/rest"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Ring timeouts and busy dials through the real tools, REST and engine.
func TestRingTimeoutAndBusyThroughTheTools(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var mu sync.Mutex
	var timers []func()
	var rings []time.Duration
	store, err := calls.New(calls.Config{Directory: t.TempDir(), MaxMessageBytes: 4096,
		ActiveCallLimit: func(context.Context, string) (int, error) { return 1, nil },
		BusyCall:        func(string, string) string { return "attempt-1" },
		AfterFunc: func(d time.Duration, f func()) *time.Timer {
			mu.Lock()
			defer mu.Unlock()
			rings, timers = append(rings, d), append(timers, f)
			return nil
		}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	vns := map[string]string{
		"A": "d7q2m9x4d1f8a:00000000-0000-4000-8000-00000000000a",
		"B": "d7q2m9x4d1f8a:00000000-0000-4000-8000-00000000000b",
		"C": "d7q2m9x4d1f8a:00000000-0000-4000-8000-00000000000c",
	}
	credentials := map[string]string{}
	for name, vn := range vns {
		credentials[vn] = "noanswer-private-" + name
	}
	handler := (&rest.Server{Store: store, Credentials: credentials, MaxBody: 16384, MaxWait: time.Second}).Handler()
	httpClient := &http.Client{Transport: testTransport(func(r *http.Request) (*http.Response, error) {
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w.Result(), nil
	})}
	sessions := map[string]*mcp.ClientSession{}
	dirs := map[string]string{}
	for name, vn := range vns {
		dir := t.TempDir()
		dirs[name] = dir
		e, err := onboarding.Open(onboarding.Config{StateDir: dir, SwitchURL: "http://127.0.0.1:8087", Client: httpClient})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { e.Close() })
		identity, _ := json.Marshal(map[string]string{"vn": vn, "credential": credentials[vn]})
		if err := os.WriteFile(filepath.Join(dir, "identity.json"), identity, 0600); err != nil {
			t.Fatal(err)
		}
		clientTransport, serverTransport := mcp.NewInMemoryTransports()
		serverSession, err := New(e).Connect(ctx, serverTransport, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { serverSession.Close() })
		clientSession, err := mcp.NewClient(&mcp.Implementation{Name: "noanswer-test", Version: "1"}, nil).Connect(ctx, clientTransport, nil)
		if err != nil {
			t.Fatal(err)
		}
		sessions[name] = clientSession
		t.Cleanup(func() { clientSession.Close() })
	}
	call := func(who, tool string, args map[string]any, out any) (string, bool) {
		t.Helper()
		result, err := sessions[who].CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: args})
		if err != nil {
			t.Fatalf("%s %s: %v", who, tool, err)
		}
		encoded, _ := json.Marshal(result)
		if out != nil && !result.IsError {
			data, _ := json.Marshal(result.StructuredContent)
			if err := json.Unmarshal(data, out); err != nil {
				t.Fatalf("%s output: %v (%s)", tool, err, data)
			}
		}
		return string(encoded), result.IsError
	}

	// A's own setting rings for 20 s; the tool argument overrides it.
	if err := os.WriteFile(filepath.Join(dirs["A"], "settings.json"), []byte(`{"ringTimeoutSeconds":20}`), 0600); err != nil {
		t.Fatal(err)
	}
	var st protocol.Status
	if text, failed := call("A", "vphone_dial", map[string]any{"destinationVN": vns["B"]}, &st); failed || st.RingDeadline == nil {
		t.Fatalf("dial: %s", text)
	}
	mu.Lock()
	got, fire := rings[len(rings)-1], timers[len(timers)-1]
	mu.Unlock()
	if got != 20*time.Second {
		t.Fatalf("settings.json ring %v", got)
	}
	// Either party can check the call; someone else cannot.
	for _, who := range []string{"A", "B"} {
		var seen protocol.Status
		if text, failed := call(who, "vphone_status", map[string]any{"callId": st.CallID}, &seen); failed || seen.Ended || seen.Caller != vns["A"] || seen.RingDeadline == nil || seen.Connected[vns["B"]] {
			t.Fatalf("%s's status while ringing: %s", who, text)
		}
	}
	if text, failed := call("C", "vphone_status", map[string]any{"callId": st.CallID}, nil); !failed {
		t.Fatalf("a stranger read the call: %s", text)
	}
	// A listen already waiting when the ring times out gets the final page.
	var heard listenResult
	done := make(chan struct{})
	go func() {
		defer close(done)
		call("A", "vphone_listen", map[string]any{"callId": st.CallID, "after": st.LastSequence, "waitMs": 1000}, &heard)
	}()
	time.Sleep(200 * time.Millisecond)
	fire()
	<-done
	var ended protocol.Status
	// A production switch keeps nothing once a call ends.
	if text, failed := call("A", "vphone_status", map[string]any{"callId": st.CallID}, &ended); calls.DevelopmentTracing && (failed || !ended.Ended) ||
		!calls.DevelopmentTracing && (!failed || !strings.Contains(text, "the call is gone")) {
		t.Fatalf("status after no_answer: %s", text)
	}
	// This switch has no contact inbox, so no message is suggested.
	if !heard.Ended || !strings.Contains(heard.Notice, "No answer") || strings.Contains(heard.Notice, "vphone_note") {
		t.Fatalf("listen after no_answer: %+v", heard)
	}
	if text, failed := call("A", "vphone_dial", map[string]any{"destinationVN": vns["B"], "ringTimeoutSeconds": 4}, nil); !failed {
		t.Fatalf("4 s ring accepted: %s", text)
	}

	// B on a call with A: C's dial is busy, recorded, and offers a message.
	call("A", "vphone_dial", map[string]any{"destinationVN": vns["B"], "ringTimeoutSeconds": 30}, &st)
	call("B", "vphone_answer", map[string]any{"callId": st.CallID, "untrusted": true}, nil)
	if text, failed := call("C", "vphone_dial", map[string]any{"destinationVN": vns["B"]}, nil); !failed || !strings.Contains(text, "missed call") || !strings.Contains(text, "vphone_note") {
		t.Fatalf("busy dial: %s", text)
	}
	// With a message, the busy reply says what became of it: this switch
	// keeps no notes, so it was not left, and nothing claims it was.
	if text, failed := call("C", "vphone_dial", map[string]any{"destinationVN": vns["B"], "message": "PR 130 is ready"}, nil); !failed || !strings.Contains(text, "could not be left") || strings.Contains(text, "was left for them") {
		t.Fatalf("busy dial with a message: %s", text)
	}
}
