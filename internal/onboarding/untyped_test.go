package onboarding

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAnUntypedRefusalKeepsTheSwitchsCode(t *testing.T) {
	enroll := 0
	base := fakeClient(t, &enroll, false)
	client := &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path != "/calls" {
			return base.Transport.RoundTrip(r)
		}
		w := httptest.NewRecorder()
		w.WriteHeader(400)
		io.WriteString(w, `{"code":"invalid_json","message":"ringTimeoutSeconds must be 5-300"}`)
		return w.Result(), nil
	})}
	e := openTest(t, t.TempDir(), client)
	if _, err := e.Enroll(context.Background(), testAccount, "endpoint"); err != nil {
		t.Fatal(err)
	}
	_, err := e.Dial(context.Background(), "callee:1", "", 0, nil)
	if err == nil || !strings.Contains(err.Error(), "HTTP 400 (invalid_json): ringTimeoutSeconds must be 5-300") {
		t.Fatalf("dial refusal: %v", err)
	}
}
