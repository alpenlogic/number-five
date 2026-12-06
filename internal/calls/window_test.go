package calls

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alpenlogic/number-five/internal/protocol"
)

// fillPast sends messages until the call's first n events have been evicted.
func fillPast(t *testing.T, s *Store, id string, n uint64) {
	t.Helper()
	for i := 0; ; i++ {
		s.mu.Lock()
		c := s.calls[id]
		s.mu.Unlock()
		c.mu.Lock()
		oldest := c.oldest()
		c.mu.Unlock()
		if oldest > n {
			return
		}
		if _, err := s.Speak(id, "A", protocol.Message{Message: strings.Repeat("w", 200), MessageID: fmt.Sprint("fill-", i)}); err != nil {
			t.Fatal(err)
		}
	}
}

func oldestOf(s *Store, id string) uint64 {
	s.mu.Lock()
	c := s.calls[id]
	s.mu.Unlock()
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.oldest()
}

func TestWindowEvictsWholeEventsAndExpiresCursorsBeforeIt(t *testing.T) {
	s := newStore(t, MinWindowBytes)
	st := dial(t, s)
	if _, err := s.Answer(st.CallID, "B"); err != nil {
		t.Fatal(err)
	}
	fillPast(t, s, st.CallID, 5)
	oldest := oldestOf(s, st.CallID)
	got, _ := s.Status(st.CallID, "A")
	if got.BufferBytes > MinWindowBytes {
		t.Fatalf("window holds %d bytes; budget %d", got.BufferBytes, MinWindowBytes)
	}
	// after = oldest-1 is the earliest valid cursor; it starts at oldest.
	page, err := s.Events(context.Background(), st.CallID, "B", oldest-1, 0)
	if err != nil || len(page.Events) == 0 || page.Events[0].Sequence != oldest {
		t.Fatalf("read from oldest-1 = %v, %v", page.Events, err)
	}
	if page.Events[len(page.Events)-1].Sequence != got.LastSequence {
		t.Fatal("window does not end at the latest event")
	}
	for _, e := range page.Events {
		if e.Type == "MESSAGE" && len(e.Message) != 200 {
			t.Fatalf("event %d was split or truncated", e.Sequence)
		}
	}
	for _, after := range []uint64{0, oldest - 2} {
		if _, err := s.Events(context.Background(), st.CallID, "B", after, 0); !errors.Is(err, ErrCursorExpired) {
			t.Fatalf("read after %d = %v; want ErrCursorExpired", after, err)
		}
	}
}

func TestLateAnswerAfterEvictionGetsCursorExpired(t *testing.T) {
	s := newStore(t, MinWindowBytes)
	st := dial(t, s)
	// The caller talks before the callee answers, past the window.
	fillPast(t, s, st.CallID, 3)
	if _, err := s.Answer(st.CallID, "B"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Events(context.Background(), st.CallID, "B", 0, 0); !errors.Is(err, ErrCursorExpired) {
		t.Fatalf("late answerer reading from 0 = %v; want an explicit gap", err)
	}
	page, err := s.Events(context.Background(), st.CallID, "B", oldestOf(s, st.CallID)-1, 0)
	if err != nil || page.Events[len(page.Events)-1].Type != "PARTICIPANT_JOINED" {
		t.Fatalf("late answerer cannot read the retained window: %v", err)
	}
}

func TestRetryAfterEvictionStillGetsCompactAck(t *testing.T) {
	s, _ := receiptStore(t, 0)
	st := connected(t, s)
	first, err := send(s, st, "A", "early", "original")
	if err != nil || first.Duplicate || first.Message != "original" {
		t.Fatalf("first send = %+v, %v; want the full event", first, err)
	}
	fillPast(t, s, st, first.Sequence)
	ack, err := send(s, st, "A", "early", "original")
	if err != nil || !ack.Duplicate || ack.Sequence != first.Sequence || !ack.CommittedAt.Equal(first.CommittedAt) || ack.Message != "" {
		t.Fatalf("retry after eviction = %+v, %v; want the compact ACK", ack, err)
	}
	if _, err = send(s, st, "A", "early", "changed"); !errors.Is(err, ErrConflict) {
		t.Fatalf("changed text after eviction = %v; want ErrConflict", err)
	}
}

func TestEvictionClearsOwnedBytes(t *testing.T) {
	s := newStore(t, MinWindowBytes)
	st := dial(t, s)
	s.mu.Lock()
	c := s.calls[st.CallID]
	s.mu.Unlock()
	if _, err := s.Speak(st.CallID, "A", protocol.Message{Message: "scrub me", MessageID: "s"}); err != nil {
		t.Fatal(err)
	}
	c.mu.Lock()
	line := c.window[len(c.window)-1]
	c.mu.Unlock()
	fillPast(t, s, st.CallID, 4)
	for _, b := range line {
		if b != 0 {
			t.Fatalf("evicted event bytes not cleared: %q", line)
		}
	}
}

// TestReplayNeverReadsTheJournal: with the journal file gone, the retained
// window still serves reads and older cursors still expire.
func TestReplayNeverReadsTheJournal(t *testing.T) {
	requireDevelopmentTracing(t)
	dir := t.TempDir()
	s, err := New(Config{Directory: dir, BufferBytes: MinWindowBytes, MaxMessageBytes: 400})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	st := dial(t, s)
	fillPast(t, s, st.CallID, 3)
	if err := os.Remove(filepath.Join(dir, "call-"+st.CallID+".jsonl")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Events(context.Background(), st.CallID, "A", oldestOf(s, st.CallID)-1, 0); err != nil {
		t.Fatalf("retained read touched the journal: %v", err)
	}
	if _, err := s.Events(context.Background(), st.CallID, "A", 0, 0); !errors.Is(err, ErrCursorExpired) {
		t.Fatalf("expired read = %v; want ErrCursorExpired, never a journal scan", err)
	}
}

func TestLongPollWakesAcrossEviction(t *testing.T) {
	s := newStore(t, MinWindowBytes)
	st := dial(t, s)
	fillPast(t, s, st.CallID, 3)
	last, _ := s.Status(st.CallID, "A")
	got := make(chan protocol.Events, 1)
	go func() {
		out, _ := s.Events(context.Background(), st.CallID, "A", last.LastSequence, 2*time.Second)
		got <- out
	}()
	time.Sleep(20 * time.Millisecond)
	e, err := s.Speak(st.CallID, "A", protocol.Message{Message: strings.Repeat("v", 300), MessageID: "wake"})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case out := <-got:
		if len(out.Events) != 1 || out.Events[0].Sequence != e.Sequence {
			t.Fatalf("woken poll = %+v", out.Events)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("long poll did not wake")
	}
}

func TestWindowAndMessageLimitsAreGuardedAtStartup(t *testing.T) {
	for _, c := range []struct {
		window, message int
		ok              bool
	}{
		{0, 16 << 10, true}, // defaults: 25% of 64 KiB
		{0, 26214, true},    // exactly 40%
		{0, 26215, false},   // just over 40%
		{MaxWindowBytes, MaxWindowBytes * 4 / 10, true}, // largest window
		{MaxWindowBytes + 1, 1024, false},               // over the cap
		{MinWindowBytes - 1, 100, false},                // under the floor
	} {
		s, err := New(Config{Directory: t.TempDir(), BufferBytes: c.window, MaxMessageBytes: c.message})
		if (err == nil) != c.ok {
			t.Errorf("window %d, message %d: err = %v; want ok=%v", c.window, c.message, err, c.ok)
		}
		if s != nil {
			s.Close()
		}
	}
}

// TestMaximalUnescapedMessageKeepsRoomForPlainReply measures one case: a
// maximum-size message of <&> (not HTML-escaped) and a maximum-size plain
// reply both stay in the default window.
func TestMaximalUnescapedMessageKeepsRoomForPlainReply(t *testing.T) {
	size := DefaultWindowBytes * MaxMessagePercent / 100
	s, err := New(Config{Directory: t.TempDir(), MaxMessageBytes: size})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	st := dial(t, s)
	if _, err := s.Answer(st.CallID, "B"); err != nil {
		t.Fatal(err)
	}
	first, err := s.Speak(st.CallID, "A", protocol.Message{Message: strings.Repeat("<&>", size/3), MessageID: "q"})
	if err != nil {
		t.Fatalf("maximum message of <&> = %v; want accepted unescaped", err)
	}
	if _, err = s.Speak(st.CallID, "B", protocol.Message{Message: strings.Repeat("r", size), MessageID: "a"}); err != nil {
		t.Fatal(err)
	}
	if oldestOf(s, st.CallID) > first.Sequence {
		t.Fatal("a maximum-size plain reply evicted the message it answers")
	}
}

// TestStoredSizeIsTheMeasure: a message counts as stored, escapes included,
// and the rejection reports that size and the limit.
func TestStoredSizeIsTheMeasure(t *testing.T) {
	s, err := New(Config{Directory: t.TempDir(), MaxMessageBytes: 100})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	st := dial(t, s)
	for _, c := range []struct {
		text string
		size int
	}{
		{strings.Repeat("a", 101), 101},
		{strings.Repeat("\\", 51), 102}, // each backslash is stored as two bytes
		{strings.Repeat("\"", 51), 102},
		{strings.Repeat("\x01", 17), 102}, // control characters as \u0001
	} {
		var large *TooLarge
		if _, err := s.Speak(st.CallID, "A", protocol.Message{Message: c.text, MessageID: "m"}); !errors.As(err, &large) || large.Size != c.size || large.Limit != 100 {
			t.Fatalf("%q = %v; want TooLarge{%d, 100}", c.text[:2], err, c.size)
		}
	}
	if _, err := s.Speak(st.CallID, "A", protocol.Message{Message: strings.Repeat("\\", 50), MessageID: "fits"}); err != nil {
		t.Fatalf("message stored at exactly the limit = %v", err)
	}
}

// TestMaximalMessageAndReplyBothStay: with stored size measured, a maximal
// escape-heavy message and a maximal reply both stay in windows of 32 KiB
// or more, even with the longest escaped message IDs.
func TestMaximalMessageAndReplyBothStay(t *testing.T) {
	for _, window := range []int{32 << 10, DefaultWindowBytes, MaxWindowBytes} {
		limit := window * MaxMessagePercent / 100
		s, err := New(Config{Directory: t.TempDir(), BufferBytes: window, MaxMessageBytes: limit})
		if err != nil {
			t.Fatal(err)
		}
		st, err := s.Create("A", protocol.Dial{DestinationVN: "B", RunID: strings.Repeat("\x01", 128)})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.Answer(st.CallID, "B"); err != nil {
			t.Fatal(err)
		}
		text := strings.Repeat("\\", limit/2)
		first, err := s.Speak(st.CallID, "A", protocol.Message{Message: text, MessageID: strings.Repeat("\x01", 128)})
		if err != nil {
			t.Fatal(err)
		}
		if _, err = s.Speak(st.CallID, "B", protocol.Message{Message: text, MessageID: strings.Repeat("\x02", 128)}); err != nil {
			t.Fatal(err)
		}
		if oldestOf(s, st.CallID) > first.Sequence {
			t.Fatalf("window %d: a maximal reply evicted the maximal message it answers", window)
		}
		s.Close()
	}
}
