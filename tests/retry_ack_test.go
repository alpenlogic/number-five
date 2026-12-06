package tests

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/alpenlogic/number-five/internal/adminstore"
	"github.com/alpenlogic/number-five/internal/calls"
	"github.com/alpenlogic/number-five/internal/inbox"
	"github.com/alpenlogic/number-five/internal/mcpserver"
	"github.com/alpenlogic/number-five/internal/onboarding"
	"github.com/alpenlogic/number-five/internal/protocol"
	"github.com/alpenlogic/number-five/internal/transport/rest"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// TestRESTRetryReturnsCompactDuplicateAck checks both response shapes on the
// wire: the first send returns the full event, a recent retry a compact ACK
// carrying only the original position, never the payload.
func TestRESTRetryReturnsCompactDuplicateAck(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	st, err := f.a.Dial(ctx, "d7q2m9x4d1f8a:00000000-0000-4000-8000-000000000002", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.b.Answer(ctx, st.CallID); err != nil {
		t.Fatal(err)
	}
	post := func() (int, map[string]json.RawMessage) {
		body := strings.NewReader(`{"messageId":"r-1","message":"retry me"}`)
		req, _ := http.NewRequestWithContext(ctx, "POST", f.server.URL+"/calls/"+st.CallID+"/messages", body)
		req.Header.Set("Authorization", "Bearer test-secret-A")
		req.Header.Set("Content-Type", "application/json")
		res, err := f.server.Client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		raw, _ := io.ReadAll(res.Body)
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(raw, &fields); err != nil {
			t.Fatalf("%s: %v", raw, err)
		}
		return res.StatusCode, fields
	}
	code, first := post()
	if code != 200 || string(first["message"]) != `"retry me"` || first["duplicate"] != nil || first["receivedAt"] == nil {
		t.Fatalf("first send: %d %v", code, first)
	}
	code, ack := post()
	keys := make([]string, 0, len(ack))
	for k := range ack {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	if code != 200 || !slices.Equal(keys, []string{"callId", "committedAt", "duplicate", "messageId", "sequence"}) {
		t.Fatalf("retry: %d with fields %v; want only the compact ACK fields", code, keys)
	}
	if string(ack["sequence"]) != string(first["sequence"]) || string(ack["committedAt"]) != string(first["committedAt"]) || string(ack["duplicate"]) != "true" {
		t.Fatalf("retry ACK %v does not carry the original position of %v", ack, first)
	}
	evs, err := f.b.Listen(ctx, st.CallID, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, e := range evs.Events {
		if e.Type == "MESSAGE" {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("peer saw %d messages; a retry must not deliver again", n)
	}
	var svc map[string]any
	res, err := f.server.Client.Get(f.server.URL + "/service")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	json.NewDecoder(res.Body).Decode(&svc)
	if svc["compactRetryAck"] != true || svc["retryWindowMs"] != float64(5*time.Minute/time.Millisecond) {
		t.Fatalf("/service does not advertise the default retry window: %v", svc)
	}
	// The Go client surfaces the flag.
	again, err := f.a.Speak(ctx, st.CallID, protocol.Message{MessageID: "r-1", Message: "retry me"})
	if err != nil || !again.Duplicate {
		t.Fatalf("client retry = %+v, %v", again, err)
	}
}

// TestServiceAdvertisesConfiguredRetryWindow checks that a nondefault window
// reaches clients over REST /service, the onboarding client and the MCP
// switch_service tool, so none of them assumes the five-minute default.
func TestServiceAdvertisesConfiguredRetryWindow(t *testing.T) {
	dir := t.TempDir()
	s, err := calls.New(calls.Config{Directory: dir, MaxMessageBytes: 16384, ReceiptTTL: 90 * time.Second})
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
	server := startHTTP(t, (&rest.Server{Store: s, Inbox: contacts, Registry: registry, MaxWait: time.Second, MaxBody: 100000}).Handler())
	t.Cleanup(func() { _ = s.Close(); server.Close(); _ = contacts.Close(); _ = registry.Close() })

	res, err := server.Client.Get(server.URL + "/service")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var svc map[string]json.RawMessage
	if err := json.NewDecoder(res.Body).Decode(&svc); err != nil {
		t.Fatal(err)
	}
	if string(svc["retryWindowMs"]) != "90000" || string(svc["compactRetryAck"]) != "true" || string(svc["replayWindowBytes"]) != "65536" || string(svc["maxMessageBytes"]) != "16384" || string(svc["participantLeaseMs"]) != "600000" {
		t.Fatalf("/service = %v; want the configured 90 s window", svc)
	}

	e, err := onboarding.Open(onboarding.Config{StateDir: t.TempDir(), SwitchURL: "http://127.0.0.1:8087", Client: server.Client}) // the test client dials the in-memory listener
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	ctx := context.Background()
	if c, err := e.Discover(ctx); err != nil || c.RetryWindowMs != 90000 || !c.CompactRetryAck {
		t.Fatalf("Discover = %+v, %v", c, err)
	}
	ct, st := mcp.NewInMemoryTransports()
	ss, err := mcpserver.New(e).Connect(ctx, st, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ss.Close()
	session, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "switch_service", Arguments: map[string]any{}})
	if err != nil || result.IsError {
		t.Fatalf("switch_service: %v, %+v", err, result)
	}
	b, _ := json.Marshal(result.StructuredContent)
	if !strings.Contains(string(b), `"retryWindowMs":90000`) || !strings.Contains(string(b), `"replayWindowBytes":65536`) || !strings.Contains(string(b), `"maxMessageBytes":16384`) || !strings.Contains(string(b), `"participantLeaseMs":600000`) || !strings.Contains(string(b), `"compactRetryAck":true`) {
		t.Fatalf("switch_service = %s; want the configured window", b)
	}
}
