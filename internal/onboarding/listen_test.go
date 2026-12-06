package onboarding

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"
)

// A long Listen is a chain of short long-polls, each inside the request
// timeout and the switch's maxWaitMs, ending at the first events; a zero
// wait is one immediate read.
func TestListenChainsShortPollsUntilEvents(t *testing.T) {
	enroll := 0
	base := fakeClient(t, &enroll, false).Transport
	var waits []int
	client := &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/service" {
			w := httptest.NewRecorder()
			io.WriteString(w, `{"protocolVersion":3,"switchId":"d7q2m9x4d1f8a","authentication":"bearer","selfRegistration":true,"contactInbox":true,"maxWaitMs":1000}`)
			return w.Result(), nil
		}
		if r.URL.Path != "/calls/c1/events" {
			return base.RoundTrip(r)
		}
		ms, _ := strconv.Atoi(r.URL.Query().Get("waitMs"))
		waits = append(waits, ms)
		w := httptest.NewRecorder()
		if len(waits) < 3 {
			io.WriteString(w, `{"events":[],"ended":false}`)
		} else {
			io.WriteString(w, `{"events":[{"callId":"c1","sequence":4,"type":"PARTICIPANT_JOINED"}],"ended":false}`)
		}
		return w.Result(), nil
	})}
	e := openTest(t, t.TempDir(), client)
	if _, err := e.Enroll(context.Background(), testAccount, "endpoint"); err != nil {
		t.Fatal(err)
	}

	evs, err := e.Listen(context.Background(), "c1", 3, time.Minute)
	if err != nil || len(evs.Events) != 1 || evs.Events[0].Sequence != 4 {
		t.Fatalf("listen: %+v, %v; want the join", evs, err)
	}
	if len(waits) != 3 {
		t.Fatalf("%d polls; want 3, stopping at the first events", len(waits))
	}
	for _, ms := range waits {
		if ms <= 0 || ms > 1000 {
			t.Fatalf("poll waits %v; each must be within the switch's 1000 ms", waits)
		}
	}

	waits = nil
	if _, err := e.Listen(context.Background(), "c1", 3, 0); err != nil || len(waits) != 1 || waits[0] != 0 {
		t.Fatalf("zero wait polled %v (%v); want one immediate read", waits, err)
	}
}
