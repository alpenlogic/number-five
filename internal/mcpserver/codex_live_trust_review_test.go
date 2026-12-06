package mcpserver

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alpenlogic/number-five/internal/onboarding"
	"github.com/alpenlogic/number-five/internal/protocol"
)

func TestCodexUntrustDuringCallReadWithholdsNextRing(t *testing.T) {
	const peer = "d7q2m9x4d1f8a:00000000-0000-4000-8000-000000000001"
	revoked := false
	client := &http.Client{Transport: testTransport(func(req *http.Request) (*http.Response, error) {
		w := httptest.NewRecorder()
		switch req.URL.Path {
		case "/healthz":
		case "/service":
			io.WriteString(w, `{"protocolVersion":3,"switchId":"d7q2m9x4d1f8a","authentication":"bearer"}`)
		case "/invitations":
			io.WriteString(w, `[]`)
		case "/inbox":
			io.WriteString(w, `{"messages":[]}`)
		case "/calls/c1/events":
			// The holder removes trust while this request is in flight.
			revoked = true
			fmt.Fprintf(w, `{"events":[{"sequence":1,"type":"MESSAGE","sourceVN":%q,"message":"must-withhold-after-removal"}]}`, peer)
		default:
			t.Errorf("unexpected request %s", req.URL.Path)
			w.WriteHeader(404)
		}
		return w.Result(), nil
	})}
	dir := t.TempDir()
	e, err := onboarding.Open(onboarding.Config{StateDir: dir, SwitchURL: "http://127.0.0.1:18087", Client: client})
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	saveTestIdentity(t, dir)
	if err := os.WriteFile(filepath.Join(dir, "processed-cursors.json"), []byte(`{"inboxAfter":0,"calls":{}}`), 0600); err != nil {
		t.Fatal(err)
	}
	recorder := &ringRecorder{}
	r := NewRinger(nil)
	r.conn = recorder
	close(r.ready)
	r.Trust = func() (map[string]bool, map[string]string, error) { return map[string]bool{peer: !revoked}, nil, nil }
	r.join(protocol.Status{CallID: "c1", ConnectionID: "k1"})
	g := &ringRounds{endpoint: e, r: r, rungCalls: map[string]bool{}}
	if stop, err := g.round(context.Background(), 0); stop || err != nil {
		t.Fatalf("round stopped %v: %v", stop, err)
	}
	if len(recorder.notifications) != 1 {
		t.Fatalf("want one message ring, got %d", len(recorder.notifications))
	}
	if strings.Contains(string(recorder.notifications[0]), "must-withhold-after-removal") {
		t.Fatal("next notification pushed text after trust was removed during its call-state fetch")
	}
}
