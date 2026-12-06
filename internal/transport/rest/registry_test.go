package rest

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/alpenlogic/number-five/internal/calls"
	"github.com/alpenlogic/number-five/internal/identity"
)

type unavailableRegistry struct{}

func (unavailableRegistry) CreateAccount(context.Context, identity.AccountDetails) (identity.Account, error) {
	return identity.Account{}, calls.ErrUnavailable
}
func (unavailableRegistry) Enroll(context.Context, string, string) (identity.Registration, error) {
	return identity.Registration{}, calls.ErrUnavailable
}
func (unavailableRegistry) DisplayName(context.Context, string) (string, error) {
	return "", calls.ErrUnavailable
}
func (unavailableRegistry) SwitchID() string { return "d7q2m9x4d1f8a" }
func (unavailableRegistry) ResolveCredential(context.Context, string) (string, error) {
	return "", calls.ErrUnavailable
}
func (unavailableRegistry) KnownNumber(context.Context, string) (bool, error) {
	return false, calls.ErrUnavailable
}

func TestAdministrativeOutageIsNotInvalidCredentialOrUnknownDestination(t *testing.T) {
	s := &Server{Registry: unavailableRegistry{}, AllowRegistration: true, Credentials: map[string]string{"static": "static-secret"}, MaxBody: 4096}
	for _, test := range []struct {
		method, path, token, body string
		status                    int
	}{
		{"GET", "/inbox", "registered-token", "", 503},
		{"POST", "/calls", "static-secret", `{"destinationVN":"d7q2m9x4d1f8a:00000000-0000-4000-8000-000000000003"}`, 503},
		{"POST", "/numbers", "account-token", `{}`, 503},
		{"POST", "/accounts", "", `{"firstName":"A","lastName":"B","email":"a@b.org","country":"US","postalCode":"1"}`, 503},
		{"GET", "/inbox", "", "", 401},
	} {
		t.Run(test.method+test.path+test.token, func(t *testing.T) {
			r := httptest.NewRequest(test.method, "http://localhost"+test.path, strings.NewReader(test.body))
			r.RemoteAddr = "127.0.0.1:12345"
			if test.token != "" {
				r.Header.Set("Authorization", "Bearer "+test.token)
			}
			w := httptest.NewRecorder()
			s.Handler().ServeHTTP(w, r)
			if w.Code != test.status {
				t.Fatalf("status=%d, want=%d", w.Code, test.status)
			}
			if test.status == 503 && strings.TrimSpace(w.Body.String()) != `{"code":"unavailable"}` {
				t.Fatalf("unexpected outage classification: %s", w.Body.String())
			}
		})
	}
}
