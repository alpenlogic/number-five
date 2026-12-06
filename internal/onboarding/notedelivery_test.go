package onboarding

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestATrunkNoteSaysWhatBecameOfIt(t *testing.T) {
	for _, c := range []struct {
		status        int
		body, outcome string
	}{
		{503, `{"code":"trunk_unavailable","delivery":"not_sent","messageId":"n1","message":"Not sent: the switch can't be reached. Nothing was queued."}`, "not_sent"},
		{504, `{"code":"trunk_delivery_unknown","delivery":"unknown","messageId":"n1","message":"Delivery unknown."}`, "unknown"},
		{503, `{"code":"unavailable","delivery":"refused","messageId":"n1"}`, "refused"},
		{404, `{"code":"not_in_service","delivery":"refused","messageId":"n1","message":"not in service"}`, "refused"},
	} {
		client := &http.Client{Transport: roundTrip(func(*http.Request) (*http.Response, error) {
			w := httptest.NewRecorder()
			w.WriteHeader(c.status)
			io.WriteString(w, c.body)
			return w.Result(), nil
		})}
		e := openTest(t, t.TempDir(), client)
		err := e.request(context.Background(), http.MethodPost, "/messages", "token", nil, nil)
		var d *NoteDelivery
		if !errors.As(err, &d) || d.Outcome != c.outcome || !strings.Contains(err.Error(), d.Text) {
			t.Fatalf("%d: %v", c.status, err)
		}
		if c.status == 404 && !errors.Is(err, ErrNotInService) {
			t.Fatalf("a refused note lost its typed refusal: %v", err)
		}
	}
	// A 503 without a delivery is the ordinary uncertain failure.
	client := &http.Client{Transport: roundTrip(func(*http.Request) (*http.Response, error) {
		w := httptest.NewRecorder()
		w.WriteHeader(503)
		io.WriteString(w, `{"code":"unavailable"}`)
		return w.Result(), nil
	})}
	e := openTest(t, t.TempDir(), client)
	if err := e.request(context.Background(), http.MethodPost, "/messages", "token", nil, nil); errors.As(err, new(*NoteDelivery)) {
		t.Fatalf("plain 503: %v", err)
	}
}
