package rest

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/alpenlogic/number-five/internal/calls"
	"github.com/alpenlogic/number-five/internal/protocol"
)

const vnC = "d7q2m9x4d1f8a:00000000-0000-4000-8000-00000000000c"

func TestMultipartyRoutes(t *testing.T) {
	store, err := calls.New(calls.Config{Directory: t.TempDir(), MaxMessageBytes: 4096})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	s := &Server{Store: store, Credentials: map[string]string{vnA: "secret-A", vnB: "secret-B", vnC: "secret-C"}, MaxBody: 16384, MaxWait: time.Second}
	handler := s.Handler()
	request := func(method, path, token, body string, code int, out any) string {
		t.Helper()
		r := httptest.NewRequest(method, "http://localhost"+path, strings.NewReader(body))
		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != code {
			t.Fatalf("%s %s: %d %s; want %d", method, path, w.Code, w.Body, code)
		}
		if out != nil {
			if err := json.Unmarshal(w.Body.Bytes(), out); err != nil {
				t.Fatal(err)
			}
		}
		return strings.TrimSpace(w.Body.String())
	}
	var svc map[string]any
	request("GET", "/service", "", "", 200, &svc)
	if svc["multiparty"] != true || svc["maxParticipants"] != float64(8) || svc["maxPendingInvitationsPerCall"] != float64(8) || svc["maxPendingInvitationsPerVN"] != float64(16) {
		t.Fatalf("service %v", svc)
	}
	var call protocol.Status
	request("POST", "/calls", "secret-A", `{"destinationVN":"`+vnB+`"}`, 200, &call)
	callPath := "/calls/" + call.CallID
	invitations := callPath + "/invitations"
	if got := request("POST", invitations, "secret-A", `{"destinationVN":"`+vnC+`","invitationId":"inv-1"}`, 409, nil); !strings.Contains(got, "not_established") {
		t.Fatalf("invite while ringing: %s", got)
	}
	request("POST", callPath+"/answer", "secret-B", "", 200, nil)
	if got := request("POST", invitations, "secret-A", `{"destinationVN":"`+vnA+`","invitationId":"inv-1"}`, 400, nil); !strings.Contains(got, "invalid_invitee") {
		t.Fatalf("self invite: %s", got)
	}
	unknown := "d7q2m9x4d1f8a:00000000-0000-4000-8000-0000000000ff"
	if got := request("POST", invitations, "secret-A", `{"destinationVN":"`+unknown+`","invitationId":"inv-1"}`, 404, nil); !strings.Contains(got, "not_in_service") {
		t.Fatalf("unknown invitee: %s", got)
	}
	var invited protocol.Status
	request("POST", invitations, "secret-A", `{"destinationVN":"`+vnC+`","invitationId":"inv-1"}`, 200, &invited)
	if invited.InvitationID != "inv-1" {
		t.Fatalf("invite response %+v", invited)
	}
	var pending []protocol.Status
	request("GET", "/invitations", "secret-C", "", 200, &pending)
	if len(pending) != 1 || pending[0].InvitationID != "inv-1" || pending[0].Inviter != vnA {
		t.Fatalf("C's invitations %+v", pending)
	}
	var joined protocol.Status
	request("POST", callPath+"/answer", "secret-C", `{"invitationId":"inv-1"}`, 200, &joined)
	if joined.ConnectionID == "" || joined.HistoryFloor == 0 || joined.InitialAfter != joined.HistoryFloor {
		t.Fatalf("C joined %+v", joined)
	}
	var events protocol.Events
	request("GET", callPath+"/events?after=0", "secret-C", "", 200, &events)
	if events.HistoryFloor != joined.HistoryFloor || events.Events[0].Type != "PARTICIPANT_JOINED" {
		t.Fatalf("C's events %+v", events)
	}
	transcriptStatus := 403
	if !calls.DevelopmentTracing {
		transcriptStatus = 404
	}
	request("GET", callPath+"/transcript", "secret-C", "", transcriptStatus, nil)
	connection := callPath + "/connections/" + joined.ConnectionID
	if got := request("DELETE", connection, "secret-B", "", 403, nil); !strings.Contains(got, "not_bridger") {
		t.Fatalf("non-bridger disconnect: %s", got)
	}
	request("DELETE", connection, "secret-A", "", 200, nil)
	request("DELETE", connection, "secret-A", "", 200, nil)
	request("GET", callPath+"/events?after=0", "secret-C", "", 403, nil)
	// A second invitation, declined; then a third, withdrawn.
	request("POST", invitations, "secret-B", `{"destinationVN":"`+vnC+`","invitationId":"inv-2"}`, 200, nil)
	request("POST", callPath+"/decline", "secret-C", `{"invitationId":"inv-2"}`, 200, nil)
	if got := request("POST", callPath+"/answer", "secret-C", `{"invitationId":"inv-2"}`, 409, nil); !strings.Contains(got, "invitation_closed") {
		t.Fatalf("answer after decline: %s", got)
	}
	request("POST", invitations, "secret-B", `{"destinationVN":"`+vnC+`","invitationId":"inv-3","history":"retained"}`, 200, nil)
	request("DELETE", invitations+"/inv-3", "secret-A", "", 403, nil)
	request("DELETE", invitations+"/inv-3", "secret-B", "", 200, nil)
	request("POST", callPath+"/decline", "secret-C", `{}`, 400, nil)
	request("POST", invitations, "secret-B", `{"destinationVN":"`+vnC+`","invitationId":"inv-4","history":"all"}`, 400, nil)
}
