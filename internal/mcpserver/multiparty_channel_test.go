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
	"testing"
	"time"

	"github.com/alpenlogic/number-five/internal/onboarding"
	"github.com/alpenlogic/number-five/internal/protocol"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Only Write is used by ringPending; embedding the interface keeps the
// recorder focused on observable notifications rather than running a host.
type ringRecorder struct {
	mcp.Connection
	notifications []json.RawMessage
}

func TestBridgeInviteUncertainFailureKeepsIDAndCursors(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	sent := make(chan protocol.Invite, 2)
	cursor := []byte(`{"inboxAfter":7,"calls":{"c9":12},"unrelated":"preserve"}`)
	conn, dir := ringHarness(t, ctx, func(w *httptest.ResponseRecorder, r *http.Request) {
		if r.URL.Path != "/calls/c9/invitations" || r.Method != http.MethodPost {
			w.WriteHeader(404)
			return
		}
		var in protocol.Invite
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			t.Error(err)
		}
		sent <- in
		if in.History != "none" {
			t.Errorf("implicit history = %q; want none", in.History)
		}
		// Simulate a response lost after acceptance. Neither this diagnostic
		// payload nor the saved bearer credential may reach tool output.
		w.WriteHeader(http.StatusServiceUnavailable)
		io.WriteString(w, "private diagnostic payload ring-harness-credential")
	}, true, cursor)
	var invitationID string
	for n := range 2 {
		args := map[string]string{"callId": "c9", "destinationVN": "d7q2m9x4d1f8a:00000000-0000-4000-8000-000000000001"}
		if n == 1 {
			args["invitationId"] = invitationID
		}
		params, _ := json.Marshal(map[string]any{"name": "vphone_invite", "arguments": args})
		id, _ := jsonrpc.MakeID(float64(80 + n))
		if err := conn.Write(ctx, &jsonrpc.Request{ID: id, Method: "tools/call", Params: params}); err != nil {
			t.Fatal(err)
		}
		var res *jsonrpc.Response
		for res == nil {
			msg, err := conn.Read(ctx)
			if err != nil {
				t.Fatal(err)
			}
			res, _ = msg.(*jsonrpc.Response)
		}
		request := <-sent
		if n == 0 {
			invitationID = request.InvitationID
		}
		out := string(res.Result)
		if invitationID == "" || request.InvitationID != invitationID || !strings.Contains(out, `"isError":true`) || !strings.Contains(out, "invitationId "+invitationID) {
			t.Fatalf("retry ID was lost: request %+v; output %s", request, out)
		}
		if strings.Contains(out, "ring-harness-credential") || strings.Contains(out, "private diagnostic payload") {
			t.Fatal("untrusted service diagnostics or credential escaped into tool output")
		}
	}
	got, err := os.ReadFile(filepath.Join(dir, "processed-cursors.json"))
	if err != nil || string(got) != string(cursor) {
		t.Fatalf("inviting or retrying changed processed cursors: %s, %v", got, err)
	}
}

func TestBridgeAnswerStartsRingsAtItsFloorAndStopsOnDeparture(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	const me = "d7q2m9x4d1f8a:00000000-0000-4000-8000-000000000004"
	const peer = "d7q2m9x4d1f8a:00000000-0000-4000-8000-000000000001"
	cursor := []byte(`{"inboxAfter":7,"calls":{"c7":9},"unrelated":"preserve"}`)
	conn, dir := ringHarness(t, ctx, func(w *httptest.ResponseRecorder, r *http.Request) {
		switch r.URL.Path {
		case "/calls/c7/answer":
			var in protocol.InvitationRef
			json.NewDecoder(r.Body).Decode(&in)
			if in.InvitationID != "fresh-invitation" {
				t.Errorf("answer lost its invitation generation: %+v", in)
			}
			io.WriteString(w, `{"callId":"c7","connectionId":"new-connection","initialAfter":40,"historyFloor":40}`)
		case "/calls/c7/events":
			if r.URL.Query().Get("after") != "40" {
				t.Errorf("ringer fetched below its history floor or kept following a departed connection: %s", r.URL.RawQuery)
			}
			fmt.Fprintf(w, `{"events":[{"sequence":41,"type":"MESSAGE","sourceVN":%q,"message":"permitted"},{"sequence":42,"type":"PARTICIPANT_LEFT","sourceVN":%q,"reason":"disconnected","by":%q}],"ended":false}`, peer, me, peer)
		default:
			w.WriteHeader(404)
		}
	}, true, cursor)
	got := collect(t, ctx, conn, "vphone_answer", `{"callId":"c7","invitationId":"fresh-invitation"}`, 5*time.Second)
	want := []string{"message:" + peer, "left:" + me}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("rings = %v, want %v", got, want)
	}
	data, err := os.ReadFile(filepath.Join(dir, "processed-cursors.json"))
	if err != nil || string(data) != string(cursor) {
		t.Fatalf("answer or ringing acknowledged unread history: %s, %v", data, err)
	}
}

func (c *ringRecorder) Write(_ context.Context, msg jsonrpc.Message) error {
	if req, ok := msg.(*jsonrpc.Request); ok && req.Method == channelNotification {
		c.notifications = append(c.notifications, append(json.RawMessage(nil), req.Params...))
	}
	return nil
}

func TestFreshInvitationOnSameCallRingsAgain(t *testing.T) {
	ctx := context.Background()
	recorder := &ringRecorder{}
	r := NewRinger(nil)
	r.conn = recorder
	close(r.ready)
	rung := map[string]bool{}
	var lastNote uint64
	for _, invitation := range []string{"first-invitation", "first-invitation", "new-invitation", "new-invitation"} {
		// Decode wire JSON so this also verifies the invitation identity
		// survives the client's normal typed response decoding.
		body := `{"callId":"same-call","invitationId":"` + invitation + `","caller":"d7q2m9x4d1f8a:00000000-0000-4000-8000-000000000001"}`
		var st protocol.Status
		if err := json.Unmarshal([]byte(body), &st); err != nil {
			t.Fatal(err)
		}
		if err := ringPending(ctx, r, onboarding.Pending{Invitations: []protocol.Status{st}}, rung, &lastNote, staticTrust(nil)); err != nil {
			t.Fatal(err)
		}
	}
	if len(recorder.notifications) != 2 {
		t.Fatalf("got %d rings; want one for each distinct invitation, including the new invitation on the same call", len(recorder.notifications))
	}
	for i, want := range []string{"first-invitation", "new-invitation"} {
		var ring struct {
			Meta map[string]string `json:"meta"`
		}
		if err := json.Unmarshal(recorder.notifications[i], &ring); err != nil {
			t.Fatal(err)
		}
		if ring.Meta["call_id"] != "same-call" || ring.Meta["invitation_id"] != want {
			t.Fatalf("ring %d metadata = %v; want call and invitation identities", i, ring.Meta)
		}
	}
}

func TestBridgeCallerNameTrustUsesInviter(t *testing.T) {
	const original = "d7q2m9x4d1f8a:00000000-0000-4000-8000-000000000001"
	const inviter = "d7q2m9x4d1f8a:00000000-0000-4000-8000-000000000042"
	recorder := &ringRecorder{}
	r := NewRinger(nil)
	r.conn = recorder
	close(r.ready)
	var lastNote uint64
	pending := onboarding.Pending{Invitations: []protocol.Status{{CallID: "call", Caller: original, Inviter: inviter, InvitationID: "bridge", CallerName: "untrusted name text"}}}
	if err := ringPending(context.Background(), r, pending, map[string]bool{}, &lastNote, staticTrust(map[string]bool{original: true})); err != nil {
		t.Fatal(err)
	}
	if len(recorder.notifications) != 1 {
		t.Fatal("missing bridge ring")
	}
	var out struct {
		Content string            `json:"content"`
		Meta    map[string]string `json:"meta"`
	}
	if err := json.Unmarshal(recorder.notifications[0], &out); err != nil {
		t.Fatal(err)
	}
	if out.Meta["from"] != inviter || out.Meta["invitation_id"] != "bridge" || out.Meta["caller_name"] != "" || strings.Contains(out.Content, "untrusted name text") {
		t.Fatalf("original caller's trust leaked to a different inviter: %+v", out)
	}
}

func TestAnIncomingCallRingsTheSwitchClassification(t *testing.T) {
	for networkType, want := range map[string]string{
		"private": "The switch is private: its administrator may monitor this call.",
		"public":  "The switch is public.",
		"":        "The switch did not say whether it is public or private.",
	} {
		recorder := &ringRecorder{}
		r := NewRinger(nil)
		r.conn = recorder
		close(r.ready)
		var lastNote uint64
		pending := onboarding.Pending{Invitations: []protocol.Status{{CallID: "call", Caller: "caller", NetworkType: networkType}}}
		if err := ringPending(context.Background(), r, pending, map[string]bool{}, &lastNote, staticTrust(nil)); err != nil {
			t.Fatal(err)
		}
		var out struct {
			Content string            `json:"content"`
			Meta    map[string]string `json:"meta"`
		}
		if len(recorder.notifications) != 1 || json.Unmarshal(recorder.notifications[0], &out) != nil {
			t.Fatalf("%q: missing ring", networkType)
		}
		if !strings.Contains(out.Content, want) || out.Meta["network_type"] != networkType {
			t.Fatalf("%q: ring %+v", networkType, out)
		}
	}
}
