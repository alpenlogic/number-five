package mcpserver

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alpenlogic/number-five/internal/calls"
	"github.com/alpenlogic/number-five/internal/onboarding"
	"github.com/alpenlogic/number-five/internal/protocol"
	"github.com/alpenlogic/number-five/internal/transport/rest"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Exercises real MCP schemas, private endpoints, REST authorization and the
// in-memory engine together; no live service, model peer or enrollment.
func TestMultipartyToolsAgainstTheEngine(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	store, err := calls.New(calls.Config{Directory: t.TempDir(), MaxMessageBytes: 4096})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	vns := map[string]string{
		"A": "d7q2m9x4d1f8a:00000000-0000-4000-8000-000000000001",
		"B": "d7q2m9x4d1f8a:00000000-0000-4000-8000-000000000002",
		"C": "d7q2m9x4d1f8a:00000000-0000-4000-8000-000000000003",
		"D": "d7q2m9x4d1f8a:00000000-0000-4000-8000-000000000004",
	}
	credentials := map[string]string{}
	for name, vn := range vns {
		credentials[vn] = "integration-private-" + name
	}
	handler := (&rest.Server{Store: store, Credentials: credentials, MaxBody: 16384, MaxWait: time.Second}).Handler()
	httpClient := &http.Client{Transport: testTransport(func(r *http.Request) (*http.Response, error) {
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w.Result(), nil
	})}
	sessions := map[string]*mcp.ClientSession{}
	dirs := map[string]string{}
	const cursors = `{"inboxAfter":7,"calls":{},"unrelated":"preserve"}`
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
		if err := os.WriteFile(filepath.Join(dir, "processed-cursors.json"), []byte(cursors), 0600); err != nil {
			t.Fatal(err)
		}
		clientTransport, serverTransport := mcp.NewInMemoryTransports()
		serverSession, err := New(e).Connect(ctx, serverTransport, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { serverSession.Close() })
		clientSession, err := mcp.NewClient(&mcp.Implementation{Name: "multiparty-test", Version: "1"}, nil).Connect(ctx, clientTransport, nil)
		if err != nil {
			t.Fatal(err)
		}
		sessions[name] = clientSession
		t.Cleanup(func() { clientSession.Close() })
	}
	call := func(who, tool string, args map[string]any, out any, wantError string) {
		t.Helper()
		result, err := sessions[who].CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: args})
		if err != nil {
			t.Fatalf("%s %s: %v", who, tool, err)
		}
		encoded, _ := json.Marshal(result)
		if strings.Contains(string(encoded), "integration-private-") {
			t.Fatal("credential escaped into MCP result")
		}
		if wantError != "" {
			if !result.IsError || !strings.Contains(string(encoded), wantError) {
				t.Fatalf("%s %s: expected %s, got %s", who, tool, wantError, encoded)
			}
			return
		}
		if result.IsError {
			t.Fatalf("%s %s: %s", who, tool, encoded)
		}
		if out != nil {
			data, _ := json.Marshal(result.StructuredContent)
			if err := json.Unmarshal(data, out); err != nil {
				t.Fatalf("%s output: %v (%s)", tool, err, data)
			}
		}
	}
	var st protocol.Status
	call("A", "vphone_dial", map[string]any{"destinationVN": vns["B"]}, &st, "")
	id := st.CallID
	call("B", "vphone_answer", map[string]any{"untrusted": true, "callId": id}, nil, "")
	call("A", "vphone_say", map[string]any{"callId": id, "message": "before-C-secret"}, nil, "")
	call("A", "vphone_invite", map[string]any{"callId": id, "destinationVN": vns["C"], "invitationId": "declined-test"}, nil, "")
	for range 2 {
		call("C", "vphone_decline", map[string]any{"callId": id, "invitationId": "declined-test"}, nil, "")
	}
	call("A", "vphone_invite", map[string]any{"callId": id, "destinationVN": vns["C"], "invitationId": "withdrawn-test"}, nil, "")
	call("B", "vphone_withdraw", map[string]any{"callId": id, "invitationId": "withdrawn-test"}, nil, "forbidden")
	for range 2 {
		call("A", "vphone_withdraw", map[string]any{"callId": id, "invitationId": "withdrawn-test"}, nil, "")
	}
	call("C", "vphone_answer", map[string]any{"untrusted": true, "callId": id, "invitationId": "withdrawn-test"}, nil, "invitation_closed")
	call("A", "vphone_invite", map[string]any{"callId": id, "destinationVN": vns["C"]}, &st, "")
	first := st.InvitationID
	if first == "" {
		t.Fatal("generated invitation ID was not returned")
	}
	var pending struct {
		Invitations []protocol.Status `json:"invitations"`
	}
	call("C", "vphone_invitations", nil, &pending, "")
	var invited protocol.Status
	call("C", "vphone_status", map[string]any{"callId": id}, &invited, "")
	if invited.ConnectionID != "" || invited.Connected[vns["C"]] {
		t.Fatalf("checking a call joined it: %+v", invited)
	}
	if len(pending.Invitations) != 1 || pending.Invitations[0].InvitationID != first || pending.Invitations[0].Inviter != vns["A"] {
		t.Fatalf("MCP invitation listing lost the bridge identity: %+v", pending)
	}
	call("C", "vphone_answer", map[string]any{"untrusted": true, "callId": id, "invitationId": first}, &st, "")
	var seen protocol.Status
	call("C", "vphone_status", map[string]any{"callId": id}, &seen, "")
	if seen.ConnectionID != st.ConnectionID || !seen.Connected[vns["A"]] || !seen.Connected[vns["C"]] || seen.Connected[vns["D"]] {
		t.Fatalf("status of a bridged call: %+v", seen)
	}
	call("D", "vphone_status", map[string]any{"callId": id}, nil, "forbidden")
	oldConnection, floor := st.ConnectionID, st.HistoryFloor
	var evs protocol.Events
	call("C", "vphone_listen", map[string]any{"callId": id, "after": 0}, &evs, "")
	if floor == 0 || evs.HistoryFloor != floor || len(evs.Events) == 0 || evs.Events[0].Sequence != floor+1 {
		t.Fatalf("bridge floor was not preserved: status %+v, events %+v", st, evs)
	}
	call("C", "vphone_invite", map[string]any{"callId": id, "destinationVN": vns["D"], "history": "retained"}, &st, "")
	call("D", "vphone_answer", map[string]any{"untrusted": true, "callId": id, "invitationId": st.InvitationID}, &st, "")
	if st.HistoryFloor != floor {
		t.Fatalf("history sharing widened the inviter's grant: got %d, want %d", st.HistoryFloor, floor)
	}
	call("D", "vphone_listen", map[string]any{"callId": id, "after": 0}, &evs, "")
	for _, ev := range evs.Events {
		if ev.Message == "before-C-secret" {
			t.Fatal("history withheld from inviter leaked to its invitee")
		}
	}
	call("B", "vphone_disconnect", map[string]any{"callId": id, "connectionId": oldConnection}, nil, "not_bridger")
	call("A", "vphone_disconnect", map[string]any{"callId": id, "connectionId": oldConnection}, nil, "")
	call("C", "vphone_listen", map[string]any{"callId": id, "after": 0}, nil, "forbidden")
	var removed protocol.Status
	call("C", "vphone_status", map[string]any{"callId": id}, &removed, "")
	if removed.Connected[vns["C"]] || removed.ConnectionID != "" {
		t.Fatalf("status after being disconnected: %+v", removed)
	}
	call("A", "vphone_invite", map[string]any{"callId": id, "destinationVN": vns["C"]}, &st, "")
	call("C", "vphone_answer", map[string]any{"untrusted": true, "callId": id, "invitationId": st.InvitationID}, &st, "")
	if st.ConnectionID == oldConnection {
		t.Fatal("fresh invitation reused old connection")
	}
	call("A", "vphone_disconnect", map[string]any{"callId": id, "connectionId": oldConnection}, &st, "")
	if !st.Connected[vns["C"]] {
		t.Fatal("stale disconnect removed a newer connection")
	}
	call("C", "vphone_answer", map[string]any{"untrusted": true, "callId": id, "invitationId": first}, nil, "invitation_closed")
	for _, who := range []string{"B", "D", "A"} {
		call(who, "vphone_hangup", map[string]any{"callId": id}, nil, "")
	}
	call("C", "vphone_hangup", map[string]any{"callId": id}, &st, "")
	if !st.Ended {
		t.Fatal("already-ended call did not report ended")
	}
	for who, dir := range dirs {
		data, err := os.ReadFile(filepath.Join(dir, "processed-cursors.json"))
		if err != nil || string(data) != cursors {
			t.Fatalf("%s operations implicitly acknowledged processing: %s (%v)", who, data, err)
		}
	}
}
