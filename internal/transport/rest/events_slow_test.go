package rest

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/alpenlogic/number-five/internal/events"
)

type slowHintWriter struct {
	header http.Header
	hub    *events.Hub
	reg    *revocable
	hints  int
}

func (w *slowHintWriter) Header() http.Header              { return w.header }
func (w *slowHintWriter) WriteHeader(int)                  {}
func (w *slowHintWriter) Flush()                           {}
func (w *slowHintWriter) SetWriteDeadline(time.Time) error { return nil }
func (w *slowHintWriter) Write(p []byte) (int, error) {
	if strings.Contains(string(p), "event: dialtone") {
		for i := 0; i < 8; i++ {
			w.hub.Publish(vnA, events.Hint{Kind: events.Call, CallID: fmt.Sprint(i)})
		}
	}
	if strings.Contains(string(p), "event: call") {
		w.reg.revoked.Store(true)
		time.Sleep(40 * time.Millisecond) // each write completes before its 60ms deadline
		w.hints++
	}
	return len(p), nil
}

func TestRevocationIsCheckedBetweenQueuedHints(t *testing.T) {
	hub := events.New(4, 10, 16)
	defer hub.Close()
	reg := &revocable{}
	s := &Server{Registry: reg, Events: hub, DialTone: 60 * time.Millisecond}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	req := httptest.NewRequest("GET", "/events", nil).WithContext(ctx)
	req.Header.Set("Authorization", "Bearer secret-A")
	req.Header.Set("X-Authenticated-VN", vnA)
	w := &slowHintWriter{header: make(http.Header), hub: hub, reg: reg}
	s.streamEvents(w, req)
	if w.hints > 2 {
		t.Fatalf("sent %d hints after revocation; batch postponed auth check far beyond dialtone interval", w.hints)
	}
}
