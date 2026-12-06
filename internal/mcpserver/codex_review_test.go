package mcpserver

import (
	"context"
	"errors"
	"github.com/alpenlogic/number-five/internal/onboarding"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestCodexRevokedRingerMustNotPoll(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	calls := 0
	client := &http.Client{Transport: testTransport(func(req *http.Request) (*http.Response, error) {
		calls++
		cancel()
		w := httptest.NewRecorder()
		io.WriteString(w, `[]`)
		return w.Result(), nil
	})}
	dir := t.TempDir()
	e, err := onboarding.Open(onboarding.Config{StateDir: dir, SwitchURL: "http://127.0.0.1:9", Client: client})
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	os.WriteFile(filepath.Join(dir, "identity.json"), []byte(`{"vn":"d7q2m9x4d1f8a:00000000-0000-4000-8000-000000000001","credential":"synthetic-only"}`), 0600)
	r := NewRinger(nil)
	r.Guard = func() error { return errors.New("revoked") }
	close(r.ready)
	_ = RunRinger(ctx, e, r, nil)
	if calls != 0 {
		t.Fatalf("revoked ringer made %d switch requests before checking guard", calls)
	}
}
