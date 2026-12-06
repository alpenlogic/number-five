package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alpenlogic/number-five/internal/address"
	"github.com/alpenlogic/number-five/internal/adminstore"
	"github.com/alpenlogic/number-five/internal/calls"
	"github.com/alpenlogic/number-five/internal/inbox"
	"github.com/alpenlogic/number-five/internal/transport/rest"
)

const details = `{"firstName":"Ada","lastName":"Lovelace","email":"ada.private@example.org","country":"gb","postalCode":"SW1A 1AA"}`

func stdinWith(t *testing.T, text string) *os.File {
	t.Helper()
	p := filepath.Join(t.TempDir(), "stdin")
	os.WriteFile(p, []byte(text), 0600)
	f, err := os.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close() })
	return f
}

func readAll(t *testing.T, dir string) string {
	t.Helper()
	var all strings.Builder
	filepath.Walk(dir, func(path string, info os.FileInfo, err error) error {
		if err == nil && info.Mode().IsRegular() {
			b, _ := os.ReadFile(path)
			all.Write(b)
		}
		return nil
	})
	return all.String()
}

func TestCreateAndEnrollKeepAccountDetailsAndCredentialPrivate(t *testing.T) {
	dir := t.TempDir()
	store, err := calls.New(calls.Config{Directory: dir, MaxMessageBytes: 4096})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	contacts, _ := inbox.New(inbox.Config{Directory: dir, MaxMessageBytes: 4096})
	defer contacts.Close()
	registry, err := adminstore.Open(context.Background(), adminstore.Config{Path: filepath.Join(dir, "admin.sqlite")})
	if err != nil {
		t.Fatal(err)
	}
	defer registry.Close()
	server := httptest.NewServer((&rest.Server{Store: store, Inbox: contacts, Registry: registry, AllowRegistration: true, MaxBody: 8192, MaxWait: time.Second}).Handler())
	defer server.Close()

	accountDir := filepath.Join(t.TempDir(), "account")
	var out, errs bytes.Buffer
	if err := run([]string{"create", "-dir", accountDir, "-switch-url", server.URL}, stdinWith(t, details), &out, &errs); err != nil {
		t.Fatal(err, errs.String())
	}
	var saved struct{ AccountNumber, Credential string }
	raw, _ := os.ReadFile(filepath.Join(accountDir, "account.json"))
	json.Unmarshal(raw, &saved)
	info, _ := os.Stat(filepath.Join(accountDir, "account.json"))
	if !address.ValidAccountNumber(saved.AccountNumber) || saved.Credential == "" || info.Mode().Perm() != 0600 {
		t.Fatalf("account.json %s, mode %v", raw, info.Mode())
	}
	if !strings.Contains(out.String(), saved.AccountNumber) || strings.Contains(out.String(), saved.Credential) {
		t.Fatalf("create output %q: want the account number, never the credential", out.String())
	}
	if err := run([]string{"create", "-dir", accountDir, "-switch-url", server.URL}, stdinWith(t, details), &out, &errs); err == nil {
		t.Fatal("created a second account over the first")
	}

	endpoint := filepath.Join(t.TempDir(), "claude")
	out.Reset()
	if err := run([]string{"enroll", "-dir", accountDir, "-state-dir", endpoint, "-name", "Claude Code", "-switch-url", server.URL}, stdinWith(t, ""), &out, &errs); err != nil {
		t.Fatal(err, errs.String())
	}
	var id struct{ VN, Credential, Name string }
	raw, _ = os.ReadFile(filepath.Join(endpoint, "identity.json"))
	json.Unmarshal(raw, &id)
	if !address.ValidVN(id.VN) || id.Name != "Claude Code" {
		t.Fatalf("identity.json %s", raw)
	}
	if vn, _ := registry.ResolveCredential(context.Background(), id.Credential); vn != id.VN {
		t.Fatal("enrolled credential does not authenticate its number")
	}
	if strings.Contains(out.String(), id.Credential) || !strings.Contains(out.String(), id.VN) {
		t.Fatalf("enroll output %q", out.String())
	}
	// The consumer's directory holds its own number only: no account
	// credential and no holder details. The account directory holds no
	// details either; they live only in the switch's administrative database.
	for _, private := range []string{saved.Credential, "Ada", "Lovelace", "ada.private@example.org", "SW1A"} {
		if strings.Contains(readAll(t, endpoint), private) {
			t.Fatalf("consumer endpoint contains %q", private)
		}
	}
	for _, detail := range []string{"Lovelace", "ada.private@example.org", "SW1A"} {
		if strings.Contains(readAll(t, accountDir), detail) || strings.Contains(out.String()+errs.String(), detail) {
			t.Fatalf("account directory or output contains %q", detail)
		}
	}
}

func TestDetailsAreNeverTakenFromArguments(t *testing.T) {
	if err := run([]string{"create", "-dir", t.TempDir(), "-email", "x@example.org"}, stdinWith(t, details), &bytes.Buffer{}, &bytes.Buffer{}); err == nil {
		t.Fatal("accepted account details as a command-line argument")
	}
	if err := run([]string{"create", "-dir", t.TempDir(), "-switch-url", "http://127.0.0.1:1"}, stdinWith(t, `{"firstName":"A","extra":1}`), &bytes.Buffer{}, &bytes.Buffer{}); err == nil {
		t.Fatal("accepted unknown detail fields")
	}
}
