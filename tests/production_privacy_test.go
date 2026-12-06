//go:build production

package tests

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"io/fs"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alpenlogic/number-five/internal/calls"
	"github.com/alpenlogic/number-five/internal/protocol"
	"github.com/alpenlogic/number-five/internal/transport/rest"
)

type forbiddenPlaintextInbox struct{ called bool }

func (i *forbiddenPlaintextInbox) Post(string, protocol.ContactRequest) (protocol.ContactMessage, error) {
	i.called = true
	return protocol.ContactMessage{}, nil
}
func (i *forbiddenPlaintextInbox) List(string, uint64) (protocol.Inbox, error) {
	i.called = true
	return protocol.Inbox{}, nil
}

// Real HTTP over net.Pipe, with synthetic credentials and no live service or
// model peers. Payloads must travel to authorized participants, but cannot be
// diverted to the former journals/display, even through injected writers.
func TestProductionPrivacyAcrossHTTPCallLifecycle(t *testing.T) {
	const marker = "PAYLOAD-MUST-NOT-BE-RECORDED-3d69b0"
	const a = "d7q2m9x4d1f8a:00000000-0000-4000-8000-000000000001"
	const b = "d7q2m9x4d1f8a:00000000-0000-4000-8000-000000000002"
	const c = "d7q2m9x4d1f8a:00000000-0000-4000-8000-000000000003"
	base := t.TempDir()
	dir := filepath.Join(base, "call-journals")
	var output, requestJournal bytes.Buffer
	var lifecycle []calls.LifecycleRecord
	store, err := calls.New(calls.Config{
		Directory: dir, MaxMessageBytes: 4096, Output: &output,
		ObserveLifecycle: func(record calls.LifecycleRecord) { lifecycle = append(lifecycle, record) },
	})
	if err != nil {
		t.Fatal(err)
	}
	inbox := &forbiddenPlaintextInbox{}
	server := startHTTP(t, (&rest.Server{Store: store, Inbox: inbox,
		Credentials: map[string]string{a: "prod-test-A", b: "prod-test-B", c: "prod-test-C"},
		RequestLog:  &requestJournal, MaxWait: 100 * time.Millisecond, MaxBody: 32768,
	}).Handler())
	t.Cleanup(func() { server.Close(); store.Close() })
	request := func(method, path, token string, body any, want int) []byte {
		t.Helper()
		var encoded []byte
		if body != nil {
			encoded, err = json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
		}
		req, _ := http.NewRequest(method, server.URL+path, bytes.NewReader(encoded))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-VPhone-Experiment-ID", marker)
		response, err := server.Client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		raw, err := io.ReadAll(response.Body)
		if err != nil || response.StatusCode != want {
			t.Fatalf("%s %s: HTTP %d, want %d (%v): %s", method, path, response.StatusCode, want, err, raw)
		}
		return raw
	}
	var service map[string]any
	json.Unmarshal(request("GET", "/service", "", nil, 200), &service)
	if service["contactInbox"] != false || service["developmentTracing"] != false {
		t.Fatalf("production capabilities: %v", service)
	}
	var status protocol.Status
	json.Unmarshal(request("POST", "/calls", "prod-test-A", protocol.Dial{DestinationVN: b, RunID: marker}, 200), &status)
	call := "/calls/" + status.CallID
	request("POST", call+"/answer", "prod-test-B", nil, 200)
	message := protocol.Message{MessageID: marker + "-id", Message: marker}
	var event protocol.Event
	json.Unmarshal(request("POST", call+"/messages", "prod-test-A", message, 200), &event)
	if event.Message != marker {
		t.Fatal("production must still relay opaque call content")
	}
	var duplicate protocol.Event
	json.Unmarshal(request("POST", call+"/messages", "prod-test-A", message, 200), &duplicate)
	if !duplicate.Duplicate || duplicate.Message != "" || duplicate.Sequence != event.Sequence {
		t.Fatalf("retry receipt: %+v", duplicate)
	}
	changed := message
	changed.Message += "-changed"
	request("POST", call+"/messages", "prod-test-A", changed, 409)
	request("POST", call+"/messages", "prod-test-A", map[string]string{"messageId": marker, "message": marker, "unknown": marker}, 400)
	request("POST", call+"/messages", "prod-test-A", protocol.Message{MessageID: "oversize", Message: strings.Repeat(marker, 200)}, 413)
	var page protocol.Events
	json.Unmarshal(request("GET", call+"/events?after=0", "prod-test-B", nil, 200), &page)
	if len(page.Events) == 0 || page.Events[len(page.Events)-1].Message != marker {
		t.Fatal("authorized peer did not receive the accepted payload")
	}
	request("GET", call+"/transcript", "prod-test-A", nil, 404)
	request("POST", "/messages", "prod-test-A", protocol.ContactRequest{DestinationVN: b, MessageID: "note", Message: marker}, 404)
	request("GET", "/inbox?after=0", "prod-test-A", nil, 404)
	if inbox.called {
		t.Fatal("production invoked an injected plaintext inbox")
	}
	request("POST", call+"/invitations", "prod-test-A", protocol.Invite{DestinationVN: c, InvitationID: "prod-join", History: "none"}, 200)
	var joined protocol.Status
	json.Unmarshal(request("POST", call+"/answer", "prod-test-C", map[string]string{"invitationId": "prod-join"}, 200), &joined)
	json.Unmarshal(request("GET", call+"/events?after=0", "prod-test-C", nil, 200), &page)
	if page.HistoryFloor != joined.HistoryFloor || page.HistoryFloor == 0 {
		t.Fatal("production lost the bridge visibility boundary")
	}
	for _, e := range page.Events {
		if e.Message != "" {
			t.Fatal("late join exposed an earlier payload")
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	poll, _ := http.NewRequestWithContext(ctx, "GET", server.URL+call+"/events?after="+jsonNumber(joined.LastSequence)+"&waitMs=100", nil)
	poll.Header.Set("Authorization", "Bearer prod-test-B")
	stopCancel := time.AfterFunc(10*time.Millisecond, cancel)
	defer stopCancel.Stop()
	defer cancel()
	if response, err := server.Client.Do(poll); err == nil {
		response.Body.Close()
		t.Fatal("cancelled poll unexpectedly succeeded")
	}
	request("DELETE", call+"/participants/me", "prod-test-A", nil, 200)
	request("DELETE", call+"/participants/me", "prod-test-C", nil, 200)
	request("GET", call, "prod-test-B", nil, 404)
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	if output.Len() != 0 || requestJournal.Len() != 0 {
		t.Fatal("production honored a content/display or experimental request writer")
	}
	metadata, _ := json.Marshal(lifecycle)
	if len(lifecycle) == 0 || bytes.Contains(metadata, []byte(marker)) {
		t.Fatal("lifecycle metadata is absent or contains payload/labels")
	}
	if err := filepath.WalkDir(base, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if path != base {
			t.Errorf("production call created a filesystem entry: %s", path)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

}

func jsonNumber(v uint64) string {
	b, _ := json.Marshal(v)
	return string(b)
}
