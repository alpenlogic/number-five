package ring

import (
	"context"
	"errors"
	"io"
	"testing"
	"time"
)

func TestReviewReconnectInterruptsExistingBackoff(t *testing.T) {
	opens := make(chan struct{}, 8)
	r := &Receiver{
		Open:       func(context.Context) (io.ReadCloser, error) { opens <- struct{}{}; return nil, errors.New("offline") },
		MinBackoff: 24 * time.Hour, MaxBackoff: 24 * time.Hour,
	}
	cancel, done := run(t, r)
	defer func() { cancel(); <-done }()
	<-opens
	deadline := time.Now().Add(time.Second)
	for r.Health().LastErr == "" && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	// Let the failed session enter its existing wait. Reconnect must wake
	// that wait, not merely set a flag read after it eventually expires.
	time.Sleep(20 * time.Millisecond)
	r.Reconnect()
	select {
	case <-opens:
	case <-time.After(time.Second):
		t.Fatal("Reconnect left the receiver sleeping in its previous backoff")
	}
}
