package onboarding

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/alpenlogic/number-five/internal/identity"
)

const testAccount = "account-credential-for-tests"

const testToken = "private-test-credential-never-in-tool-output"

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func fakeClient(t *testing.T, enroll *int, uncertain bool) *http.Client {
	t.Helper()
	return &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		w := httptest.NewRecorder()
		switch r.URL.Path {
		case "/healthz":
		case "/service":
			io.WriteString(w, `{"protocolVersion":3,"switchId":"d7q2m9x4d1f8a","authentication":"bearer","selfRegistration":true,"contactInbox":true}`)
		case "/numbers":
			if r.Header.Get("Authorization") != "Bearer "+testAccount {
				t.Error("enrollment without the account credential")
			}
			*enroll++
			if uncertain {
				return nil, errors.New("network failed with secret " + testToken)
			}
			json.NewEncoder(w).Encode(map[string]string{"vn": "d7q2m9x4d1f8a:00000000-0000-4000-8000-000000000099", "credential": testToken})
		case "/invitations":
			if r.Header.Get("Authorization") != "Bearer "+testToken {
				w.WriteHeader(401)
			} else {
				io.WriteString(w, "[]")
			}
		case "/inbox":
			io.WriteString(w, `{"messages":[]}`)
		default:
			t.Errorf("unexpected operation %s", r.URL.Path)
			w.WriteHeader(404)
		}
		return w.Result(), nil
	})}
}

func openTest(t *testing.T, dir string, client *http.Client) *Endpoint {
	t.Helper()
	e, err := Open(Config{StateDir: dir, SwitchURL: "http://127.0.0.1:8087", PublicURL: "http://127.0.0.1:18087", ClientStateDir: "/entity/private", Client: client})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { e.Close() })
	return e
}

func TestEnrollResumeConcurrentAndPrivate(t *testing.T) {
	dir := t.TempDir()
	enroll := 0
	client := fakeClient(t, &enroll, false)
	e := openTest(t, dir, client)
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			r, err := e.Enroll(context.Background(), testAccount, "endpoint")
			if err != nil {
				t.Error(err)
				return
			}
			b, _ := json.Marshal(r)
			if strings.Contains(string(b), testToken) || r.Listening || r.VN != "d7q2m9x4d1f8a:00000000-0000-4000-8000-000000000099" || r.Status != "authenticated" {
				t.Errorf("invalid or secret-bearing result")
			}
			if !strings.Contains(r.Commands["inbox"], "/entity/private/curl.conf") || !strings.Contains(r.Commands["inbox"], "127.0.0.1:18087") {
				t.Error("wrong host-facing command")
			}
		})
	}
	wg.Wait()
	if enroll != 1 {
		t.Fatalf("allocations=%d", enroll)
	}
	for _, name := range []string{"identity.json", "curl.conf", "service.json", "processed-cursors.json"} {
		st, err := os.Stat(filepath.Join(dir, name))
		if err != nil || st.Mode().Perm() != 0600 {
			t.Fatalf("private mode for %s: %v", name, err)
		}
	}
	st, _ := os.Stat(dir)
	if st.Mode().Perm() != 0700 {
		t.Fatal("directory not private")
	}
	old := []byte(`{"inboxAfter":4,"calls":{"previous-call":11},"vn":"d7q2m9x4d1f8a:00000000-0000-4000-8000-000000000099"}`)
	if err := os.WriteFile(filepath.Join(dir, "processed-cursors.json"), old, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(e.cfg); err == nil {
		t.Fatal("second process should not own this directory")
	}
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	e = openTest(t, dir, client)
	r, err := e.Resume(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(filepath.Join(dir, "processed-cursors.json"))
	if string(got) != string(old) || enroll != 1 || !strings.Contains(r.Commands["inbox"], "after=4") {
		t.Fatal("resume changed cursors or enrolled")
	}
}

func TestUncertainEnrollmentNeverRetried(t *testing.T) {
	n := 0
	dir := t.TempDir()
	client := fakeClient(t, &n, true)
	e := openTest(t, dir, client)
	for range 2 {
		_, err := e.Enroll(context.Background(), testAccount, "")
		if err == nil || strings.Contains(err.Error(), testToken) {
			t.Fatal("unsafe enrollment failure")
		}
	}
	e.Close()
	e = openTest(t, dir, client)
	if _, err := e.Enroll(context.Background(), testAccount, ""); err == nil {
		t.Fatal("pending enrollment retried after restart")
	}
	if n != 1 {
		t.Fatalf("allocations=%d", n)
	}
	if _, err := os.Stat(filepath.Join(dir, "enrollment-pending.json")); err != nil {
		t.Fatal(err)
	}
}

func TestRejectInvalidCursorWithoutMutation(t *testing.T) {
	for _, value := range []string{`-1`, `1.5`, `true`, `null`, `"1"`, `18446744073709551616`} {
		t.Run(value, func(t *testing.T) {
			n := 0
			e := openTest(t, t.TempDir(), fakeClient(t, &n, false))
			if _, err := e.Enroll(context.Background(), testAccount, ""); err != nil {
				t.Fatal(err)
			}
			p := filepath.Join(e.cfg.StateDir, "processed-cursors.json")
			original := `{"inboxAfter":0,"calls":{"previous":` + value + `}}`
			os.WriteFile(p, []byte(original), 0600)
			if _, err := e.Resume(context.Background()); err == nil {
				t.Fatal("invalid per-call cursor accepted")
			}
			b, _ := os.ReadFile(p)
			if string(b) != original || n != 1 {
				t.Fatal("state changed on invalid cursor")
			}
		})
	}
}

func TestBindingSymlinkAndRedirectProtection(t *testing.T) {
	n := 0
	dir := t.TempDir()
	client := fakeClient(t, &n, false)
	e := openTest(t, dir, client)
	e.Close()
	if _, err := Open(Config{StateDir: dir, SwitchURL: "http://127.0.0.1:8087", PublicURL: "http://127.0.0.1:9999", Client: client}); err == nil {
		t.Fatal("service mismatch accepted")
	}
	target := filepath.Join(t.TempDir(), "untouched")
	os.WriteFile(target, []byte("untouched"), 0600)
	os.Symlink(target, filepath.Join(dir, "identity.json"))
	e = openTest(t, dir, client)
	if _, err := e.Enroll(context.Background(), testAccount, ""); err == nil {
		t.Fatal("identity symlink accepted")
	}
	b, _ := os.ReadFile(target)
	if string(b) != "untouched" || n != 0 {
		t.Fatal("symlink target changed or enrollment occurred")
	}
	redirects := 0
	c := &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		redirects++
		w := httptest.NewRecorder()
		w.Header().Set("Location", "http://127.0.0.1:9999/stolen")
		w.WriteHeader(302)
		return w.Result(), nil
	})}
	e2 := openTest(t, t.TempDir(), c)
	if _, err := e2.Discover(context.Background()); err == nil {
		t.Fatal("redirect accepted")
	}
	if redirects != 1 {
		t.Fatal("redirect followed")
	}
}

func TestAckOnlyMovesCursorsForwardAndKeepsOtherKeys(t *testing.T) {
	dir := t.TempDir()
	enroll := 0
	e := openTest(t, dir, fakeClient(t, &enroll, false))
	if _, err := e.Enroll(context.Background(), testAccount, ""); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "processed-cursors.json")
	if err := os.WriteFile(p, []byte(`{"inboxAfter":4,"calls":{"c1":11},"vn":"d7q2m9x4d1f8a:00000000-0000-4000-8000-000000000099"}`), 0600); err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct {
		inbox, call uint64
		id          string
	}{{9, 0, ""}, {2, 0, ""}, {0, 20, "c1"}, {0, 5, "c1"}, {0, 3, "c2"}} {
		if _, err := e.Ack(step.inbox, step.id, step.call); err != nil {
			t.Fatal(err)
		}
	}
	var got struct {
		InboxAfter uint64            `json:"inboxAfter"`
		Calls      map[string]uint64 `json:"calls"`
		VN         string            `json:"vn"`
	}
	b, _ := os.ReadFile(p)
	if json.Unmarshal(b, &got) != nil || got.InboxAfter != 9 || got.Calls["c1"] != 20 || got.Calls["c2"] != 3 || got.VN != "d7q2m9x4d1f8a:00000000-0000-4000-8000-000000000099" {
		t.Fatalf("cursors after acks = %s", b)
	}
}

// TestUncertainAccountCreationNeverRetried: if POST /accounts may have
// committed but the response was lost, a rerun must not create a second
// account (and silently lose the first one's credential).
func TestUncertainAccountCreationNeverRetried(t *testing.T) {
	dir := t.TempDir()
	posts := 0
	client := &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		w := httptest.NewRecorder()
		switch r.URL.Path {
		case "/healthz":
		case "/service":
			io.WriteString(w, `{"protocolVersion":3,"switchId":"d7q2m9x4d1f8a","authentication":"bearer","selfRegistration":true,"contactInbox":true}`)
		case "/accounts":
			posts++
			return nil, errors.New("connection reset after the request was sent")
		default:
			w.WriteHeader(404)
		}
		return w.Result(), nil
	})}
	details := identity.AccountDetails{FirstName: "Ada", LastName: "Lovelace", Email: "ada.private@example.org", Country: "GB", PostalCode: "SW1A 1AA"}
	e := openTest(t, dir, client)
	if _, err := e.CreateAccount(context.Background(), details); err == nil {
		t.Fatal("uncertain creation reported success")
	}
	e.Close()
	reopened := openTest(t, dir, client)
	if _, err := reopened.CreateAccount(context.Background(), details); err == nil || !strings.Contains(err.Error(), "may have succeeded") {
		t.Fatalf("rerun after an uncertain creation = %v; want refusal", err)
	}
	if posts != 1 {
		t.Fatalf("%d account requests; an uncertain creation must not be repeated", posts)
	}
	marker, err := os.ReadFile(filepath.Join(dir, "account-pending.json"))
	if err != nil {
		t.Fatal("pending marker missing:", err)
	}
	for _, detail := range []string{"Ada", "Lovelace", "ada.private", "SW1A"} {
		if strings.Contains(string(marker), detail) {
			t.Fatalf("pending marker holds account details: %s", marker)
		}
	}
}
