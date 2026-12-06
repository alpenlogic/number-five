//go:build !production

package rest

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alpenlogic/number-five/internal/calls"
	"github.com/alpenlogic/number-five/internal/identity"
	"github.com/alpenlogic/number-five/internal/protocol"
)

func TestSemanticActionsAndCommittedLifecycleExcludePrivateData(t *testing.T) {
	dir := t.TempDir()
	var life []calls.LifecycleRecord
	store, err := calls.New(calls.Config{Directory: dir, BufferBytes: 1024, MaxMessageBytes: 400, ObserveLifecycle: func(e calls.LifecycleRecord) { life = append(life, e) }})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	registry := newRegistry(t)
	account := newAccount(t, registry)
	var output bytes.Buffer
	s := &Server{Store: store, Registry: registry, AllowRegistration: true, Credentials: map[string]string{vnA: "secret-A", vnB: "secret-B"}, RequestLog: &output, MaxBody: 16384, MaxWait: time.Second}
	handler := s.Handler()
	requestIDs := map[string]bool{}
	request := func(method, path, token, body string, code int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, "http://localhost"+path, strings.NewReader(body))
		r.RemoteAddr = "127.0.0.1:12345"
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set("X-VPhone-Experiment-ID", "trial-logging")
		r.Header.Set("X-Authenticated-VN", "forged-actor")
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, r)
		if response.Code != code {
			t.Fatalf("%s %s: got %d want %d", method, path, response.Code, code)
		}
		id := response.Header().Get("X-Request-ID")
		if id == "" || requestIDs[id] {
			t.Fatal("missing/duplicate server request ID")
		}
		requestIDs[id] = true
		return response
	}
	registration := request("POST", "/numbers", account.Credential, `{"name":"private-name-not-logged"}`, 200)
	var assigned identity.Registration
	if err = json.Unmarshal(registration.Body.Bytes(), &assigned); err != nil {
		t.Fatal(err)
	}
	dial := request("POST", "/calls", "secret-A", `{"destinationVN":"`+vnB+`","runId":"private-run-not-logged"}`, 200)
	var call protocol.Status
	if err = json.Unmarshal(dial.Body.Bytes(), &call); err != nil {
		t.Fatal(err)
	}
	request("POST", "/calls/"+call.CallID+"/answer", "secret-B", "", 200)
	request("POST", "/calls/"+call.CallID+"/answer", "secret-B", "", 200)
	for i := 0; i < 2; i++ {
		request("POST", "/calls/"+call.CallID+"/messages", "secret-A", `{"messageId":"id","message":"private-payload-not-logged"}`, 200)
	}
	request("GET", "/calls/"+call.CallID+"/events?after=5&secret=private-query", "secret-B", "", 200)
	request("GET", "/calls/"+call.CallID+"/events?after=-1", "secret-B", "", 400)
	request("POST", "/calls", "bad-auth-not-logged", `{}`, 401)
	request("DELETE", "/calls/"+call.CallID+"/participants/me", "secret-A", "", 200)
	request("DELETE", "/calls/"+call.CallID+"/participants/me", "secret-B", "", 404) // A's hangup already ended it
	var records []RequestRecord
	for _, line := range bytes.Split(bytes.TrimSpace(output.Bytes()), []byte("\n")) {
		var a RequestRecord
		if err = json.Unmarshal(line, &a); err != nil {
			t.Fatal(err)
		}
		records = append(records, a)
	}
	if len(records) != 11 {
		t.Fatal("missing request actions", len(records))
	}
	for _, a := range records {
		if a.SchemaVersion != 1 || !requestIDs[a.RequestID] || a.ExperimentID != "trial-logging" || a.CompletedAt.Before(a.ReceivedAt) || a.DurationMs < 0 {
			t.Fatal("invalid action timing/correlation", a)
		}
	}
	if records[0].Action != "number.enroll" || records[0].AssignedVN != assigned.VN || records[0].VN != "" {
		t.Fatal("enrollment must identify assigned number without invented actor")
	}
	if records[1].Action != "call.dial" || records[1].CallID != call.CallID || records[1].VN != vnA || records[1].PeerVN != vnB {
		t.Fatal("dial correlation missing")
	}
	if records[6].ResultCount == nil || *records[6].ResultCount != 0 || records[6].CallID != call.CallID {
		t.Fatal("empty listen must retain call ID and zero count")
	}
	if records[7].Outcome != "error" || records[7].ErrorCode != "invalid_cursor" || records[8].VN != "" {
		t.Fatal("failed actions not identified safely")
	}
	counts := map[string]int{}
	for _, e := range life {
		counts[e.Action]++
		if e.CallID != call.CallID || e.PersistedAt.Before(e.EventTimestamp) || e.PersistDurationMs < 0 {
			t.Fatal("invalid lifecycle timing")
		}
	}
	if counts["call.established"] != 1 || counts["call.ended"] != 1 || len(life) != 7 {
		t.Fatal("retries duplicated lifecycle or speak was recorded", counts)
	}
	lifecycleJSON, _ := json.Marshal(life)
	for _, private := range []string{assigned.Credential, "secret-A", "secret-B", "bad-auth-not-logged", "forged-actor", "private-label-not-logged", "private-run-not-logged", "private-payload-not-logged", "private-query", "Authorization"} {
		if bytes.Contains(output.Bytes(), []byte(private)) || bytes.Contains(lifecycleJSON, []byte(private)) {
			t.Fatal("private data in metadata")
		}
	}
}

type shortAudit struct{ writes int }

func (s *shortAudit) Write(p []byte) (int, error) { s.writes++; return len(p) - 1, nil }

func TestAuditFailureIsReportedOnceWithoutRetryingCommittedOperation(t *testing.T) {
	writer := &shortAudit{}
	failures := 0
	s := &Server{RequestLog: writer, OnLogError: func(err error) {
		if !errors.Is(err, io.ErrShortWrite) {
			t.Error(err)
		}
		failures++
	}}
	h := s.Handler()
	for i := 0; i < 2; i++ {
		r := httptest.NewRecorder()
		h.ServeHTTP(r, httptest.NewRequest("GET", "http://localhost/service", nil))
		if r.Code != 200 {
			t.Fatal("metadata failure altered operation response")
		}
	}
	if failures != 1 || writer.writes != 1 {
		t.Fatal("metadata failure was hidden, spammed or appended after a short write")
	}
}

func TestConcurrentEnrollmentActionsRemainCorrelated(t *testing.T) {
	registry := newRegistry(t)
	account := newAccount(t, registry)
	var output bytes.Buffer
	s := &Server{Registry: registry, AllowRegistration: true, RequestLog: &output, MaxBody: 4096}
	h := s.Handler()
	var wg sync.WaitGroup
	for i := 0; i < 24; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r := httptest.NewRequest("POST", "http://localhost/numbers", strings.NewReader(`{}`))
			r.RemoteAddr = "127.0.0.1:12345"
			r.Header.Set("Authorization", "Bearer "+account.Credential)
			r.Header.Set("X-VPhone-Experiment-ID", strings.Repeat("private", 20))
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != 200 {
				t.Error("registration failed")
			}
		}()
	}
	wg.Wait()
	seen := map[string]bool{}
	for _, line := range bytes.Split(bytes.TrimSpace(output.Bytes()), []byte("\n")) {
		var a RequestRecord
		if err := json.Unmarshal(line, &a); err != nil {
			t.Fatal(err)
		}
		if a.ExperimentID != "" || a.AssignedVN == "" || seen[a.AssignedVN] || a.Outcome != "success" {
			t.Fatal("unsafe or uncorrelated concurrent enrollment")
		}
		seen[a.AssignedVN] = true
	}
	if len(seen) != 24 {
		t.Fatal("lost concurrent actions")
	}
}

type failedResponse struct{ header http.Header }

func (w *failedResponse) Header() http.Header       { return w.header }
func (w *failedResponse) WriteHeader(int)           {}
func (w *failedResponse) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

func TestResponseFailureIsDistinctFromOperationOutcome(t *testing.T) {
	var output bytes.Buffer
	s := &Server{RequestLog: &output}
	s.Handler().ServeHTTP(&failedResponse{header: make(http.Header)}, httptest.NewRequest("GET", "http://localhost/service", nil))
	var a RequestRecord
	if err := json.Unmarshal(output.Bytes(), &a); err != nil {
		t.Fatal(err)
	}
	if !a.ResponseWriteFailed || a.Outcome != "success" || a.Status != 200 {
		t.Fatal("transport uncertainty confused with operation outcome")
	}
}
