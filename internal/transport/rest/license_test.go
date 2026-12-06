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

func TestTheLicenseWarningIsInEveryStatusAndExpiryRefusesOnlyNewCalls(t *testing.T) {
	expires := time.Now().Add(24 * time.Hour).UTC()
	store, err := calls.New(calls.Config{Directory: t.TempDir(), MaxMessageBytes: 4096, LicenseExpiresAt: expires})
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
	if st.License == nil || st.License.Expired || !st.License.ExpiresAt.Equal(expires) || st.Maintenance != nil {
		t.Fatalf("dial status %+v", st.License)
	}
	callPath := "/calls/" + st.CallID
	request("POST", callPath+"/answer", "secret-B", "", 200, nil)
	store.RemindLicense()
	var evs protocol.Events
	request("GET", callPath+"/events?after=0", "secret-B", "", 200, &evs)
	last := evs.Events[len(evs.Events)-1]
	if last.Type != "SWITCH_NOTICE" || last.License == nil || last.Maintenance != nil || last.SourceVN != "" {
		t.Fatalf("last event %+v", last)
	}
	var svc map[string]any
	request("GET", "/service", "", "", 200, &svc)
	if l, _ := svc["license"].(map[string]any); l == nil || l["expired"] != false {
		t.Fatalf("service %v", svc)
	}
	if strings.Contains(request("GET", "/service", "", "", 200, nil).Body.String(), "licensee") {
		t.Fatal("discovery names the licensee")
	}

	// An expired switch refuses dials only, with no retry time to promise.
	expired, err := calls.New(calls.Config{Directory: t.TempDir(), MaxMessageBytes: 4096, LicenseExpiresAt: time.Now().Add(-time.Second)})
	if err != nil {
		t.Fatal(err)
	}
	defer expired.Close()
	s.Store = expired
	handler = s.Handler()
	w := request("POST", "/calls", "secret-C", `{"destinationVN":"`+vnA+`"}`, 503, nil)
	if !strings.Contains(w.Body.String(), "license_expired") || w.Header().Get("Retry-After") != "" {
		t.Fatalf("dial after expiry: %s, Retry-After %q", w.Body, w.Header().Get("Retry-After"))
	}
	svc = nil
	request("GET", "/service", "", "", 200, &svc)
	if l, _ := svc["license"].(map[string]any); l == nil || l["expired"] != true {
		t.Fatalf("service %v", svc)
	}
}

func TestEnrollmentStopsAtTheLicensedNumberLimit(t *testing.T) {
	registry := newRegistry(t)
	a := newAccount(t, registry)
	registry.SetNumberLimit(2)
	s := &Server{Registry: registry, AllowRegistration: true, MaxBody: 4096}
	for i := range 2 {
		if w := call(t, s, "POST", "/numbers", a.Credential, `{}`, local); w.Code != 200 {
			t.Fatalf("enrollment %d = %d %s", i, w.Code, w.Body)
		}
	}
	if w := call(t, s, "POST", "/numbers", a.Credential, `{}`, local); w.Code != 403 || !strings.Contains(w.Body.String(), "number_limit_reached") {
		t.Fatalf("enrollment over the limit = %d %s", w.Code, w.Body)
	}
	if n, err := registry.NumberCount(t.Context()); err != nil || n != 2 {
		t.Fatalf("%d numbers, %v", n, err)
	}
}
