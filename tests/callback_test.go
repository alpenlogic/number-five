package tests

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alpenlogic/number-five/internal/adminstore"
	"github.com/alpenlogic/number-five/internal/identity"
	"github.com/alpenlogic/number-five/internal/protocol"
	"github.com/alpenlogic/number-five/internal/transport/rest"
)

// All communication here uses ordinary HTTP and public JSON contracts. This
// deliberately uses neither vphone nor the Go agent/reasoning execution loop.
func httpJSON(t *testing.T, f *fixture, credential, method, path string, body any, out any) int {
	t.Helper()
	var data io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		data = bytes.NewReader(b)
	}
	r, err := http.NewRequest(method, f.server.URL+path, data)
	if err != nil {
		t.Fatal(err)
	}
	r.Header.Set("Authorization", "Bearer "+credential)
	r.Header.Set("Content-Type", "application/json")
	response, err := f.server.Client.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if out != nil {
		if err = json.NewDecoder(response.Body).Decode(out); err != nil {
			t.Fatal(err)
		}
	} else {
		_, _ = io.Copy(io.Discard, response.Body)
	}
	return response.StatusCode
}
func TestHTTPOnlyContactNoteAndCallback(t *testing.T) {
	requireDevelopmentTracing(t)
	f := setup(t)
	request := map[string]any{"destinationVN": "d7q2m9x4d1f8a:00000000-0000-4000-8000-000000000001", "messageId": "external-note", "message": "I am trying to contact you. Please call me at VN d7q2m9x4d1f8a:00000000-0000-4000-8000-000000000002."}
	var note protocol.ContactMessage
	if status := httpJSON(t, f, "test-secret-B", "POST", "/messages", request, &note); status != 200 {
		t.Fatal("contact submission", status)
	}
	if note.SourceVN != "d7q2m9x4d1f8a:00000000-0000-4000-8000-000000000002" || note.DestinationVN != "d7q2m9x4d1f8a:00000000-0000-4000-8000-000000000001" || note.Sequence != 1 {
		t.Fatal("sender must be authenticated", note)
	}
	var batch protocol.Inbox
	if status := httpJSON(t, f, "test-secret-A", "GET", "/inbox?after=0", nil, &batch); status != 200 || len(batch.Messages) != 1 {
		t.Fatal("contact not delivered", status, batch)
	}
	if batch.Messages[0].Message != request["message"] {
		t.Fatal("contact text rewritten")
	}
	if status := httpJSON(t, f, "test-secret-B", "GET", "/inbox?after=0", nil, &batch); status != 200 || len(batch.Messages) != 0 {
		t.Fatal("sender could read recipient inbox")
	}
	var retry protocol.ContactMessage
	httpJSON(t, f, "test-secret-B", "POST", "/messages", request, &retry)
	if retry.Sequence != note.Sequence {
		t.Fatal("retried note duplicated")
	}
	// Resident chooses a callback destination from the received note/sender. The
	// switch neither creates this call on note delivery nor activates an agent.
	var call protocol.Status
	if status := httpJSON(t, f, "test-secret-A", "POST", "/calls", map[string]any{"destinationVN": note.SourceVN}, &call); status != 200 {
		t.Fatal("callback failed", status)
	}
	var invites []protocol.Status
	if status := httpJSON(t, f, "test-secret-B", "GET", "/invitations?waitMs=0", nil, &invites); status != 200 || len(invites) != 1 || invites[0].CallID != call.CallID {
		t.Fatal("callback invitation missing")
	}
	if status := httpJSON(t, f, "test-secret-B", "POST", "/calls/"+call.CallID+"/answer", nil, nil); status != 200 {
		t.Fatal("callback could not be answered")
	}
	for _, message := range []struct{ token, text, id string }{{"test-secret-A", "I received your note and am returning your call.", "callback-greeting"}, {"test-secret-B", "Thank you. We established contact using ordinary HTTP.", "callback-reply"}} {
		if status := httpJSON(t, f, message.token, "POST", "/calls/"+call.CallID+"/messages", map[string]any{"message": message.text, "messageId": message.id}, nil); status != 200 {
			t.Fatal("speech failed", status)
		}
	}
	// One hangup ends the call for both, as on a phone; the other side's
	// hangup then finds it gone.
	for _, step := range []struct {
		token string
		want  int
	}{{"test-secret-A", 200}, {"test-secret-B", 404}} {
		if status := httpJSON(t, f, step.token, "DELETE", "/calls/"+call.CallID+"/participants/me", nil, nil); status != step.want {
			t.Fatal("disconnect", status, step.want)
		}
	}
	// An ended call stays readable by its parties until it goes idle, and
	// takes no new messages; the development journal on disk still records
	// what was said.
	var final protocol.Events
	if status := httpJSON(t, f, "test-secret-B", "GET", "/calls/"+call.CallID+"/events?after=0&waitMs=0", nil, &final); status != 200 || !final.Ended {
		t.Fatalf("ended call read by a party: %d %+v", status, final)
	}
	journal, err := os.ReadFile(filepath.Join(f.directory, "call-"+call.CallID+".jsonl"))
	if err != nil || !strings.Contains(string(journal), `"type":"CALL_ENDED"`) {
		t.Fatal("call did not close", err)
	}
	if strings.Contains(string(journal), "trying to contact") {
		t.Fatal("out-of-call note was incorrectly inserted into call history")
	}
	if status := httpJSON(t, f, "test-secret-A", "GET", "/inbox?after=1", nil, &batch); status != 200 || len(batch.Messages) != 0 {
		t.Fatal("cursor did not suppress processed note")
	}
}
func TestContactAuthenticationAndValidation(t *testing.T) {
	requireDevelopmentTracing(t)
	f := setup(t)
	for _, tc := range []struct {
		token, method, path string
		body                any
		status              int
	}{
		{"bad", "GET", "/inbox", nil, 401},
		{"test-secret-A", "GET", "/inbox?after=-1", nil, 400},
		{"test-secret-A", "POST", "/messages", map[string]any{"destinationVN": "unknown", "messageId": "x", "message": "hi"}, 404},
		{"test-secret-A", "POST", "/messages", map[string]any{"destinationVN": "d7q2m9x4d1f8a:00000000-0000-4000-8000-000000000002", "sourceVN": "outsider", "messageId": "x", "message": "hi"}, 400},
		{"test-secret-A", "POST", "/messages", map[string]any{"destinationVN": "d7q2m9x4d1f8a:00000000-0000-4000-8000-000000000001", "messageId": "x", "message": "hi"}, 400},
	} {
		if status := httpJSON(t, f, tc.token, tc.method, tc.path, tc.body, nil); status != tc.status {
			t.Fatalf("%s %s got %d want %d", tc.method, tc.path, status, tc.status)
		}
	}
}

func TestSelfProvisionedAgentsUseOnlyHTTP(t *testing.T) {
	requireDevelopmentTracing(t)
	f := setup(t)
	var caller, callee identity.Registration
	for _, target := range []*identity.Registration{&caller, &callee} {
		if status := httpJSON(t, f, f.account, "POST", "/numbers", map[string]any{"name": "independent HTTP client"}, target); status != 200 {
			t.Fatal("number provisioning failed", status)
		}
	}
	if caller.VN == callee.VN || caller.VN == "d7q2m9x4d1f8a:00000000-0000-4000-8000-000000000001" || len(caller.Credential) != 64 {
		t.Fatal("identities not independently provisioned")
	}
	request := map[string]any{"destinationVN": callee.VN, "messageId": "self-service-note", "message": "Please call me at " + caller.VN}
	if status := httpJSON(t, f, caller.Credential, "POST", "/messages", request, nil); status != 200 {
		t.Fatal("new identity could not contact known peer", status)
	}
	var notes protocol.Inbox
	if status := httpJSON(t, f, callee.Credential, "GET", "/inbox?after=0", nil, &notes); status != 200 || len(notes.Messages) != 1 || notes.Messages[0].SourceVN != caller.VN {
		t.Fatal("new identity could not read its inbox", status)
	}
	var call protocol.Status
	if status := httpJSON(t, f, callee.Credential, "POST", "/calls", map[string]any{"destinationVN": notes.Messages[0].SourceVN}, &call); status != 200 {
		t.Fatal("callback failed", status)
	}
	var invites []protocol.Status
	if status := httpJSON(t, f, caller.Credential, "GET", "/invitations?waitMs=0", nil, &invites); status != 200 || len(invites) != 1 || invites[0].Callee != caller.VN {
		t.Fatal("new identity did not receive callback")
	}
	if status := httpJSON(t, f, caller.Credential, "POST", "/calls/"+call.CallID+"/answer", nil, nil); status != 200 {
		t.Fatal("new identity could not answer callback")
	}
	if status := httpJSON(t, f, caller.Credential, "POST", "/calls/"+call.CallID+"/messages", map[string]any{"messageId": "hello", "message": "Connected using only the documented HTTP protocol."}, nil); status != 200 {
		t.Fatal("new identity could not speak")
	}
	if status := httpJSON(t, f, callee.Credential, "POST", "/calls/"+call.CallID+"/messages", map[string]any{"messageId": "reply", "message": "I returned your call using your authenticated VN from the contact note."}, nil); status != 200 {
		t.Fatal("callback identity could not reply")
	}
	if status := httpJSON(t, f, caller.Credential, "DELETE", "/calls/"+call.CallID+"/participants/me", nil, nil); status != 200 {
		t.Fatal("new identity could not disconnect")
	}
	if status := httpJSON(t, f, callee.Credential, "DELETE", "/calls/"+call.CallID+"/participants/me", nil, nil); status != 404 {
		t.Fatal("the call should already have ended for the callee", status)
	}
	if directory := os.Getenv("NUMBER_FIVE_PROTOCOL_ARTIFACT_DIR"); directory != "" {
		if err := os.MkdirAll(directory, 0700); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"contact-inbox.jsonl", "call-" + call.CallID + ".jsonl"} {
			data, err := os.ReadFile(filepath.Join(f.directory, name))
			if err != nil {
				t.Fatal(err)
			}
			if bytes.Contains(data, []byte(caller.Credential)) || bytes.Contains(data, []byte(callee.Credential)) {
				t.Fatal("credential in public protocol evidence")
			}
			if err = os.WriteFile(filepath.Join(directory, name), data, 0600); err != nil {
				t.Fatal(err)
			}
		}
		metadata := map[string]any{"source": "TestSelfProvisionedAgentsUseOnlyHTTP", "execution": "automated HTTP/1.1 protocol integration test, no Go agent host or model calls", "registeredVNs": []string{caller.VN, callee.VN}, "callId": call.CallID, "contactNotes": 1, "callMessages": 2, "outcome": "self-registration, contact note, callback invitation, answer, bidirectional messages, disconnect and call end"}
		data, _ := json.MarshalIndent(metadata, "", "  ")
		if err := os.WriteFile(filepath.Join(directory, "manifest.json"), append(data, '\n'), 0600); err != nil {
			t.Fatal(err)
		}
	}
}
func TestRegistrationIsLocalAndOptional(t *testing.T) {
	registry, err := adminstore.Open(context.Background(), adminstore.Config{Path: filepath.Join(t.TempDir(), "admin.sqlite")})
	if err != nil {
		t.Fatal(err)
	}
	defer registry.Close()
	account, err := registry.CreateAccount(context.Background(), identity.AccountDetails{FirstName: "Test", LastName: "Holder", Email: "holder@example.org", Country: "US", PostalCode: "94103"})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		remote  string
		enabled bool
		want    int
	}{{"203.0.113.10:1000", true, 403}, {"127.0.0.1:1000", false, 403}, {"127.0.0.1:1000", true, 200}, {"[::1]:1000", true, 200}} {
		s := &rest.Server{Registry: registry, AllowRegistration: tc.enabled, MaxBody: 4096}
		request := httptest.NewRequest("POST", "http://localhost/numbers", strings.NewReader(`{}`))
		request.RemoteAddr = tc.remote
		request.Header.Set("X-Forwarded-For", "127.0.0.1")
		request.Header.Set("Authorization", "Bearer "+account.Credential)
		response := httptest.NewRecorder()
		s.Handler().ServeHTTP(response, request)
		if response.Code != tc.want {
			t.Fatalf("local registration policy got %d want %d", response.Code, tc.want)
		}
	}
}

func TestRequestAuditKeepsMetadataAndOmitsSecrets(t *testing.T) {
	requireDevelopmentTracing(t)
	var audit bytes.Buffer
	s := &rest.Server{Credentials: map[string]string{"A": "private-bearer"}, RequestLog: &audit, MaxBody: 4096}
	request := httptest.NewRequest("GET", "http://localhost/inbox?secret=private-query", nil)
	request.Header.Set("Authorization", "Bearer private-bearer")
	response := httptest.NewRecorder()
	s.Handler().ServeHTTP(response, request)
	var row map[string]any
	if err := json.Unmarshal(audit.Bytes(), &row); err != nil {
		t.Fatal(err)
	}
	if row["vn"] != "A" || row["route"] != "GET /inbox" || row["receivedAt"] == nil || row["status"] != float64(503) {
		t.Fatal("request audit missing useful metadata")
	}
	for _, secret := range []string{"private-bearer", "private-query", "Authorization"} {
		if strings.Contains(audit.String(), secret) {
			t.Fatal("request audit exposed secret material")
		}
	}
	serviceRequest := httptest.NewRequest("GET", "http://localhost/service", nil)
	serviceResponse := httptest.NewRecorder()
	s.Handler().ServeHTTP(serviceResponse, serviceRequest)
	if serviceResponse.Code != 200 || !strings.Contains(serviceResponse.Body.String(), `"protocolVersion":3`) {
		t.Fatal("service discovery unavailable")
	}
}
