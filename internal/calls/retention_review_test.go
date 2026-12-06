package calls

import (
	"context"
	"errors"
	"github.com/alpenlogic/number-five/internal/protocol"
	"sync"
	"testing"
	"time"
)

func TestCodexReviewFormerParticipantCannotReadAfterEnd(t *testing.T) {
	requireDevelopmentTracing(t)
	s := newStore(t, 0)
	id := connectPair(t, s, "A", "B")
	bridge(t, s, id, "A", "C", "invite-c", "retained")
	if _, err := s.Leave(id, "C"); err != nil {
		t.Fatal(err)
	}
	if _, err := say(s, id, "A", "secret", "AFTER-C-LEFT"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Leave(id, "A"); err != nil {
		t.Fatal(err)
	}
	got, err := s.Events(context.Background(), id, "C", 0, 0)
	if !errors.Is(err, ErrNotFound) {
		for _, e := range got.Events {
			if e.Message == "AFTER-C-LEFT" {
				t.Fatal("former participant C read a message sent after leaving once the call ended")
			}
		}
		t.Fatalf("former participant read: %+v, %v; want not found", got, err)
	}
}

func TestCodexReviewEvictionAccessTimestampRace(t *testing.T) {
	// Model one retained context pinned by an outstanding read while other
	// ended contexts repeatedly trigger cap eviction. No background sweeper.
	pinned := &call{waiters: 1, accessed: time.Now(), status: protocol.Status{CallID: "pinned"}, journal: &journal{closed: true}}
	s := &Store{ended: map[string]*call{"pinned": pinned}, endedBytes: endedContextOverhead, cfg: Config{MaxEndedContextBytes: endedContextOverhead + 1}}
	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			default:
			}
			pinned.mu.Lock()
			pinned.accessed = time.Now()
			pinned.mu.Unlock()
		}
	}()
	for i := 0; i < 1000; i++ {
		victim := &call{accessed: time.Now().Add(-time.Hour), status: protocol.Status{CallID: "victim"}, journal: &journal{closed: true}}
		s.mu.Lock()
		s.ended["victim"] = victim
		s.endedBytes += endedContextOverhead
		s.evictEnded(nil)
		s.mu.Unlock()
	}
	close(stop)
	wg.Wait()
}
