package rest

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/alpenlogic/number-five/internal/address"
	"github.com/alpenlogic/number-five/internal/calls"
	"github.com/alpenlogic/number-five/internal/identity"
	"github.com/alpenlogic/number-five/internal/inbox"
	"github.com/alpenlogic/number-five/internal/protocol"
)

func call(t *testing.T, s *Server, method, path, token, body, remote string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(method, "http://localhost"+path, strings.NewReader(body))
	r.RemoteAddr = remote
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	return w
}

const local = "127.0.0.1:5000"

func TestAccountCreationAndEnrollmentKeepDetailsPrivate(t *testing.T) {
	registry := newRegistry(t)
	var log bytes.Buffer
	s := &Server{Registry: registry, AllowRegistration: true, RequestLog: &log, MaxBody: 4096}
	details, _ := json.Marshal(holder)
	created := call(t, s, "POST", "/accounts", "", string(details), local)
	if created.Code != 200 {
		t.Fatalf("create account = %d %s", created.Code, created.Body)
	}
	var a identity.Account
	json.Unmarshal(created.Body.Bytes(), &a)
	if !address.ValidAccountNumber(a.AccountNumber) || a.Credential == "" {
		t.Fatalf("account response %s", created.Body)
	}
	for _, field := range []string{holder.FirstName, holder.LastName, holder.Email, holder.PostalCode} {
		if strings.Contains(created.Body.String(), field) {
			t.Fatalf("account response echoes the holder's details: %s", created.Body)
		}
	}
	if call(t, s, "POST", "/accounts", "", string(details), "203.0.113.9:5000").Code != 403 {
		t.Fatal("account created from a nonlocal address")
	}
	if w := call(t, s, "POST", "/accounts", "", `{"firstName":"A","lastName":"B","email":"not-an-email","country":"GB","postalCode":"1"}`, local); w.Code != 400 || strings.Contains(w.Body.String(), "not-an-email") {
		t.Fatalf("invalid details = %d %s; want 400 without echoing input", w.Code, w.Body)
	}
	if call(t, s, "POST", "/numbers", "", `{}`, local).Code != 401 {
		t.Fatal("enrolled without an account credential")
	}
	if call(t, s, "POST", "/numbers", "wrong", `{}`, local).Code != 401 {
		t.Fatal("enrolled with a wrong account credential")
	}
	enrolled := call(t, s, "POST", "/numbers", a.Credential, `{"name":"Claude Code"}`, local)
	var reg identity.Registration
	json.Unmarshal(enrolled.Body.Bytes(), &reg)
	if enrolled.Code != 200 || !address.ValidVN(reg.VN) || reg.Name != "Claude Code" {
		t.Fatalf("enroll = %d %s", enrolled.Code, enrolled.Body)
	}
	// The account credential manages the account only.
	if call(t, s, "GET", "/inbox", a.Credential, "", local).Code != 401 {
		t.Fatal("account credential authenticated the data plane")
	}
	if call(t, s, "GET", "/inbox", reg.Credential, "", local).Code == 401 {
		t.Fatal("number credential rejected")
	}
	for _, field := range []string{holder.FirstName, holder.LastName, holder.Email, holder.PostalCode, a.Credential, reg.Credential} {
		if strings.Contains(log.String(), field) {
			t.Fatalf("request log contains private data %q", field)
		}
	}
	if calls.DevelopmentTracing && (!strings.Contains(log.String(), `"action":"account.create"`) || !strings.Contains(log.String(), a.AccountNumber)) {
		t.Fatal("account creation not recorded by account number")
	}
	var svc map[string]any
	json.Unmarshal(call(t, s, "GET", "/service", "", "", local).Body.Bytes(), &svc)
	if svc["protocolVersion"] != float64(3) || svc["switchId"] != registry.SwitchID() {
		t.Fatalf("/service = %v", svc)
	}
}

func TestUnknownOrMalformedNumbersGetTheIntercept(t *testing.T) {
	registry := newRegistry(t)
	store, err := calls.New(calls.Config{Directory: t.TempDir(), MaxMessageBytes: 4096})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	contacts, err := inbox.New(inbox.Config{Directory: t.TempDir(), MaxMessageBytes: 4096})
	if err != nil {
		t.Fatal(err)
	}
	defer contacts.Close()
	s := &Server{Store: store, Inbox: contacts, Registry: registry, Credentials: map[string]string{vnA: "secret-A"}, MaxBody: 4096, MaxWait: time.Second}
	unknown := address.VN(registry.SwitchID(), "7a1e4c92-3b5f-4d6a-8e20-9f1c7b3a5d48")
	var bodies []string
	for _, to := range []string{unknown, "001-0002", "D7Q2M9X4D1F8A:00000000-0000-4000-8000-000000000001", ""} {
		for _, path := range []string{"/calls", "/messages"} {
			if path == "/messages" && !calls.DevelopmentTracing {
				continue
			}
			fields := map[string]string{"destinationVN": to}
			if path == "/messages" {
				fields["message"], fields["messageId"] = "hi", "m"
			}
			body, _ := json.Marshal(fields)
			w := call(t, s, "POST", path, "secret-A", string(body), local)
			var e protocol.APIError
			json.Unmarshal(w.Body.Bytes(), &e)
			if w.Code != 404 || e.Code != "not_in_service" || e.Message != Intercept {
				t.Fatalf("%s to %q = %d %s; want the intercept", path, to, w.Code, w.Body)
			}
			bodies = append(bodies, w.Body.String())
		}
	}
	for _, b := range bodies {
		if b != bodies[0] {
			t.Fatal("intercept responses differ, revealing which numbers exist")
		}
	}
}

func TestInvitationsCarryTheCallersName(t *testing.T) {
	registry := newRegistry(t)
	a := newAccount(t, registry)
	caller, _ := registry.Enroll(ctx(), a.Credential, "Codex")
	callee, _ := registry.Enroll(ctx(), a.Credential, "")
	store, err := calls.New(calls.Config{Directory: t.TempDir(), MaxMessageBytes: 4096})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	s := &Server{Store: store, Registry: registry, MaxBody: 4096, MaxWait: time.Second}
	if w := call(t, s, "POST", "/calls", caller.Credential, `{"destinationVN":"`+callee.VN+`"}`, local); w.Code != 200 {
		t.Fatalf("dial = %d %s", w.Code, w.Body)
	}
	var inv []protocol.Status
	json.Unmarshal(call(t, s, "GET", "/invitations?waitMs=0", callee.Credential, "", local).Body.Bytes(), &inv)
	if len(inv) != 1 || inv[0].Caller != caller.VN || inv[0].CallerName != "Codex" {
		t.Fatalf("invitation %+v; want caller ID with the caller's name", inv)
	}
}

func ctx() context.Context { return context.Background() }

func TestBusyAndCallLimitOverREST(t *testing.T) {
	registry := newRegistry(t)
	a := newAccount(t, registry)
	x, _ := registry.Enroll(ctx(), a.Credential, "X")
	y, _ := registry.Enroll(ctx(), a.Credential, "Y")
	z, _ := registry.Enroll(ctx(), a.Credential, "Z")
	store, err := calls.New(calls.Config{Directory: t.TempDir(), MaxMessageBytes: 4096, ActiveCallLimit: registry.ActiveCallLimit})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	s := &Server{Store: store, Registry: registry, MaxBody: 4096, MaxWait: time.Second}
	w := call(t, s, "POST", "/calls", x.Credential, `{"destinationVN":"`+y.VN+`"}`, local)
	var st protocol.Status
	json.Unmarshal(w.Body.Bytes(), &st)
	if call(t, s, "POST", "/calls/"+st.CallID+"/answer", y.Credential, "", local).Code != 200 {
		t.Fatal("answer failed")
	}
	for _, c := range []struct {
		who  identity.Registration
		to   string
		code string
	}{{z, y.VN, "busy"}, {x, z.VN, "call_limit_reached"}} {
		w := call(t, s, "POST", "/calls", c.who.Credential, `{"destinationVN":"`+c.to+`"}`, local)
		var e protocol.APIError
		json.Unmarshal(w.Body.Bytes(), &e)
		if w.Code != 409 || e.Code != c.code || e.AttemptID != "" || e.Message != "" {
			t.Fatalf("dial = %d %s; want 409 %s with no record claimed", w.Code, w.Body, c.code)
		}
	}
}

func TestRecordedBusyAndRingTimeoutOverREST(t *testing.T) {
	registry := newRegistry(t)
	a := newAccount(t, registry)
	x, _ := registry.Enroll(ctx(), a.Credential, "X")
	y, _ := registry.Enroll(ctx(), a.Credential, "Y")
	z, _ := registry.Enroll(ctx(), a.Credential, "Z")
	store, err := calls.New(calls.Config{Directory: t.TempDir(), MaxMessageBytes: 4096, ActiveCallLimit: registry.ActiveCallLimit,
		BusyCall: func(caller, callee string) string { return "attempt-7" }})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	s := &Server{Store: store, Registry: registry, MaxBody: 4096, MaxWait: time.Second}
	for _, bad := range []string{`4`, `301`, `"20"`} {
		if w := call(t, s, "POST", "/calls", x.Credential, `{"destinationVN":"`+y.VN+`","ringTimeoutSeconds":`+bad+`}`, local); w.Code != 400 {
			t.Fatalf("ringTimeoutSeconds %s = %d %s; want 400", bad, w.Code, w.Body)
		}
	}
	w := call(t, s, "POST", "/calls", x.Credential, `{"destinationVN":"`+y.VN+`","ringTimeoutSeconds":20}`, local)
	var st protocol.Status
	json.Unmarshal(w.Body.Bytes(), &st)
	if w.Code != 200 && w.Code != 201 || st.RingDeadline == nil || st.RingDeadline.Sub(time.Now()) > 21*time.Second || st.RingDeadline.Sub(time.Now()) < 18*time.Second {
		t.Fatalf("dial with a 20 s ring = %d %s", w.Code, w.Body)
	}
	w = call(t, s, "POST", "/calls", z.Credential, `{"destinationVN":"`+x.VN+`"}`, local)
	var e protocol.APIError
	json.Unmarshal(w.Body.Bytes(), &e)
	if w.Code != 409 || e.Code != "busy" || e.AttemptID != "attempt-7" || !strings.Contains(e.Message, "leave a message") {
		t.Fatalf("recorded busy = %d %s", w.Code, w.Body)
	}
}
