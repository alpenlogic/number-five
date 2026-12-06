package onboarding

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/alpenlogic/number-five/internal/protocol"
)

// A call whose status showed the callee joined was answered, whether or not
// its events were read; one that never did may be reported unanswered.
func TestAnAnswerSeenInStatusIsRemembered(t *testing.T) {
	ctx := context.Background()
	for name, c := range map[string]struct {
		connected  map[string]bool
		unanswered bool
	}{
		"connected":       {map[string]bool{"caller": true, "callee": true}, false},
		"joined and left": {map[string]bool{"caller": true, "callee": false}, false},
		"still ringing":   {map[string]bool{"caller": true}, true},
		"someone else":    {map[string]bool{"caller": true, "other": true}, true},
	} {
		e := openTest(t, t.TempDir(), fakeClient(t, new(int), false))
		if _, err := e.Enroll(ctx, testAccount, "test"); err != nil {
			t.Fatal(err)
		}
		gone := false
		e.cfg.Client = &http.Client{Transport: roundTrip(func(*http.Request) (*http.Response, error) {
			w := httptest.NewRecorder()
			if gone {
				w.WriteHeader(http.StatusNotFound)
				json.NewEncoder(w).Encode(protocol.APIError{Code: "not_found"})
			} else {
				json.NewEncoder(w).Encode(protocol.Status{CallID: "id", Caller: "caller", Callee: "callee", Connected: c.connected})
			}
			return w.Result(), nil
		})}
		e.dials.add("id", "callee", time.Now().Add(-time.Second))
		if _, err := e.CallStatus(ctx, "id"); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		gone = true
		_, err := e.CallStatus(ctx, "id")
		var unanswered *ProbablyUnanswered
		if !errors.Is(err, ErrCallGone) || errors.As(err, &unanswered) != c.unanswered {
			t.Errorf("%s: %v", name, err)
		}
	}
}
