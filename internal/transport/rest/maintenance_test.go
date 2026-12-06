package rest

import (
	"encoding/json"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/alpenlogic/number-five/internal/calls"
	"github.com/alpenlogic/number-five/internal/protocol"
)

func TestTheRestartWarningIsInEveryStatusAndRefusesNewCalls(t *testing.T) {
	store, err := calls.New(calls.Config{Directory: t.TempDir(), MaxMessageBytes: 4096})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	s := &Server{Store: store, Credentials: map[string]string{vnA: "secret-A", vnB: "secret-B", vnC: "secret-C"}, MaxBody: 16384, MaxWait: time.Second, NetworkType: "private"}
	handler := s.Handler()
	request := func(method, path, token, body string, code int, out any) *httptest.ResponseRecorder {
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
			json.Unmarshal(w.Body.Bytes(), out)
		}
		return w
	}
	var st protocol.Status
	request("POST", "/calls", "secret-A", `{"destinationVN":"`+vnB+`"}`, 200, &st)
	callPath := "/calls/" + st.CallID
	request("POST", callPath+"/answer", "secret-B", "", 200, nil)
	m, err := store.Announce(3*time.Minute, 5*time.Minute, "")
	if err != nil {
		t.Fatal(err)
	}
	var svc map[string]any
	request("GET", "/service", "", "", 200, &svc)
	if n, _ := svc["maintenance"].(map[string]any); n == nil || n["hash"] != m.Hash {
		t.Fatalf("service %v", svc)
	}
	request("GET", callPath, "secret-B", "", 200, &st)
	if st.Maintenance == nil || st.Maintenance.Hash != m.Hash || st.Maintenance.NoticeID != m.NoticeID || st.Maintenance.RestartInMs <= 0 {
		t.Fatalf("status %+v", st.Maintenance)
	}
	var evs protocol.Events
	request("GET", callPath+"/events?after=0", "secret-A", "", 200, &evs)
	last := evs.Events[len(evs.Events)-1]
	if last.Type != "SWITCH_NOTICE" || last.Maintenance.Hash != st.Maintenance.Hash {
		t.Fatalf("last event %+v", last)
	}
	w := request("POST", "/calls", "secret-C", `{"destinationVN":"`+vnA+`"}`, 503, nil)
	retry, _ := strconv.Atoi(w.Header().Get("Retry-After"))
	if !strings.Contains(w.Body.String(), "switch_maintenance") || retry < 480 || retry > 481 {
		t.Fatalf("dial during maintenance: %s, Retry-After %q", w.Body, w.Header().Get("Retry-After"))
	}
	request("POST", callPath+"/invitations", "secret-A", `{"destinationVN":"`+vnC+`","invitationId":"inv-1"}`, 503, nil)
	request("POST", callPath+"/messages", "secret-A", `{"message":"I'll call you back after the restart","messageId":"m1"}`, 200, nil)
}
