package main

import (
	"context"
	"errors"
	"flag"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alpenlogic/number-five/internal/onboarding"
)

func TestCodexGuardRecheckedAfterHintBeforeFetch(t *testing.T) {
	revoked := false
	src := &counted{}
	cfg := waitConfig{every: time.Millisecond, retry: time.Millisecond,
		guard: func() error {
			if revoked {
				return errors.New("released")
			}
			return nil
		},
		next: func(context.Context, bool) (time.Duration, int) { revoked = true; return 0, -1 },
	}
	code := wait(context.Background(), src, onboarding.WaitPositions{}, cfg, io.Discard)
	if code != exitRevoked || src.reads() != 0 {
		t.Fatalf("exit %d with %d state fetches after assignment was revoked while awaiting a hint", code, src.reads())
	}
}

func TestCodexTimeoutIncludesDiscovery(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/healthz":
			select {
			case <-r.Context().Done():
				return
			case <-time.After(200 * time.Millisecond):
			}
		case "/service":
			io.WriteString(w, `{"protocolVersion":3,"switchId":"d7q2m9x4d1f8a","authentication":"bearer"}`)
		default:
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	dir := t.TempDir()
	owner, err := onboarding.Open(onboarding.Config{StateDir: dir, SwitchURL: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	owner.Close()
	if err := os.WriteFile(filepath.Join(dir, "identity.json"), []byte(`{"vn":"d7q2m9x4d1f8a:00000000-0000-4000-8000-000000000004","credential":"review-fixture-only"}`), 0600); err != nil {
		t.Fatal(err)
	}
	oldFlags, oldArgs := flag.CommandLine, os.Args
	t.Cleanup(func() { flag.CommandLine, os.Args = oldFlags, oldArgs })
	flag.CommandLine = flag.NewFlagSet("review-wait", flag.ContinueOnError)
	os.Args = []string{"5xb-wait", "-state-dir", dir, "-switch-url", srv.URL, "-timeout", "30ms", "-ring-transport", "stream"}
	started := time.Now()
	code := run()
	if elapsed := time.Since(started); code != exitTimeout || elapsed >= 150*time.Millisecond {
		t.Fatalf("30ms timeout returned code %d after %v; discovery must share the overall deadline", code, elapsed)
	}
}

func TestCodexAutoFallbackReportsPolling(t *testing.T) {
	client := &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		w := httptest.NewRecorder()
		if r.URL.Path == "/service" {
			io.WriteString(w, `{"protocolVersion":3,"switchId":"d7q2m9x4d1f8a","authentication":"bearer"}`)
		}
		return w.Result(), nil
	})}
	cfg := onboarding.Config{StateDir: t.TempDir(), SwitchURL: "http://127.0.0.1:18087", Client: client}
	owner, err := onboarding.Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	owner.Close()
	if err := os.WriteFile(filepath.Join(cfg.StateDir, "identity.json"), []byte(`{"vn":"d7q2m9x4d1f8a:00000000-0000-4000-8000-000000000004","credential":"review-fixture-only"}`), 0600); err != nil {
		t.Fatal(err)
	}
	e, err := onboarding.OpenWaiter(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	var out strings.Builder
	wc := waitConfig{retry: time.Millisecond}
	code := useStream(context.Background(), e, "auto", &wc, &out)
	if code != -1 || wc.next != nil || !strings.Contains(out.String(), "poll") {
		t.Fatalf("auto fallback must visibly explain polling; code %d, output %q", code, out.String())
	}
}
