package cdr

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeStore records appends; it can be made unavailable, slow, or blocked.
type fakeStore struct {
	mu       sync.Mutex
	records  []Record
	down     bool
	conflict bool
	gate     chan struct{} // when set, every Append waits on it
}

func (f *fakeStore) Append(ctx context.Context, r Record) error {
	if f.gate != nil {
		<-f.gate
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	switch {
	case f.down:
		return ErrUnavailable
	case f.conflict:
		return ErrConflict
	}
	f.records = append(f.records, r)
	return nil
}
func (f *fakeStore) CallRecords(context.Context, string) ([]Record, error) { return nil, nil }
func (f *fakeStore) Unterminated(context.Context, string, string, int) ([]string, error) {
	return nil, nil
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}
func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func record(n int) Record {
	r := sample()
	r.CallID = strings.Repeat("0", 31) + string("0123456789abcdef"[n%16])
	r.ID = RecordID(r.CallID, r.Type)
	r.Caller, r.Outcome = "secret-caller-vn", "hangup"
	return r
}

func TestWriterPersistsInTheBackground(t *testing.T) {
	store := &fakeStore{}
	w := NewWriter(store, WriterConfig{})
	for n := range 10 {
		if !w.Submit(record(n)) {
			t.Fatal("submit refused with room")
		}
	}
	if err := w.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if st := w.Stats(); st.Written != 10 || st.Dropped != 0 || st.Depth != 0 || st.Bytes != 0 {
		t.Fatalf("stats %+v", st)
	}
}

func TestAFullQueueDropsWithoutWaiting(t *testing.T) {
	gate := make(chan struct{})
	log := &syncBuffer{}
	w := NewWriter(&fakeStore{gate: gate}, WriterConfig{MaxRecords: 2, Log: log})
	accepted := 0
	start := time.Now()
	for n := range 10 {
		if w.Submit(record(n)) {
			accepted++
		}
	}
	if time.Since(start) > time.Second {
		t.Fatal("submit waited on a blocked store")
	}
	// One record may be in flight plus two queued.
	if accepted > 3 || w.Stats().Dropped != int64(10-accepted) {
		t.Fatalf("accepted %d, stats %+v", accepted, w.Stats())
	}
	close(gate)
	w.Close(context.Background())
	lines := strings.Split(strings.TrimSpace(log.String()), "\n")
	if len(lines) != 10-accepted {
		t.Fatalf("%d log lines for %d drops", len(lines), 10-accepted)
	}
	var entry map[string]string
	if json.Unmarshal([]byte(lines[0]), &entry) != nil || entry["event"] != "cdr_dropped" || entry["category"] != "queue_full" || entry["recordId"] == "" {
		t.Fatalf("log line %q", lines[0])
	}
	// The operational log names the record, never its facts.
	if strings.Contains(log.String(), "secret-caller-vn") || strings.Contains(log.String(), "hangup") {
		t.Fatalf("log leaked record facts: %s", log.String())
	}
}

func TestTheByteBoundAlsoDrops(t *testing.T) {
	gate := make(chan struct{})
	w := NewWriter(&fakeStore{gate: gate}, WriterConfig{MaxRecords: 100, MaxBytes: 3 * size(record(0))})
	big := record(1)
	big.Connections = make([]Connection, MaxConnections)
	for i := range big.Connections {
		big.Connections[i].VN = "participant"
	}
	if w.Submit(big) {
		t.Fatal("a record larger than the byte bound was queued")
	}
	close(gate)
	w.Close(context.Background())
	if w.Stats().Dropped != 1 {
		t.Fatalf("stats %+v", w.Stats())
	}
}

func TestAnOutageIsRetriedBoundedlyThenReported(t *testing.T) {
	store := &fakeStore{down: true}
	log := &syncBuffer{}
	w := NewWriter(store, WriterConfig{Attempts: 3, Backoff: time.Millisecond, Log: log})
	w.Submit(record(1))
	w.Close(context.Background())
	st := w.Stats()
	if st.Failed != 1 || st.Retried != 2 || st.Written != 0 {
		t.Fatalf("stats %+v", st)
	}
	if !strings.Contains(log.String(), `"category":"unavailable"`) {
		t.Fatalf("log %s", log.String())
	}
}

func TestAConflictIsNotRetried(t *testing.T) {
	w := NewWriter(&fakeStore{conflict: true}, WriterConfig{Backoff: time.Hour})
	w.Submit(record(1))
	w.Close(context.Background())
	if st := w.Stats(); st.Failed != 1 || st.Retried != 0 {
		t.Fatalf("stats %+v", st)
	}
}

func TestSubmitAfterCloseDrops(t *testing.T) {
	w := NewWriter(&fakeStore{}, WriterConfig{})
	w.Close(context.Background())
	if w.Submit(record(1)) || w.Stats().Dropped != 1 {
		t.Fatalf("stats %+v", w.Stats())
	}
}

func TestCloseIsBoundedByItsContext(t *testing.T) {
	gate := make(chan struct{})
	w := NewWriter(&fakeStore{gate: gate}, WriterConfig{})
	w.Submit(record(1))
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if err := w.Close(ctx); err == nil {
		t.Fatal("close waited past its deadline on a blocked store")
	}
	close(gate)
}

// blockedLog never returns until its gate is closed.
type blockedLog struct{ gate chan struct{} }

func (b blockedLog) Write(p []byte) (int, error) { <-b.gate; return len(p), nil }

func TestABlockedLogNeverDelaysSubmission(t *testing.T) {
	storeGate, logGate := make(chan struct{}), make(chan struct{})
	w := NewWriter(&fakeStore{gate: storeGate}, WriterConfig{MaxRecords: 1, MaxDiagnostics: 2, Log: blockedLog{logGate}})
	defer func() { close(logGate); close(storeGate); w.Close(context.Background()) }()
	start := time.Now()
	for n := range 50 {
		w.Submit(record(n)) // most are dropped; each drop wants a log line
	}
	if time.Since(start) > 100*time.Millisecond {
		t.Fatal("submission waited on the operational log")
	}
	st := w.Stats()
	if st.Dropped < 40 || st.DiagnosticsLost == 0 {
		t.Fatalf("stats %+v; want drops and lost diagnostics counted", st)
	}
}

func TestCloseIsBoundedEvenWhenTheLogBlocks(t *testing.T) {
	logGate := make(chan struct{})
	defer close(logGate)
	w := NewWriter(&fakeStore{conflict: true}, WriterConfig{Log: blockedLog{logGate}})
	w.Submit(record(1)) // fails, and its log line blocks
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if err := w.Close(ctx); err == nil {
		t.Fatal("close claimed a flush the blocked log never took")
	}
}

func TestAMalformedRecordIsRefusedAtSubmission(t *testing.T) {
	w := NewWriter(&fakeStore{}, WriterConfig{})
	bad := record(1)
	bad.Owner = ""
	if w.Submit(bad) {
		t.Fatal("queued a malformed record")
	}
	w.Close(context.Background())
	if st := w.Stats(); st.Failed != 1 || st.Queued != 0 {
		t.Fatalf("stats %+v", st)
	}
}

func TestSizeCountsVariableMetadata(t *testing.T) {
	small, long := record(1), record(1)
	long.Caller = strings.Repeat("v", 128)
	long.Connections = []Connection{{VN: strings.Repeat("v", 128), ConnectionID: strings.Repeat("c", 64), Reason: strings.Repeat("r", 64)}}
	if size(long)-size(small) < 128+128+64+64 {
		t.Fatalf("size %d vs %d ignores variable fields", size(long), size(small))
	}
}

type failingLog struct{}

func (failingLog) Write(p []byte) (int, error) { return 0, io.ErrClosedPipe }

func TestAFailingLogIsCounted(t *testing.T) {
	w := NewWriter(&fakeStore{conflict: true}, WriterConfig{Log: failingLog{}})
	w.Submit(record(1))
	w.Close(context.Background())
	if st := w.Stats(); st.Failed != 1 || st.DiagnosticsLost != 1 {
		t.Fatalf("stats %+v", st)
	}
}
