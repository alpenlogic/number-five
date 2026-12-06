package mcpserver

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
)

func TestAPossibleSleepRingsOnceAsWake(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	started := make(chan *ringRounds, 1)
	testRounds = func(g *ringRounds) { started <- g }
	t.Cleanup(func() { testRounds = nil })
	conn, _ := ringHarness(t, ctx, func(w *httptest.ResponseRecorder, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		io.WriteString(w, `{"code":"not_found"}`)
	}, true)
	g := <-started
	from := time.Date(2026, 11, 14, 2, 10, 0, 0, time.UTC)
	g.sleptBetween(from, from.Add(90*time.Minute))
	var wakes []string
	deadline := time.Now().Add(6 * time.Second)
	for time.Now().Before(deadline) {
		readCtx, done := context.WithDeadline(ctx, deadline)
		msg, err := conn.Read(readCtx)
		done()
		if err != nil {
			break
		}
		if req, ok := msg.(*jsonrpc.Request); ok && req.Method == channelNotification {
			var ev struct {
				Content string
				Meta    map[string]string
			}
			json.Unmarshal(req.Params, &ev)
			if ev.Meta["kind"] == "wake" {
				wakes = append(wakes, ev.Content)
			}
		}
	}
	if len(wakes) != 1 || !strings.Contains(wakes[0], "between 02:10:00Z and 03:40:00Z") || !strings.Contains(wakes[0], "rechecked") {
		t.Fatalf("wake rings %q", wakes)
	}
}
