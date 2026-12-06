package main

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestKeygenIssueAndShow(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "keys")
	now := time.Date(2026, 10, 29, 22, 0, 0, 0, time.UTC)
	var out bytes.Buffer
	if err := run([]string{"keygen", "-dir", dir}, &out, io.Discard, now); err != nil {
		t.Fatal(err)
	}
	for name, mode := range map[string]os.FileMode{dir: 0o700, filepath.Join(dir, signingKeyFile): 0o600} {
		if info, err := os.Stat(name); err != nil || info.Mode().Perm() != mode {
			t.Fatalf("%s: %v, %v", name, info.Mode(), err)
		}
	}
	if !strings.Contains(out.String(), "LICENSE_PUBLIC_KEY") {
		t.Fatalf("keygen said %q", out.String())
	}
	// A second keygen never replaces the key.
	key, _ := os.ReadFile(filepath.Join(dir, signingKeyFile))
	if err := run([]string{"keygen", "-dir", dir}, io.Discard, io.Discard, now); err == nil {
		t.Fatal("keygen replaced an existing key")
	}
	if again, _ := os.ReadFile(filepath.Join(dir, signingKeyFile)); !bytes.Equal(key, again) {
		t.Fatal("the signing key changed")
	}

	lic := filepath.Join(t.TempDir(), "license.json")
	issue := []string{"issue", "-dir", dir, "-licensee", "Friendly tester", "-network", "private", "-max-numbers", "5", "-days", "90", "-out", lic}
	if err := run(issue, io.Discard, io.Discard, now); err != nil {
		t.Fatal(err)
	}
	if err := run(issue, io.Discard, io.Discard, now); err == nil {
		t.Fatal("issue overwrote an existing license file")
	}
	if data, _ := os.ReadFile(lic); bytes.Contains(data, key) {
		t.Fatal("the license file contains the signing key")
	}
	var shown struct {
		Licensee    string    `json:"licensee"`
		ExpiresAt   time.Time `json:"expiresAt"`
		NetworkType string    `json:"networkType"`
		MaxNumbers  int       `json:"maxNumbers"`
		State       string    `json:"state"`
	}
	for _, c := range []struct {
		at    time.Time
		state string
	}{{now, "valid"}, {now.Add(80 * 24 * time.Hour), "valid, inside the 15-day warning"}, {now.Add(90 * 24 * time.Hour), "expired"}} {
		out.Reset()
		if err := run([]string{"show", "-dir", dir, "-license", lic}, &out, io.Discard, c.at); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(out.Bytes(), &shown); err != nil {
			t.Fatal(err)
		}
		if shown.Licensee != "Friendly tester" || !shown.ExpiresAt.Equal(now.Add(90*24*time.Hour)) || shown.NetworkType != "private" || shown.MaxNumbers != 5 || shown.State != c.state {
			t.Fatalf("show at %v: %+v", c.at, shown)
		}
	}
}

func TestIssueRefusesAnExposedKeyAndBadRequests(t *testing.T) {
	dir := t.TempDir()
	now := time.Now().UTC()
	if err := run([]string{"keygen", "-dir", dir}, io.Discard, io.Discard, now); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(t.TempDir(), "l.json")
	base := []string{"-dir", dir, "-licensee", "x", "-network", "private", "-max-numbers", "1", "-out", out}
	for name, args := range map[string][]string{
		"no period":       append([]string{"issue"}, base...),
		"both periods":    append([]string{"issue", "-days", "1", "-expires", "2030-01-01T00:00:00Z"}, base...),
		"past expiry":     append([]string{"issue", "-expires", "2020-01-01T00:00:00Z"}, base...),
		"unknown network": {"issue", "-dir", dir, "-licensee", "x", "-network", "lan", "-max-numbers", "1", "-days", "1", "-out", out},
	} {
		if err := run(args, io.Discard, io.Discard, now); err == nil {
			t.Errorf("%s: issued", name)
		}
	}
	if err := os.Chmod(filepath.Join(dir, signingKeyFile), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := run(append([]string{"issue", "-days", "1"}, base...), io.Discard, io.Discard, now); err == nil || !strings.Contains(err.Error(), "readable by others") {
		t.Fatalf("issued with an exposed key: %v", err)
	}
}

func TestKeygenNeverLeavesAHalfPairAndIssueBoundsDays(t *testing.T) {
	dir := t.TempDir()
	unrelated := []byte("unrelated public key\n")
	if err := os.WriteFile(filepath.Join(dir, publicKeyFile), unrelated, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := run([]string{"keygen", "-dir", dir}, io.Discard, io.Discard, time.Now()); err == nil {
		t.Fatal("keygen beside an existing public key succeeded")
	}
	if _, err := os.Stat(filepath.Join(dir, signingKeyFile)); !os.IsNotExist(err) {
		t.Fatalf("a signing key was left beside an unrelated public key: %v", err)
	}
	if got, _ := os.ReadFile(filepath.Join(dir, publicKeyFile)); !bytes.Equal(got, unrelated) {
		t.Fatal("the existing public key changed")
	}

	keys := t.TempDir()
	if err := run([]string{"keygen", "-dir", keys}, io.Discard, io.Discard, time.Now()); err != nil {
		t.Fatal(err)
	}
	for _, days := range []string{"3661", "213504"} {
		out := filepath.Join(t.TempDir(), "l.json")
		if err := run([]string{"issue", "-dir", keys, "-licensee", "x", "-network", "private", "-max-numbers", "1", "-days", days, "-out", out}, io.Discard, io.Discard, time.Now()); err == nil {
			t.Errorf("-days %s issued", days)
		}
		if _, err := os.Stat(out); !os.IsNotExist(err) {
			t.Errorf("-days %s wrote a license", days)
		}
	}
}
