package calls

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alpenlogic/number-five/internal/protocol"
)

func requireDevelopmentTracing(t *testing.T) {
	t.Helper()
	if !DevelopmentTracing {
		t.Skip("development journal capability is excluded from this build")
	}
}

func newStore(t *testing.T, limit int) *Store {
	t.Helper()
	window := limit
	if window == 0 {
		window = DefaultWindowBytes
	}
	s, err := observedTestStore(t, Config{Directory: t.TempDir(), BufferBytes: limit, MaxMessageBytes: min(4096, window*MaxMessagePercent/100)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}
func dial(t *testing.T, s *Store) protocol.Status {
	t.Helper()
	st, err := s.Create("A", protocol.Dial{DestinationVN: "B", RunID: "test-run"})
	if err != nil {
		t.Fatal(err)
	}
	return st
}
func all(t *testing.T, s *Store, id, vn string) []protocol.Event {
	t.Helper()
	var out []protocol.Event
	var after uint64
	for {
		batch, err := s.Events(context.Background(), id, vn, after, 0)
		if err != nil {
			t.Fatal(err)
		}
		if len(batch.Events) == 0 {
			break
		}
		out = append(out, batch.Events...)
		after = out[len(out)-1].Sequence
	}
	return out
}
func transcript(t *testing.T, s *Store, id string) []protocol.Event {
	requireDevelopmentTracing(t)
	t.Helper()
	r, err := s.Transcript(id, "A")
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	var events []protocol.Event
	scan := bufio.NewScanner(r)
	for scan.Scan() {
		var e protocol.Event
		if err = json.Unmarshal(scan.Bytes(), &e); err != nil {
			t.Fatal(err)
		}
		events = append(events, e)
	}
	if err = scan.Err(); err != nil {
		t.Fatal(err)
	}
	return events
}
func TestConcurrentWritesOrderingMemoryReplayAndTranscript(t *testing.T) {
	for _, limit := range []int{0, 1 << 20} {
		t.Run(fmt.Sprint(limit), func(t *testing.T) {
			s := newStore(t, limit)
			st := dial(t, s)
			if _, err := s.Answer(st.CallID, "B"); err != nil {
				t.Fatal(err)
			}
			const n = 80
			start := make(chan struct{})
			errs := make(chan error, n)
			var wg sync.WaitGroup
			for i := 0; i < n; i++ {
				wg.Add(1)
				go func(i int) {
					defer wg.Done()
					<-start
					vn := "A"
					if i%2 == 1 {
						vn = "B"
					}
					_, err := s.Speak(st.CallID, vn, protocol.Message{Message: fmt.Sprintf("message %d", i), MessageID: fmt.Sprint(i)})
					errs <- err
				}(i)
			}
			close(start)
			wg.Wait()
			close(errs)
			for err := range errs {
				if err != nil {
					t.Fatal(err)
				}
			}
			events := all(t, s, st.CallID, "A")
			if len(events) != n+4 {
				t.Fatalf("events: got %d", len(events))
			}
			if !reflect.DeepEqual(events, all(t, s, st.CallID, "B")) {
				t.Fatal("listeners see different authoritative order")
			}
			if DevelopmentTracing && !reflect.DeepEqual(events, transcript(t, s, st.CallID)) {
				t.Fatal("transcript differs from live/replayed events")
			}
			seen := map[string]bool{}
			for i, e := range events {
				if e.Sequence != uint64(i+1) || e.CallID != st.CallID || e.RunID != "test-run" || e.StartTimestamp.IsZero() || e.EndTimestamp.IsZero() || e.ReceivedAt.IsZero() || e.CommittedAt.Before(e.ReceivedAt) {
					t.Fatalf("invalid event: %+v", e)
				}
				if e.Type == "MESSAGE" {
					if seen[e.MessageID] {
						t.Fatal("duplicate message")
					}
					seen[e.MessageID] = true
				}
			}
			got, err := s.Status(st.CallID, "A")
			if err != nil || got.BufferBytes > max(limit, DefaultWindowBytes) {
				t.Fatalf("memory bound: %+v %v", got, err)
			}
		})
	}
}
func TestLifecycleLateJoinAndIdempotency(t *testing.T) {
	s := newStore(t, 0)
	st := dial(t, s)
	ctx := context.Background()
	if st.LastSequence != 3 || !st.Connected["A"] || st.Connected["B"] {
		t.Fatalf("initial state: %+v", st)
	}
	inv, err := s.Invitations(ctx, "B", 0)
	if err != nil || len(inv) != 1 {
		t.Fatalf("invitation: %v %v", inv, err)
	}
	if _, err = s.Speak(st.CallID, "B", protocol.Message{Message: "not joined", MessageID: "no"}); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	m := protocol.Message{Message: "before answer", MessageID: "same"}
	first, err := s.Speak(st.CallID, "A", m)
	if err != nil {
		t.Fatal(err)
	}
	const retries = 20
	var wg sync.WaitGroup
	for i := 0; i < retries; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			e, err := s.Speak(st.CallID, "A", m)
			if err != nil || e.Sequence != first.Sequence {
				t.Errorf("retry: %+v %v", e, err)
			}
		}()
	}
	wg.Wait()
	m.Message = "changed"
	if _, err = s.Speak(st.CallID, "A", m); !errors.Is(err, ErrConflict) {
		t.Fatal("reused key should conflict", err)
	}
	if _, err = s.Leave(st.CallID, "B"); err != nil {
		t.Fatal(err)
	}
	joined, err := s.Answer(st.CallID, "B")
	if err != nil || !joined.Connected["B"] {
		t.Fatal(err)
	}
	if events := all(t, s, st.CallID, "B"); events[3].Message != "before answer" {
		t.Fatal("late join lost history")
	}
	joined2, err := s.Answer(st.CallID, "B")
	if err != nil || joined2.LastSequence != joined.LastSequence {
		t.Fatal("answer should be idempotent")
	}
	// Like a phone call, one side hanging up ends an answered call for both.
	ended, err := s.Leave(st.CallID, "A")
	if err != nil || !ended.Ended || ended.Connected["B"] {
		t.Fatalf("hangup did not end the call for both: %+v %v", ended, err)
	}
	// The ended call is released: a retried hangup, a rejoin, a send and a
	// transcript request all find it gone.
	if _, err = s.Leave(st.CallID, "B"); !errors.Is(err, ErrNotFound) {
		t.Fatal("retried hangup after end", err)
	}
	if _, err = s.Answer(st.CallID, "A"); !errors.Is(err, ErrNotFound) {
		t.Fatal("reopened ended call", err)
	}
	if _, err = s.Speak(st.CallID, "A", protocol.Message{Message: "after end", MessageID: "new"}); !errors.Is(err, ErrNotFound) {
		t.Fatal("write after end", err)
	}
	if _, err = s.Transcript(st.CallID, "A"); !errors.Is(err, ErrNotFound) {
		t.Fatal("transcript route after end", err)
	}
	unanswered := dial(t, s)
	closed, err := s.Leave(unanswered.CallID, "A")
	if err != nil || !closed.Ended {
		t.Fatal("invitation counted as connected participant")
	}
}
func TestIndependentCursorsAndPagination(t *testing.T) {
	s := newStore(t, 0)
	st := dial(t, s)
	for i := 0; i < 150; i++ {
		if _, err := s.Speak(st.CallID, "A", protocol.Message{Message: "page", MessageID: fmt.Sprint(i)}); err != nil {
			t.Fatal(err)
		}
	}
	a, err := s.Events(context.Background(), st.CallID, "A", 0, 0)
	if err != nil || len(a.Events) != 128 {
		t.Fatalf("page one: %d %v", len(a.Events), err)
	}
	b, err := s.Events(context.Background(), st.CallID, "B", 5, 0)
	if err != nil || b.Events[0].Sequence != 6 {
		t.Fatal("cursor interference", err)
	}
	replay, err := s.Events(context.Background(), st.CallID, "A", 0, 0)
	if err != nil || !reflect.DeepEqual(a, replay) {
		t.Fatal("read advanced server cursor")
	}
	page2, err := s.Events(context.Background(), st.CallID, "A", 128, 0)
	if err != nil || len(page2.Events) != 25 || page2.Events[0].Sequence != 129 {
		t.Fatal("replay pagination", err)
	}
	if _, err = s.Events(context.Background(), st.CallID, "A", 9999, 0); !errors.Is(err, ErrInvalid) {
		t.Fatal("future cursor accepted")
	}
}
func TestLongPollTimeoutCancellationAndInvitation(t *testing.T) {
	s := newStore(t, 4096)
	st := dial(t, s)
	ctx := context.Background()
	result := make(chan protocol.Events, 1)
	errs := make(chan error, 1)
	go func() {
		out, err := s.Events(ctx, st.CallID, "A", st.LastSequence, time.Second)
		result <- out
		errs <- err
	}()
	select {
	case <-result:
		t.Fatal("long poll returned before write")
	case <-time.After(25 * time.Millisecond):
	}
	e, err := s.Speak(st.CallID, "A", protocol.Message{Message: "wake", MessageID: "wake"})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case out := <-result:
		if len(out.Events) != 1 || out.Events[0].Sequence != e.Sequence {
			t.Fatalf("wake result %+v", out)
		}
		if err = <-errs; err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("long poll failed to wake")
	}
	started := time.Now()
	out, err := s.Events(ctx, st.CallID, "A", e.Sequence, 30*time.Millisecond)
	if err != nil || len(out.Events) != 0 || time.Since(started) < 20*time.Millisecond {
		t.Fatal("timeout behavior", err)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err = s.Events(canceled, st.CallID, "A", e.Sequence, time.Second); !errors.Is(err, context.Canceled) {
		t.Fatal("cancellation", err)
	}
	invites := make(chan []protocol.Status, 1)
	go func() { v, _ := s.Invitations(ctx, "C", time.Second); invites <- v }()
	created, err := s.Create("A", protocol.Dial{DestinationVN: "C"})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case v := <-invites:
		if len(v) != 1 || v[0].CallID != created.CallID {
			t.Fatal("invitation wake")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("invitation hung")
	}
}
func TestAuthorizationValidationAndTranscriptSnapshot(t *testing.T) {
	s := newStore(t, 1024)
	st := dial(t, s)
	if _, err := s.Status(st.CallID, "C"); !errors.Is(err, ErrForbidden) {
		t.Fatal(err)
	}
	wantTranscript := ErrForbidden
	if !DevelopmentTracing {
		wantTranscript = ErrNotFound
	}
	if _, err := s.Transcript(st.CallID, "C"); !errors.Is(err, wantTranscript) {
		t.Fatal(err)
	}
	if _, err := s.Status("missing", "A"); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	for _, m := range []protocol.Message{{Message: "x"}, {Message: " ", MessageID: "i"}, {Message: "x", MessageID: "i", StartTimestamp: time.Now(), EndTimestamp: time.Now().Add(-time.Hour)}} {
		if _, err := s.Speak(st.CallID, "A", m); !errors.Is(err, ErrInvalid) {
			t.Fatalf("invalid message accepted %+v", m)
		}
	}
	var large *TooLarge
	if _, err := s.Speak(st.CallID, "A", protocol.Message{Message: strings.Repeat("x", 4097), MessageID: "i"}); !errors.As(err, &large) || large.Size != 4097 || large.Limit != s.cfg.MaxMessageBytes {
		t.Fatalf("oversize message = %v; want TooLarge with its size and the limit", err)
	}
	if !DevelopmentTracing {
		if _, err := s.Transcript(st.CallID, "A"); !errors.Is(err, ErrNotFound) {
			t.Fatal("production exposed an archive", err)
		}
		return
	}
	r, err := s.Transcript(st.CallID, "A")
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if _, err = s.Speak(st.CallID, "A", protocol.Message{Message: "after snapshot", MessageID: "snap"}); err != nil {
		t.Fatal(err)
	}
	b, err := io.ReadAll(r)
	if err != nil || strings.Contains(string(b), "after snapshot") {
		t.Fatal("transcript snapshot changed", err)
	}
}

// TestRestartRestoresNoCalls: calls live only in memory. After a crash the
// old call is gone, its journal stays byte-for-byte as evidence (even when
// corrupt), and the restarted switch serves new calls.
func TestRestartRestoresNoCalls(t *testing.T) {
	dir := t.TempDir()
	cfg := Config{Directory: dir, MaxMessageBytes: 4096}
	s, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	st := dial(t, s)
	if _, err = s.Speak(st.CallID, "A", protocol.Message{Message: "said before the crash", MessageID: "m"}); err != nil {
		t.Fatal(err)
	}
	// Simulate loss of process state without the graceful shutdown events.
	if err = s.calls[st.CallID].journal.close(); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "call-"+st.CallID+".jsonl")
	corrupt := filepath.Join(dir, "call-corrupt.jsonl")
	if err = os.WriteFile(corrupt, []byte("{bad"), 0600); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(path)
	restarted, err := New(cfg)
	if err != nil {
		t.Fatalf("restart failed on old journals: %v", err)
	}
	defer restarted.Close()
	if _, err := restarted.Status(st.CallID, "A"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("old call after restart = %v; want ErrNotFound", err)
	}
	if _, err := restarted.Events(context.Background(), st.CallID, "A", 0, 0); !errors.Is(err, ErrNotFound) {
		t.Fatalf("old history after restart = %v; want ErrNotFound", err)
	}
	if _, err := restarted.Speak(st.CallID, "A", protocol.Message{Message: "m", MessageID: "m2"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("send to old call after restart = %v; want ErrNotFound", err)
	}
	if after, _ := os.ReadFile(path); string(after) != string(before) {
		t.Fatal("restart modified an old journal")
	}
	if b, _ := os.ReadFile(corrupt); string(b) != "{bad" {
		t.Fatal("restart modified a corrupt journal")
	}
	fresh := dial(t, restarted)
	if _, err = restarted.Speak(fresh.CallID, "A", protocol.Message{Message: "new call", MessageID: "m"}); err != nil {
		t.Fatal(err)
	}
}
func TestPersistenceFailureDoesNotAcknowledgeOrAdvanceSequence(t *testing.T) {
	s := newStore(t, 1024)
	st := dial(t, s)
	c := s.calls[st.CallID]
	_ = c.journal.close()
	if _, err := s.Speak(st.CallID, "A", protocol.Message{Message: "failed", MessageID: "fail"}); !errors.Is(err, ErrUnavailable) {
		t.Fatal("write falsely acknowledged", err)
	}
	if c.status.LastSequence != st.LastSequence {
		t.Fatal("failed commit advanced sequence")
	}
	if _, err := s.Events(context.Background(), st.CallID, "A", st.LastSequence, 0); !errors.Is(err, ErrUnavailable) {
		t.Fatal("poisoned call should fail closed", err)
	}
}

// TestOversizeEncodedEventIsRejectedWithoutSideEffects: escaping makes a
// payload within maxMessageBytes encode larger than the whole window. It is
// refused before a sequence, receipt or eviction, and a retry stays refused.
func TestOversizeEncodedEventIsRejectedWithoutSideEffects(t *testing.T) {
	s, err := New(Config{Directory: t.TempDir(), MaxMessageBytes: 16 << 10})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	st := dial(t, s)
	if _, err = s.Speak(st.CallID, "A", protocol.Message{Message: "kept", MessageID: "kept"}); err != nil {
		t.Fatal(err)
	}
	before, _ := s.Status(st.CallID, "A")
	history := all(t, s, st.CallID, "A")
	// 16 KiB of control characters encodes as \u0000 escapes, about 96 KiB.
	big := protocol.Message{Message: strings.Repeat("\x00", 16<<10), MessageID: "big"}
	for range 2 {
		if _, err = s.Speak(st.CallID, "A", big); !errors.Is(err, ErrTooLarge) {
			t.Fatalf("oversize encoded event = %v; want ErrTooLarge", err)
		}
	}
	after, _ := s.Status(st.CallID, "A")
	if after.LastSequence != before.LastSequence || after.BufferBytes != before.BufferBytes || s.receipts.Load() != 1 {
		t.Fatalf("rejection had side effects: %+v -> %+v, receipts %d", before, after, s.receipts.Load())
	}
	if !reflect.DeepEqual(history, all(t, s, st.CallID, "A")) {
		t.Fatal("rejection evicted or changed history")
	}
	// The same payload that fits once escaped-free is accepted.
	if _, err = s.Speak(st.CallID, "A", protocol.Message{Message: strings.Repeat("x", 16<<10), MessageID: "fits"}); err != nil {
		t.Fatal(err)
	}
}
