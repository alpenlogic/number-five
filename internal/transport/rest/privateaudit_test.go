//go:build production && privateaudit

package rest

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alpenlogic/number-five/internal/calls"
	"github.com/alpenlogic/number-five/internal/protocol"
)

type refusingRecorder struct{ refuse atomic.Bool }

func (*refusingRecorder) Record(calls.AuditRecord) {}
func (r *refusingRecorder) Admit() error {
	if r.refuse.Load() {
		return calls.ErrAuditUnavailable
	}
	return nil
}

func TestAuditFailureRefusesNewCallsOnly(t *testing.T) {
	audit := &refusingRecorder{}
	store, err := calls.New(calls.Config{Directory: t.TempDir(), MaxMessageBytes: 4096, Audit: audit})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	s := &Server{Store: store, Credentials: map[string]string{vnA: "secret-A", vnB: "secret-B", vnC: "secret-C"}, MaxBody: 16384, MaxWait: time.Second, NetworkType: "private"}
	handler := s.Handler()
	request := func(method, path, token, body string, code int, out any) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, "http://localhost"+path, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != code {
			t.Fatalf("%s %s: %d %s; want %d", method, path, w.Code, w.Body, code)
		}
		if out != nil {
			json.Unmarshal(w.Body.Bytes(), out)
		}
		return w
	}
	var st protocol.Status
	request("POST", "/calls", "secret-A", `{"destinationVN":"`+vnB+`"}`, 200, &st)
	callPath := "/calls/" + st.CallID
	request("POST", callPath+"/answer", "secret-B", "", 200, nil)
	audit.refuse.Store(true)
	w := request("POST", "/calls", "secret-C", `{"destinationVN":"`+vnA+`"}`, 503, nil)
	if !strings.Contains(w.Body.String(), "audit_unavailable") || w.Header().Get("Retry-After") != "5" {
		t.Fatalf("dial while audit fails: %s, Retry-After %q", w.Body, w.Header().Get("Retry-After"))
	}
	w = request("POST", callPath+"/invitations", "secret-A", `{"destinationVN":"`+vnC+`","invitationId":"inv-1"}`, 503, nil)
	if !strings.Contains(w.Body.String(), "audit_unavailable") {
		t.Fatalf("invitation while audit fails: %s", w.Body)
	}
	request("POST", callPath+"/messages", "secret-A", `{"message":"still here","messageId":"m1"}`, 200, nil)
	request("GET", callPath+"/events?after=0", "secret-B", "", 200, nil)
	audit.refuse.Store(false)
	request("POST", "/calls", "secret-C", `{"destinationVN":"`+vnA+`"}`, 200, nil)
}
