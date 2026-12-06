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

// Through vphone_dial: the dial's messageId is returned, kept in an error
// unless the message was left, and reusable, so a redial or a note after an
// uncertain failure leaves the message once.
func TestDialMessageIDIsVisibleAndReusableThroughTheTool(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var mu sync.Mutex
	var deposited []string
	var failing bool
	store, err := calls.New(calls.Config{Directory: t.TempDir(), MaxMessageBytes: 4096,
		ActiveCallLimit: func(context.Context, string) (int, error) { return 1, nil },
		DepositDialMessage: func(caller, callee string, m protocol.DialMessage) (uint64, error) {
			mu.Lock()
			defer mu.Unlock()
			if failing {
				return 0, calls.ErrUnavailable
			}
			deposited = append(deposited, m.MessageID)
			return uint64(len(deposited)), nil
		}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	const a, b, c = "d7q2m9x4d1f8a:00000000-0000-4000-8000-0000000000a1", "d7q2m9x4d1f8a:00000000-0000-4000-8000-0000000000b1", "d7q2m9x4d1f8a:00000000-0000-4000-8000-0000000000c1"
	credentials := map[string]string{a: "dialmsg-a", b: "dialmsg-b", c: "dialmsg-c"}
	handler := (&rest.Server{Store: store, Credentials: credentials, MaxBody: 16384, MaxWait: time.Second}).Handler()
	client := &http.Client{Transport: testTransport(func(r *http.Request) (*http.Response, error) {
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w.Result(), nil
	})}
	sessions := map[string]*mcp.ClientSession{}
	for vn := range credentials {
		dir := t.TempDir()
		e, err := onboarding.Open(onboarding.Config{StateDir: dir, SwitchURL: "http://127.0.0.1:8087", Client: client})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { e.Close() })
		identity, _ := json.Marshal(map[string]string{"vn": vn, "credential": credentials[vn]})
		if err := os.WriteFile(filepath.Join(dir, "identity.json"), identity, 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "processed-cursors.json"), []byte(`{"inboxAfter":0,"calls":{}}`), 0600); err != nil {
			t.Fatal(err)
		}
		ct, st := mcp.NewInMemoryTransports()
		ss, err := New(e).Connect(ctx, st, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { ss.Close() })
		cs, err := mcp.NewClient(&mcp.Implementation{Name: "dialmsg-test", Version: "1"}, nil).Connect(ctx, ct, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { cs.Close() })
		sessions[vn] = cs
	}
	call := func(vn, tool string, args map[string]any) (map[string]any, string) {
		t.Helper()
		result, err := sessions[vn].CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: args})
		if err != nil {
			t.Fatalf("%s: %v", tool, err)
		}
		if result.IsError {
			text := ""
			for _, c := range result.Content {
				if tc, ok := c.(*mcp.TextContent); ok {
					text += tc.Text
				}
			}
			return nil, text
		}
		var out map[string]any
		data, _ := json.Marshal(result.StructuredContent)
		json.Unmarshal(data, &out)
		return out, ""
	}

	// A connected dial returns its call and its message's generated ID.
	out, refused := call(a, "vphone_dial", map[string]any{"destinationVN": b, "message": "PR 134 is ready"})
	if refused != "" || out["callId"] == "" || out["messageId"] == nil || out["messageId"] == "" {
		t.Fatalf("dial result %v %q; want callId and messageId", out, refused)
	}
	callID := out["callId"].(string)
	if _, refused := call(b, "vphone_answer", map[string]any{"callId": callID, "untrusted": true}); refused != "" {
		t.Fatalf("answer: %s", refused)
	}

	// B is busy: a message given its own ID is left, once per ID however
	// often the dial is repeated, and the error says it was left.
	for range 2 {
		if _, refused := call(c, "vphone_dial", map[string]any{"destinationVN": b, "message": "call me back", "messageId": "callback-1"}); !strings.Contains(refused, "was left") || strings.Contains(refused, "messageId is") {
			t.Fatalf("busy dial with a message: %q", refused)
		}
	}
	mu.Lock()
	if len(deposited) != 2 || deposited[0] != "callback-1" || deposited[1] != "callback-1" {
		t.Fatalf("deposited IDs %v; want callback-1 handed over each time, so the inbox keeps one", deposited)
	}
	failing = true
	mu.Unlock()

	// Not left: the error keeps the ID, so a redial or note can reuse it.
	if _, refused := call(c, "vphone_dial", map[string]any{"destinationVN": b, "message": "call me back", "messageId": "callback-2"}); !strings.Contains(refused, "could not be left") || !strings.Contains(refused, "messageId is callback-2") {
		t.Fatalf("busy dial whose message was not left: %q", refused)
	}
}
