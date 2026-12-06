package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/alpenlogic/number-five/internal/calls"
	"github.com/alpenlogic/number-five/internal/onboarding"
	"github.com/alpenlogic/number-five/internal/transport/rest"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// An assigned number's tool results carry the holder's names for the numbers
// in them, read live; the VN fields are unchanged and a name grants nothing.
func TestToolResultsCarryHolderNames(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	store, err := calls.New(calls.Config{Directory: t.TempDir(), MaxMessageBytes: 4096})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	const dev, rev = "d7q2m9x4d1f8a:00000000-0000-4000-8000-000000000001", "d7q2m9x4d1f8a:00000000-0000-4000-8000-000000000002"
	credentials := map[string]string{dev: "names-private-dev", rev: "names-private-rev"}
	handler := (&rest.Server{Store: store, Credentials: credentials, MaxBody: 16384, MaxWait: time.Second}).Handler()
	client := &http.Client{Transport: testTransport(func(r *http.Request) (*http.Response, error) {
		w := httptest.NewRecorder()
		// Contact notes are development-only routes; serve the inbox here so
		// the production build runs the same check.
		if r.URL.Path == "/inbox" {
			io.WriteString(w, `{"messages":[{"sequence":1,"type":"CONTACT_MESSAGE","sourceVN":"`+dev+`","destinationVN":"`+rev+`","message":"later"}]}`)
			return w.Result(), nil
		}
		handler.ServeHTTP(w, r)
		return w.Result(), nil
	})}
	names := map[string]string{dev: "Dev"}
	var trustErr error
	ringer := NewRinger(nil)
	ringer.Trust = func() (map[string]bool, map[string]string, error) { return map[string]bool{dev: true}, names, trustErr }
	sessions := map[string]*mcp.ClientSession{}
	// Rev is assigned with a channel here; plain assigned mode is tested from
	// 5xb-mcp's own startup.
	build := map[string]func(*onboarding.Endpoint) *mcp.Server{dev: New, rev: func(e *onboarding.Endpoint) *mcp.Server { return NewChannel(e, ringer) }}
	for vn, server := range build {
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
		ss, err := server(e).Connect(ctx, st, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { ss.Close() })
		cs, err := mcp.NewClient(&mcp.Implementation{Name: "names-test", Version: "1"}, nil).Connect(ctx, ct, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { cs.Close() })
		sessions[vn] = cs
	}
	call := func(vn, tool string, args map[string]any) map[string]any {
		t.Helper()
		result, err := sessions[vn].CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: args})
		if err != nil || result.IsError {
			data, _ := json.Marshal(result)
			t.Fatalf("%s: %v %s", tool, err, data)
		}
		var out map[string]any
		data, _ := json.Marshal(result.StructuredContent)
		json.Unmarshal(data, &out)
		return out
	}
	named := func(out map[string]any) string {
		n, _ := out["names"].(map[string]any)
		s, _ := n[dev].(string)
		return s
	}
	callID := call(dev, "vphone_dial", map[string]any{"destinationVN": rev})["callId"].(string)
	if out := call(rev, "vphone_invitations", nil); named(out) != "Dev" {
		t.Fatalf("invitations: %v", out)
	}
	call(rev, "vphone_answer", map[string]any{"callId": callID})
	call(dev, "vphone_say", map[string]any{"callId": callID, "message": "hello"})
	if out := call(rev, "vphone_listen", map[string]any{"callId": callID, "after": 0}); named(out) != "Dev" || out["events"] == nil {
		t.Fatalf("listen keeps its fields and adds names: %v", out)
	}
	if out := call(rev, "vphone_status", map[string]any{"callId": callID}); named(out) != "Dev" || out["callId"] != callID || out["events"] != nil {
		t.Fatalf("status keeps its fields and adds names: %v", out)
	}
	out := call(rev, "vphone_inbox", nil)
	msgs, _ := out["messages"].([]any)
	if named(out) != "Dev" || len(msgs) != 1 || msgs[0].(map[string]any)["sourceVN"] != dev {
		t.Fatalf("inbox: %v", out)
	}
	// A rename applies at once; an unreadable list or an unassigned number names nothing.
	names[dev] = "Builder"
	if named(call(rev, "vphone_inbox", nil)) != "Builder" {
		t.Fatal("names are read at each call")
	}
	trustErr = errors.New("unreadable")
	if _, ok := call(rev, "vphone_inbox", nil)["names"]; ok {
		t.Fatal("an unreadable list names nothing")
	}
	if _, ok := call(dev, "vphone_listen", map[string]any{"callId": callID, "after": 0})["names"]; ok {
		t.Fatal("an unassigned number's results carry no names")
	}
}
