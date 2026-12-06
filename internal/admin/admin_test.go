package admin

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alpenlogic/number-five/internal/calls"
)

// shortDir keeps socket paths under the platform's length limit.
func shortDir(t *testing.T) string {
	t.Helper()
	d, err := os.MkdirTemp("/tmp", "vsa")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(d) })
	return d
}

func TestTheSocketIsPrivateToTheSwitchUser(t *testing.T) {
	base := shortDir(t)
	path := filepath.Join(base, "admin", "s.sock")
	l, err := Listen(path)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	dir, _ := os.Stat(filepath.Dir(path))
	sock, _ := os.Lstat(path)
	if dir.Mode().Perm() != 0700 || sock.Mode().Perm() != 0600 || sock.Mode()&os.ModeSocket == 0 {
		t.Fatalf("directory %v, socket %v", dir.Mode(), sock.Mode())
	}
	// An existing directory open to others is refused, never changed.
	shared := filepath.Join(base, "shared")
	os.Mkdir(shared, 0755)
	os.Chmod(shared, 0755)
	if _, err := Listen(filepath.Join(shared, "s.sock")); err == nil {
		t.Fatal("listened in a directory open to others")
	}
	if info, _ := os.Stat(shared); info.Mode().Perm() != 0755 {
		t.Fatalf("the shared directory was changed to %v", info.Mode())
	}
	// A regular file in the socket's place is refused, not removed.
	private := filepath.Join(base, "private")
	os.Mkdir(private, 0700)
	file := filepath.Join(private, "s.sock")
	os.WriteFile(file, []byte("keep"), 0600)
	if _, err := Listen(file); err == nil {
		t.Fatal("replaced a regular file")
	}
	if b, _ := os.ReadFile(file); string(b) != "keep" {
		t.Fatal("the file was changed")
	}
	// A symlinked directory is refused.
	link := filepath.Join(base, "link")
	os.Symlink(private, link)
	if _, err := Listen(filepath.Join(link, "x.sock")); err == nil {
		t.Fatal("followed a symlinked directory")
	}
}

func TestMaintenanceOverTheSocket(t *testing.T) {
	path := filepath.Join(shortDir(t), "admin", "s.sock")
	l, err := Listen(path)
	if err != nil {
		t.Fatal(err)
	}
	store, err := calls.New(calls.Config{Directory: t.TempDir(), MaxMessageBytes: 4096})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() { served <- Serve(ctx, l, store) }()
	client := Client(path)
	do := func(method, body string, want int) State {
		t.Helper()
		req, _ := http.NewRequest(method, "http://5xb-admin/maintenance", bytes.NewBufferString(body))
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var st State
		json.NewDecoder(resp.Body).Decode(&st)
		if resp.StatusCode != want {
			t.Fatalf("%s %s: %d", method, body, resp.StatusCode)
		}
		return st
	}
	if st := do("GET", "", 200); st.Maintenance != nil {
		t.Fatalf("status %+v", st)
	}
	st := do("POST", `{"restartInSeconds":180,"estimatedDowntimeSeconds":300}`, 200)
	if st.Maintenance == nil || st.Maintenance.RestartInMs < 179000 || st.Maintenance.RestartInMs > 180000 || st.Maintenance.EstimatedDowntimeSeconds != 300 {
		t.Fatalf("announced %+v", st)
	}
	if cur := store.CurrentMaintenance(); cur == nil || cur.NoticeID != st.Maintenance.NoticeID {
		t.Fatal("the switch has no notice")
	}
	do("POST", `{"restartInSeconds":-1}`, 400)
	do("POST", `{"restartInSeconds":60,"role":"admin"}`, 400)
	if st := do("DELETE", "", 200); st.Maintenance == nil || !st.Maintenance.Cancelled {
		t.Fatalf("cancelled %+v", st)
	}
	do("DELETE", "", 404)
	cancel()
	select {
	case err := <-served:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the socket did not stop")
	}
}

func TestAStaleSocketIsReplaced(t *testing.T) {
	path := filepath.Join(shortDir(t), "admin", "s.sock")
	first, err := Listen(path)
	if err != nil {
		t.Fatal(err)
	}
	// An earlier process that died left its socket file behind.
	first.(*sameUser).SetUnlinkOnClose(false)
	first.Close()
	if _, err := os.Lstat(path); err != nil {
		t.Fatal("no stale socket to test with")
	}
	second, err := Listen(path)
	if err != nil {
		t.Fatalf("a stale socket was not replaced: %v", err)
	}
	second.Close()
}

func TestAnAnnouncementIsOneBoundedObject(t *testing.T) {
	store, err := calls.New(calls.Config{Directory: t.TempDir(), MaxMessageBytes: 4096})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	for _, body := range []string{
		`{"restartInSeconds":60}{"restartInSeconds":1}`,
		`{"restartInSeconds":86401}`,
		`{"restartInSeconds":60,"estimatedDowntimeSeconds":604801}`,
		`{"restartInSeconds":60,"estimatedDowntimeSeconds":-1}`,
		`{"restartInSeconds":9223372036854775807}`,
	} {
		w := httptest.NewRecorder()
		Handler(store).ServeHTTP(w, httptest.NewRequest("POST", "http://admin/maintenance", strings.NewReader(body)))
		if w.Code != 400 || store.CurrentMaintenance() != nil {
			t.Fatalf("%s: %d, notice %+v", body, w.Code, store.CurrentMaintenance())
		}
	}
}
