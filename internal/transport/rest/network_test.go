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

// Every participant learns the switch's classification from the switch
// before and when connecting: the caller at dial, the callee while it rings
// and at answer, a bridge invitee in its invitation and at its answer.
func TestEveryParticipantReceivesTheNetworkType(t *testing.T) {
	for _, networkType := range []string{"private", "public", ""} {
		store, err := calls.New(calls.Config{Directory: t.TempDir(), MaxMessageBytes: 4096})
		if err != nil {
			t.Fatal(err)
		}
		s := &Server{Store: store, Credentials: map[string]string{vnA: "secret-A", vnB: "secret-B", vnC: "secret-C"}, MaxBody: 16384, MaxWait: time.Second, NetworkType: networkType}
		handler := s.Handler()
		request := func(method, path, token, body string, out any) {
			t.Helper()
			r := httptest.NewRequest(method, "http://localhost"+path, strings.NewReader(body))
			if token != "" {
				r.Header.Set("Authorization", "Bearer "+token)
			}
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, r)
			if w.Code != 200 {
				t.Fatalf("%s %s: %d %s", method, path, w.Code, w.Body)
			}
			if strings.Contains(w.Body.String(), `"networkType"`) != (networkType != "") {
				t.Fatalf("%q: %s %s disclosed %s", networkType, method, path, w.Body)
			}
			if out != nil {
				if err := json.Unmarshal(w.Body.Bytes(), out); err != nil {
					t.Fatal(err)
				}
			}
		}
		var svc map[string]any
		request("GET", "/service", "", "", &svc)
		if networkType != "" && svc["networkType"] != networkType {
			t.Fatalf("service %v", svc)
		}
		check := func(what string, st protocol.Status) {
			t.Helper()
			if st.NetworkType != networkType {
				t.Fatalf("%q: %s networkType %q", networkType, what, st.NetworkType)
			}
		}
		var st protocol.Status
		var list []protocol.Status
		request("POST", "/calls", "secret-A", `{"destinationVN":"`+vnB+`"}`, &st)
		check("dial", st)
		callPath := "/calls/" + st.CallID
		request("GET", "/invitations", "secret-B", "", &list)
		if len(list) != 1 {
			t.Fatalf("callee's invitations %+v", list)
		}
		check("callee's ringing invitation", list[0])
		request("GET", callPath, "secret-B", "", &st)
		check("callee's status before answering", st)
		request("POST", callPath+"/answer", "secret-B", "", &st)
		check("answer", st)
		request("POST", callPath+"/invitations", "secret-A", `{"destinationVN":"`+vnC+`","invitationId":"inv-1"}`, &st)
		check("invite", st)
		request("GET", "/invitations", "secret-C", "", &list)
		if len(list) != 1 {
			t.Fatalf("invitee's invitations %+v", list)
		}
		check("bridge invitation", list[0])
		request("POST", callPath+"/answer", "secret-C", `{"invitationId":"inv-1"}`, &st)
		check("bridge answer", st)
		request("GET", callPath, "secret-C", "", &st)
		check("joined status", st)
		request("DELETE", callPath+"/participants/me", "secret-C", "", &st)
		check("leave", st)
		store.Close()
	}
}
