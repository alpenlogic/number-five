package tests

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/alpenlogic/number-five/internal/calls"
	"github.com/alpenlogic/number-five/internal/protocol"
	"github.com/alpenlogic/number-five/internal/transport/rest"
	"github.com/alpenlogic/number-five/internal/vphone"
)

// TestRESTReplayWindowGapAndOversize checks the wire contract: a cursor
// before the window is 410 cursor_expired with resumeAfter, which the Go
// client surfaces (the MCP ring test covers the onboarding client), and an
// event too large for the window is 413 too_large.
func TestRESTReplayWindowGapAndOversize(t *testing.T) {
	s, err := calls.New(calls.Config{Directory: t.TempDir(), BufferBytes: calls.MinWindowBytes, MaxMessageBytes: 400})
	if err != nil {
		t.Fatal(err)
	}
	server := startHTTP(t, (&rest.Server{Store: s, Credentials: map[string]string{"d7q2m9x4d1f8a:00000000-0000-4000-8000-000000000001": "test-secret-A", "d7q2m9x4d1f8a:00000000-0000-4000-8000-000000000002": "test-secret-B"}, MaxWait: time.Second, MaxBody: 100000}).Handler())
	t.Cleanup(func() { _ = s.Close(); server.Close() })
	ctx := context.Background()
	a := server.phone("test-secret-A")
	st, err := a.Dial(ctx, "d7q2m9x4d1f8a:00000000-0000-4000-8000-000000000002", "")
	if err != nil {
		t.Fatal(err)
	}
	var last protocol.Event
	for i := range 12 {
		if last, err = a.Speak(ctx, st.CallID, protocol.Message{MessageID: fmt.Sprint(i), Message: strings.Repeat("m", 200)}); err != nil {
			t.Fatal(err)
		}
	}
	_, err = a.Listen(ctx, st.CallID, 0, 0)
	var api *vphone.Error
	if !errors.As(err, &api) || api.Status != 410 || api.Code != "cursor_expired" || api.ResumeAfter == 0 {
		t.Fatalf("read before the window = %v; want 410 cursor_expired with resumeAfter", err)
	}
	page, err := a.Listen(ctx, st.CallID, api.ResumeAfter, 0)
	if err != nil || page.Events[0].Sequence != api.ResumeAfter+1 || page.Events[len(page.Events)-1].Sequence != last.Sequence {
		t.Fatalf("resuming after %d = %v", api.ResumeAfter, err)
	}
	_, err = a.Speak(ctx, st.CallID, protocol.Message{MessageID: "big", Message: strings.Repeat("\x00", 400)})
	if !errors.As(err, &api) || api.Status != 413 || api.Code != "too_large" || api.Scope != "message" || api.Size != 2400 || api.Limit != 400 {
		t.Fatalf("oversize message = %+v; want 413 too_large with stored size 2400 and limit 400", err)
	}
}

// TestRESTWholeEventTooLargeIsScoped: in a very small window, long escaped
// IDs can make a one-byte message's event too large. The error says it is
// the event, not the message, that exceeded the window.
func TestRESTWholeEventTooLargeIsScoped(t *testing.T) {
	s, err := calls.New(calls.Config{Directory: t.TempDir(), BufferBytes: calls.MinWindowBytes, MaxMessageBytes: 400})
	if err != nil {
		t.Fatal(err)
	}
	server := startHTTP(t, (&rest.Server{Store: s, Credentials: map[string]string{"d7q2m9x4d1f8a:00000000-0000-4000-8000-000000000001": "test-secret-A", "d7q2m9x4d1f8a:00000000-0000-4000-8000-000000000002": "test-secret-B"}, MaxWait: time.Second, MaxBody: 100000}).Handler())
	t.Cleanup(func() { _ = s.Close(); server.Close() })
	ctx := context.Background()
	a := server.phone("test-secret-A")
	st, err := a.Dial(ctx, "d7q2m9x4d1f8a:00000000-0000-4000-8000-000000000002", strings.Repeat("\x01", 64))
	if err != nil {
		t.Fatal(err)
	}
	_, err = a.Speak(ctx, st.CallID, protocol.Message{MessageID: strings.Repeat("\x01", 128), Message: "x"})
	var api *vphone.Error
	if !errors.As(err, &api) || api.Status != 413 || api.Scope != "event" || api.Limit != calls.MinWindowBytes || api.Size <= api.Limit {
		t.Fatalf("whole-event overflow = %+v; want 413 too_large scope event over the window", err)
	}
}
