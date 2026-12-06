package rest

import (
	"github.com/alpenlogic/number-five/internal/calls"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestParticipantCredentialsCannotControlMaintenance(t *testing.T) {
	for _, network := range []string{"public", "private"} {
		t.Run(network, func(t *testing.T) {
			store, err := calls.New(calls.Config{Directory: t.TempDir(), MaxMessageBytes: 4096})
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close()
			h := (&Server{Store: store, NetworkType: network, Credentials: map[string]string{vnA: "participant-secret"}, MaxBody: 16384, MaxWait: time.Second}).Handler()
			for _, method := range []string{"POST", "DELETE"} {
				req := httptest.NewRequest(method, "http://switch/maintenance", strings.NewReader(`{"restartInSeconds":0}`))
				req.Header.Set("Authorization", "Bearer participant-secret")
				reply := httptest.NewRecorder()
				h.ServeHTTP(reply, req)
				if reply.Code != 404 || store.CurrentMaintenance() != nil {
					t.Fatalf("%s participant reached operator control: HTTP %d, notice %+v", method, reply.Code, store.CurrentMaintenance())
				}
			}
		})
	}
}
