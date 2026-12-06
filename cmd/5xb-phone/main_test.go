package main

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const vn = "d7q2m9x4d1f8a:00000000-0000-4000-8000-000000000001"

func state(t *testing.T, origin string) string {
	t.Helper()
	// Short: a Unix socket path is limited to about 100 bytes.
	dir, err := os.MkdirTemp("/tmp", "vsp")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	for name, body := range map[string]string{
		"identity.json": `{"vn":"` + vn + `","credential":"secret-credential"}`,
		"service.json":  `{"serviceURL":"` + origin + `"}`,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestServeOverTheSocket(t *testing.T) {
	sw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/inbox" {
			w.WriteHeader(404)
			return
		}
		io.WriteString(w, `{"messages":[]}`)
	}))
	defer sw.Close()
	dir := state(t, sw.URL)
	file := filepath.Join(dir, "client.token")
	var out bytes.Buffer
	if err := run(t.Context(), []string{"client", "add", "-state-dir", dir, "-name", "desk", "-token-file", file}, &out, io.Discard); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	token := strings.TrimSpace(string(raw))
	if st, _ := os.Stat(file); st.Mode().Perm() != 0600 || strings.Contains(out.String(), token) {
		t.Fatal("the token is not private")
	}
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		done <- run(ctx, []string{"serve", "-state-dir", dir, "-switch-url", sw.URL}, io.Discard, io.Discard)
	}()
	socket := filepath.Join(dir, "api.sock")
	client := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", socket)
	}}}
	get := func(path string) (*http.Response, error) {
		r, _ := http.NewRequest("GET", "http://phone"+path, nil)
		r.Header.Set("Authorization", "Bearer "+token)
		return client.Do(r)
	}
	var res *http.Response
	for range 200 {
		if res, err = get("/v1/status"); err == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err != nil || res.StatusCode != 200 {
		t.Fatalf("status: %v %v", res, err)
	}
	body, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if !strings.Contains(string(body), vn) || strings.Contains(string(body), "secret-credential") {
		t.Fatalf("status: %s", body)
	}
	// An open event stream does not hold up stopping.
	if res, err = get("/v1/events"); err != nil || res.StatusCode != 200 {
		t.Fatalf("events: %v %v", res, err)
	}
	defer res.Body.Close()
	started := time.Now()
	stop()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if time.Since(started) > 5*time.Second {
		t.Fatal("slow to stop")
	}
	// The client list works while stopped; a removed client is gone.
	out.Reset()
	for _, args := range [][]string{{"client", "list", "-state-dir", dir}, {"client", "remove", "-state-dir", dir, "-name", "desk"}} {
		if err := run(t.Context(), args, &out, io.Discard); err != nil {
			t.Fatal(err)
		}
	}
	if out.String() != "desk\n" {
		t.Fatalf("list: %q", out.String())
	}
}

func TestAMistypedStateDirectoryCreatesNothing(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "typo")
	for _, args := range [][]string{{"serve", "-state-dir", dir}, {"client", "list", "-state-dir", dir}} {
		if err := run(t.Context(), args, io.Discard, io.Discard); err == nil {
			t.Fatal("no number, no error")
		}
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatal("created the directory")
	}
}

func TestAnExistingTokenFileIsKept(t *testing.T) {
	dir := state(t, "http://127.0.0.1:1")
	file := filepath.Join(dir, "token")
	os.WriteFile(file, []byte("mine"), 0600)
	if err := run(t.Context(), []string{"client", "add", "-state-dir", dir, "-name", "desk", "-token-file", file}, io.Discard, io.Discard); err == nil {
		t.Fatal("overwrote a file")
	}
	if b, _ := os.ReadFile(file); string(b) != "mine" {
		t.Fatal("overwrote a file")
	}
	var out bytes.Buffer
	if err := run(t.Context(), []string{"client", "list", "-state-dir", dir}, &out, io.Discard); err != nil || out.Len() != 0 {
		t.Fatalf("a client without a token: %q %v", out.String(), err)
	}
}
