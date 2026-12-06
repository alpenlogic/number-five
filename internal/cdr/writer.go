package cdr

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"sync"
	"sync/atomic"
	"time"
)

// Writer persists records in the background so that accounting never
// delays, refuses or prolongs a call. Its queue is bounded in records and in
// bytes; when full, or when the store keeps failing past a bounded retry, a
// record is dropped, counted and reported to an independent operational
// log. A crash loses whatever is queued: accounting is best effort.
//
// Submit does no I/O and never waits: callers may hold a call's lock. The
// operational log has its own bounded queue and goroutine, so a slow or
// blocked log loses diagnostic lines, counted, rather than stalling calls.
type Writer struct {
	store  Store
	cfg    WriterConfig
	queue  chan queued
	bytes  atomic.Int64
	stats  struct{ queued, written, retried, dropped, failed, diagnosticsLost atomic.Int64 }
	mu     sync.Mutex // guards closed and the close of queue
	closed bool
	done   chan struct{}

	diagnostics      chan []byte
	diagMu           sync.Mutex // guards diagClosed and the close of diagnostics
	diagClosed       bool
	diagnosticsDone  chan struct{}
	closeDiagnostics sync.Once
}

type queued struct {
	record Record
	size   int64
}

type WriterConfig struct {
	MaxRecords int           // queued records; default 4096
	MaxBytes   int64         // estimated queued bytes; default 4 MiB
	Attempts   int           // tries per record while the store is unavailable; default 4
	Backoff    time.Duration // first retry delay, doubling; default 100ms
	Timeout    time.Duration // per attempt; default 8s
	// Log receives one metadata-only JSON line per dropped or failed record,
	// never the record's facts beyond its identity. It must not be the CDR
	// store itself.
	Log io.Writer
	// MaxDiagnostics bounds log lines waiting for Log; default 256.
	MaxDiagnostics int
}

// Stats are the writer's accounting-health counters. Queued counts every
// accepted record; Depth and Bytes are what is waiting now.
type Stats struct {
	Queued, Written, Retried, Dropped, Failed int64
	// DiagnosticsLost counts log lines dropped because Log fell behind or
	// failed to take them.
	DiagnosticsLost int64
	Depth           int
	Bytes           int64
}

func NewWriter(store Store, cfg WriterConfig) *Writer {
	if cfg.MaxRecords <= 0 {
		cfg.MaxRecords = 4096
	}
	if cfg.MaxBytes <= 0 {
		cfg.MaxBytes = 4 << 20
	}
	if cfg.Attempts <= 0 {
		cfg.Attempts = 4
	}
	if cfg.Backoff <= 0 {
		cfg.Backoff = 100 * time.Millisecond
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = 8 * time.Second
	}
	if cfg.Log == nil {
		cfg.Log = io.Discard
	}
	if cfg.MaxDiagnostics <= 0 {
		cfg.MaxDiagnostics = 256
	}
	w := &Writer{store: store, cfg: cfg, queue: make(chan queued, cfg.MaxRecords), done: make(chan struct{}),
		diagnostics: make(chan []byte, cfg.MaxDiagnostics), diagnosticsDone: make(chan struct{})}
	go w.run()
	go w.log()
	return w
}

// size conservatively estimates a record's queued memory, counting its
// variable metadata as well as a fixed overhead.
func size(r Record) int64 {
	n := 384 + len(r.ID) + len(r.CallID) + len(r.SwitchID) + len(r.Owner) + len(r.Caller) + len(r.Callee) + len(r.Outcome)
	for _, c := range r.Connections {
		n += 128 + len(c.VN) + len(c.ConnectionID) + len(c.BridgedBy) + len(c.Reason)
	}
	return int64(n)
}

// Submit queues r without waiting. It reports false when the record was
// refused as malformed or dropped because the queue is full or the writer
// has closed.
func (w *Writer) Submit(r Record) bool {
	if r.Validate() != nil {
		w.stats.failed.Add(1)
		w.report("cdr_write_failed", r, "invalid")
		return false
	}
	n := size(r)
	w.mu.Lock()
	category := ""
	switch {
	case w.closed:
		category = "shutdown"
	case w.bytes.Load()+n > w.cfg.MaxBytes:
		category = "queue_full"
	default:
		select {
		case w.queue <- queued{r, n}:
			w.bytes.Add(n)
			w.stats.queued.Add(1)
		default:
			category = "queue_full"
		}
	}
	w.mu.Unlock()
	if category == "" {
		return true
	}
	w.stats.dropped.Add(1)
	w.report("cdr_dropped", r, category)
	return false
}

func (w *Writer) run() {
	defer close(w.done)
	for q := range w.queue {
		w.write(q.record)
		w.bytes.Add(-q.size)
	}
}

func (w *Writer) write(r Record) {
	delay := w.cfg.Backoff
	for attempt := 1; ; attempt++ {
		ctx, cancel := context.WithTimeout(context.Background(), w.cfg.Timeout)
		err := w.store.Append(ctx, r)
		cancel()
		switch {
		case err == nil:
			w.stats.written.Add(1)
			return
		case errors.Is(err, ErrConflict):
			w.fail(r, "conflict")
			return
		case errors.Is(err, ErrInvalid):
			w.fail(r, "invalid")
			return
		case attempt >= w.cfg.Attempts:
			w.fail(r, "unavailable")
			return
		}
		w.stats.retried.Add(1)
		time.Sleep(delay)
		delay *= 2
	}
}

func (w *Writer) fail(r Record, category string) {
	w.stats.failed.Add(1)
	w.report("cdr_write_failed", r, category)
}

// report queues one metadata-only log line, or counts it lost.
func (w *Writer) report(event string, r Record, category string) {
	line, _ := json.Marshal(struct {
		Event    string `json:"event"`
		RecordID string `json:"recordId"`
		CallID   string `json:"callId"`
		Owner    string `json:"owner"`
		Type     Type   `json:"recordType"`
		Category string `json:"category"`
		At       string `json:"at"`
	}{event, r.ID, r.CallID, r.Owner, r.Type, category, time.Now().UTC().Format(time.RFC3339Nano)})
	w.diagMu.Lock()
	defer w.diagMu.Unlock()
	if w.diagClosed {
		w.stats.diagnosticsLost.Add(1)
		return
	}
	select {
	case w.diagnostics <- append(line, '\n'):
	default:
		w.stats.diagnosticsLost.Add(1)
	}
}

func (w *Writer) log() {
	defer close(w.diagnosticsDone)
	for line := range w.diagnostics {
		// A failing log is visible in Stats, never retried or blocking.
		if n, err := w.cfg.Log.Write(line); err != nil || n != len(line) {
			w.stats.diagnosticsLost.Add(1)
		}
	}
}

func (w *Writer) Stats() Stats {
	return Stats{Queued: w.stats.queued.Load(), Written: w.stats.written.Load(), Retried: w.stats.retried.Load(),
		Dropped: w.stats.dropped.Load(), Failed: w.stats.failed.Load(), DiagnosticsLost: w.stats.diagnosticsLost.Load(),
		Depth: len(w.queue), Bytes: w.bytes.Load()}
}

// Close stops accepting records, writes what is queued and flushes the log
// lines, until ctx ends; anything still queued then is lost with the
// process, as after a crash. A blocked store or log cannot hold it past ctx.
func (w *Writer) Close(ctx context.Context) error {
	w.mu.Lock()
	if !w.closed {
		w.closed = true
		close(w.queue)
	}
	w.mu.Unlock()
	select {
	case <-w.done:
	case <-ctx.Done():
		return ctx.Err()
	}
	w.closeDiagnostics.Do(func() {
		w.diagMu.Lock()
		w.diagClosed = true
		close(w.diagnostics)
		w.diagMu.Unlock()
	})
	select {
	case <-w.diagnosticsDone:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
