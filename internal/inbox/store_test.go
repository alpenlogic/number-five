package inbox

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/alpenlogic/number-five/internal/calls"
	"github.com/alpenlogic/number-five/internal/protocol"
)

func create(t *testing.T) *Store {
	t.Helper()
	s, err := New(Config{Directory: t.TempDir(), MaxMessageBytes: 4096})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}
func TestConcurrentDeliveryIsolationCursorsAndDurability(t *testing.T) {
	s := create(t)
	const count = 40
	var wg sync.WaitGroup
	for i := 0; i < count; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			source, to := "A", "B"
			if i%2 == 1 {
				source, to = "B", "A"
			}
			_, err := s.Post(source, protocol.ContactRequest{DestinationVN: to, MessageID: fmt.Sprint(i), Message: fmt.Sprintf("Please contact %s, note %d", source, i)})
			if err != nil {
				t.Error(err)
			}
		}(i)
	}
	wg.Wait()
	seen := map[uint64]bool{}
	for _, vn := range []string{"A", "B"} {
		batch, err := s.List(vn, 0)
		if err != nil || len(batch.Messages) != count/2 {
			t.Fatalf("inbox %s: %+v %v", vn, batch, err)
		}
		var after uint64
		for _, m := range batch.Messages {
			if m.DestinationVN != vn || m.Sequence <= after || m.ReceivedAt.IsZero() || m.CommittedAt.IsZero() {
				t.Fatal("invalid delivery")
			}
			seen[m.Sequence] = true
			after = m.Sequence
		}
		again, err := s.List(vn, 0)
		if err != nil || len(again.Messages) != len(batch.Messages) {
			t.Fatal("server advanced reader cursor")
		}
		empty, err := s.List(vn, after)
		if err != nil || len(empty.Messages) != 0 {
			t.Fatal("processed messages replayed with advanced cursor")
		}
	}
	if len(seen) != count {
		t.Fatal("sequence duplicated")
	}
	for n := uint64(1); n <= count; n++ {
		if !seen[n] {
			t.Fatal("missing sequence", n)
		}
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	recovered, err := New(s.cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer recovered.Close()
	batch, err := recovered.List("A", 0)
	if err != nil || len(batch.Messages) != count/2 {
		t.Fatal("lost persistent notes", err)
	}
}
func TestIdempotencyAndValidation(t *testing.T) {
	s := create(t)
	request := protocol.ContactRequest{DestinationVN: "B", MessageID: "retry", Message: "Please call A"}
	first, err := s.Post("A", request)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		again, err := s.Post("A", request)
		if err != nil || again.Sequence != first.Sequence {
			t.Fatal("duplicate note", err)
		}
	}
	request.Message = "different"
	if _, err = s.Post("A", request); !errors.Is(err, calls.ErrConflict) {
		t.Fatal("key reuse did not conflict")
	}
	for _, r := range []protocol.ContactRequest{{DestinationVN: "A", MessageID: "self", Message: "x"}, {DestinationVN: "B", Message: "x"}, {DestinationVN: "B", MessageID: "empty", Message: " "}, {DestinationVN: "B", MessageID: "large", Message: strings.Repeat("x", 4097)}} {
		if _, err = s.Post("A", r); !errors.Is(err, calls.ErrInvalid) {
			t.Fatal("invalid note accepted", err)
		}
	}
	if _, err = s.List("B", 999); !errors.Is(err, calls.ErrInvalid) {
		t.Fatal("future cursor accepted")
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err = s.List("B", 0); !errors.Is(err, calls.ErrUnavailable) {
		t.Fatal("closed inbox available")
	}
}
func TestPaginationAndCorruptTail(t *testing.T) {
	s := create(t)
	for i := 0; i < 140; i++ {
		if _, err := s.Post("A", protocol.ContactRequest{DestinationVN: "B", MessageID: fmt.Sprint(i), Message: "call me"}); err != nil {
			t.Fatal(err)
		}
	}
	first, err := s.List("B", 0)
	if err != nil || len(first.Messages) != 128 {
		t.Fatal("first page", err)
	}
	last, err := s.List("B", 128)
	if err != nil || len(last.Messages) != 12 {
		t.Fatal("second page", err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(filepath.Join(s.cfg.Directory, "contact-inbox.jsonl"), os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString(`{"sequence":141`)
	_ = f.Close()
	if recovered, err := New(s.cfg); err == nil {
		_ = recovered.Close()
		t.Fatal("corrupt inbox silently accepted")
	}
}
func TestFailedAppendDoesNotAcknowledge(t *testing.T) {
	s := create(t)
	_ = s.file.Close()
	if _, err := s.Post("A", protocol.ContactRequest{DestinationVN: "B", MessageID: "fail", Message: "call"}); !errors.Is(err, calls.ErrUnavailable) {
		t.Fatal("failed write acknowledged")
	}
	if s.sequence != 0 {
		t.Fatal("failed write advanced sequence")
	}
}
func TestEscapedLargeContactRecovery(t *testing.T) {
	s, err := New(Config{Directory: t.TempDir(), MaxMessageBytes: 1 << 20})
	if err != nil {
		t.Fatal(err)
	}
	text := strings.Repeat("\x00", 400000)
	if _, err = s.Post("A", protocol.ContactRequest{DestinationVN: "B", MessageID: "escaped", Message: text}); err != nil {
		t.Fatal(err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	recovered, err := New(s.cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer recovered.Close()
	batch, err := recovered.List("B", 0)
	if err != nil || len(batch.Messages) != 1 || batch.Messages[0].Message != text {
		t.Fatal("large contact lost", err)
	}
	b, _ := json.Marshal(batch.Messages[0])
	if !strings.Contains(string(b), `"type":"CONTACT_MESSAGE"`) {
		t.Fatal("missing contact type")
	}
}

func TestAFailedWriteIsUncertainAndSoIsEveryRetry(t *testing.T) {
	dir := t.TempDir()
	s, err := New(Config{Directory: dir, MaxMessageBytes: 4096})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	note := protocol.ContactRequest{DestinationVN: "b", MessageID: "n1", Message: "hello"}
	// Writes now fail for real: the file is read-only underneath the store.
	ro, err := os.Open(filepath.Join(dir, "contact-inbox.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	s.file.Close()
	s.file = ro
	s.mu.Unlock()
	for _, attempt := range []string{"first", "retry"} {
		if _, err := s.Post("a", note); !errors.Is(err, calls.ErrWriteUncertain) || !errors.Is(err, calls.ErrUnavailable) {
			t.Fatalf("%s: %v", attempt, err)
		}
	}
}
