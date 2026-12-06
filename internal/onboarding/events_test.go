package onboarding

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestOpenEventsSendsTheCredentialAndClassifiesRefusals(t *testing.T) {
	enroll := 0
	base := fakeClient(t, &enroll, false)
	status, auth := 0, ""
	client := &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path != "/events" {
			return base.Transport.RoundTrip(r)
		}
		auth = r.Header.Get("Authorization")
		w := httptest.NewRecorder()
		if status == 200 {
			w.Header().Set("Content-Type", "text/event-stream")
			io.WriteString(w, "id: 1\nevent: dialtone\ndata: {}\n\n")
		} else {
			w.WriteHeader(status)
		}
		return w.Result(), nil
	})}
	e := openTest(t, t.TempDir(), client)
	if _, err := e.Enroll(context.Background(), testAccount, "endpoint"); err != nil {
		t.Fatal(err)
	}
	status = 200
	body, err := e.OpenEvents(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	data, _ := io.ReadAll(body)
	body.Close()
	if auth != "Bearer "+testToken || string(data) != "id: 1\nevent: dialtone\ndata: {}\n\n" {
		t.Fatalf("auth %q body %q", auth, data)
	}
	for code, want := range map[int]error{404: ErrEventsUnsupported, 429: ErrStreamLimit, 401: ErrStreamRefused, 403: ErrStreamRefused} {
		status = code
		if _, err := e.OpenEvents(context.Background()); !errors.Is(err, want) {
			t.Fatalf("%d: %v", code, err)
		}
	}
	status = 503
	if _, err := e.OpenEvents(context.Background()); err == nil || errors.Is(err, ErrEventsUnsupported) || errors.Is(err, ErrStreamRefused) {
		t.Fatalf("503 must be a transient error: %v", err)
	}
}
