package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alpenlogic/number-five/internal/onboarding"
	"github.com/alpenlogic/number-five/internal/protocol"
	"github.com/alpenlogic/number-five/internal/ring"
)

const tone = `{"at":"2026-11-08T00:00:00Z"}`

// counted records each read's wait and serves notes added so far.
type counted struct {
	mu    sync.Mutex
	waits []time.Duration
	notes []protocol.ContactMessage
}

func (c *counted) Pending(_ context.Context, wait time.Duration) (onboarding.Pending, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.waits = append(c.waits, wait)
	return onboarding.Pending{Notes: append([]protocol.ContactMessage(nil), c.notes...)}, nil
}

func (c *counted) reads() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.waits)
}

// pipeLine opens one connection per call and hands the test its writer.
func pipeLine() (func(context.Context) (io.ReadCloser, error), chan *io.PipeWriter) {
	writers := make(chan *io.PipeWriter, 4)
	return func(ctx context.Context) (io.ReadCloser, error) {
		r, w := io.Pipe()
		go func() { <-ctx.Done(); w.CloseWithError(ctx.Err()) }()
		writers <- w
		return r, nil
	}, writers
}

type syncBuf struct {
	mu sync.Mutex
	b  strings.Builder
}

func (s *syncBuf) Write(p []byte) (int, error) { s.mu.Lock(); defer s.mu.Unlock(); return s.b.Write(p) }
func (s *syncBuf) String() string              { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }

func TestStreamReadsOnHintsNotOnDialTones(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	open, writers := pipeLine()
	rcv := &ring.Receiver{Open: open, MinBackoff: time.Millisecond, MaxBackoff: time.Millisecond}
	src := &counted{}
	var out syncBuf
	cfg := waitConfig{every: time.Millisecond, retry: time.Millisecond, trusted: map[string]bool{peer: true},
		save: func(onboarding.WaitPositions) error { return nil }, next: follow(ctx, rcv, nil, time.Hour, time.Hour, &out)}
	codes := make(chan int, 1)
	go func() { codes <- wait(ctx, src, onboarding.WaitPositions{}, cfg, &out) }()
	w := <-writers
	fmt.Fprintf(w, "id: 1\nevent: dialtone\ndata: %s\n\n", tone)
	waitFor(t, func() bool { return src.reads() == 1 }) // the connect's full read
	for id := 2; id < 5; id++ {
		fmt.Fprintf(w, "id: %d\nevent: dialtone\ndata: %s\n\n", id, tone)
	}
	time.Sleep(200 * time.Millisecond)
	if src.reads() != 1 {
		t.Fatalf("dial tones caused %d reads", src.reads()-1)
	}
	src.mu.Lock()
	src.notes = []protocol.ContactMessage{{Sequence: 1, SourceVN: peer, Message: "hello"}}
	src.mu.Unlock()
	fmt.Fprint(w, "id: 5\nevent: note\ndata: {\"sequence\":1}\n\n")
	if code := <-codes; code != 0 || !strings.Contains(out.String(), "NOTE #1") {
		t.Fatalf("exit %d: %s", code, out.String())
	}
	for _, d := range src.waits {
		if d != 0 {
			t.Fatalf("stream mode long-polled: waits %v", src.waits)
		}
	}
}

func TestStreamExitsWhenTheGuardFailsWhileIdle(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	open, writers := pipeLine()
	var mu sync.Mutex
	revoked := false
	guard := func() error {
		mu.Lock()
		defer mu.Unlock()
		if revoked {
			return errors.New("released")
		}
		return nil
	}
	rcv := &ring.Receiver{Open: open, MinBackoff: time.Millisecond, MaxBackoff: time.Millisecond}
	var out syncBuf
	next := follow(ctx, rcv, guard, 20*time.Millisecond, time.Hour, &out)
	w := <-writers
	fmt.Fprintf(w, "id: 1\nevent: dialtone\ndata: %s\n\n", tone)
	if _, code := next(ctx, false); code != -1 {
		t.Fatalf("first tone: code %d", code)
	}
	mu.Lock()
	revoked = true
	mu.Unlock()
	if _, code := next(ctx, false); code != exitRevoked || !strings.Contains(out.String(), "no longer holds the number") {
		t.Fatalf("code %d: %s", code, out.String())
	}
}

func TestStreamGivesUpWhenContactStaysUnconfirmed(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	rcv := &ring.Receiver{MinBackoff: time.Millisecond, MaxBackoff: time.Millisecond,
		Open: func(context.Context) (io.ReadCloser, error) { return nil, errors.New("connection failed") }}
	var out syncBuf
	next := follow(ctx, rcv, nil, 10*time.Millisecond, 100*time.Millisecond, &out)
	if _, code := next(ctx, false); code != exitUnreachable || !strings.Contains(out.String(), "contact with the switch unconfirmed since") {
		t.Fatalf("code %d: %s", code, out.String())
	}
}

func TestStreamRetriesAFailedReadWithoutAHint(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	open, _ := pipeLine()
	next := follow(ctx, &ring.Receiver{Open: open}, nil, time.Hour, time.Hour, io.Discard)
	if d, code := next(ctx, true); d != 0 || code != -1 {
		t.Fatalf("retry after a failed read: %v %d", d, code)
	}
}

func waitFor(t *testing.T, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatal("timed out")
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestTransportChoiceNeverTreatsAFailureAsAbsence(t *testing.T) {
	for _, c := range []struct {
		name, mode, events string
		code               int
		polls              bool
	}{
		{"stream-absent", "stream", "", 1, false},
		{"stream-incomplete", "stream", `,"events":{"dialToneMs":30000,"complete":false}`, 1, false},
		{"auto-incomplete", "auto", `,"events":{"dialToneMs":30000,"complete":false}`, -1, true},
		{"auto-absent-after-a-failed-discovery", "auto", "", -1, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			failures := 0
			if strings.Contains(c.name, "failed") {
				failures = 2
			}
			discoveries := 0
			client := &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
				w := httptest.NewRecorder()
				switch r.URL.Path {
				case "/healthz":
					discoveries++
					if discoveries <= failures {
						w.WriteHeader(503)
					}
				case "/service":
					io.WriteString(w, `{"protocolVersion":3,"switchId":"d7q2m9x4d1f8a","authentication":"bearer"`+c.events+`}`)
				default:
					t.Errorf("unexpected %s", r.URL.Path)
					w.WriteHeader(404)
				}
				return w.Result(), nil
			})}
			// A waiter opens a directory its MCP server has already bound.
			cfg := onboarding.Config{StateDir: t.TempDir(), SwitchURL: "http://127.0.0.1:18087", Client: client}
			owner, err := onboarding.Open(cfg)
			if err != nil {
				t.Fatal(err)
			}
			owner.Close()
			if err := os.WriteFile(filepath.Join(cfg.StateDir, "identity.json"), []byte(`{"vn":"d7q2m9x4d1f8a:00000000-0000-4000-8000-000000000004","credential":"wait-test-credential"}`), 0600); err != nil {
				t.Fatal(err)
			}
			e, err := onboarding.OpenWaiter(cfg)
			if err != nil {
				t.Fatal(err)
			}
			defer e.Close()
			var out strings.Builder
			wc := waitConfig{retry: time.Millisecond}
			code := useStream(context.Background(), e, c.mode, &wc, &out)
			if code != c.code || (code == -1 && wc.next == nil) != c.polls || discoveries != failures+1 {
				t.Fatalf("code %d, polls %v, %d discoveries: %s", code, wc.next == nil, discoveries, out.String())
			}
			if c.code == 1 && !strings.Contains(out.String(), "does not poll") {
				t.Fatalf("no explanation: %q", out.String())
			}
		})
	}
}
