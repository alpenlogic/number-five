package mcpserver

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"
	"time"
)

func TestCodexIdleStreamClosesWhenAssignmentRevoked(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var revoked atomic.Bool
	f, conn := streamHarness(t, ctx, `{"dialToneMs":30000,"maxEventStreamsPerNumber":8,"complete":true}`, RingStream, func() error {
		if revoked.Load() {
			return ErrFenced
		}
		return nil
	})
	w := f.stream(t)
	fmt.Fprintf(w, "id: 1\nevent: dialtone\ndata: %s\n\n", streamTone)
	rings(ctx, conn, 100*time.Millisecond)
	closed := make(chan struct{})
	go func() {
		defer close(closed)
		for id := 2; ; id++ {
			if _, err := fmt.Fprintf(w, "id: %d\nevent: dialtone\ndata: %s\n\n", id, streamTone); err != nil {
				return
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(20 * time.Millisecond):
			}
		}
	}()
	revoked.Store(true)
	select {
	case <-closed:
	case <-time.After(6 * time.Second):
		t.Fatal("healthy idle stream stayed open after local assignment revocation; no hint or reconnect rechecks the guard")
	}
}
