//go:build distributed

package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alpenlogic/number-five/internal/license"
)

func TestADistributedSwitchStartsOnlyUnderItsLicense(t *testing.T) {
	now := time.Date(2026, 10, 29, 22, 0, 0, 0, time.UTC)
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	write := func(l license.License) string {
		data, err := license.Sign(l, private)
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(t.TempDir(), "license.json")
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	good := license.License{LicenseID: "beta-1", Licensee: "Friendly tester", IssuedAt: now.Add(-time.Hour), ExpiresAt: now.Add(90 * 24 * time.Hour), NetworkType: "private", MaxNumbers: 5}
	path := write(good)

	t.Cleanup(func() { licensePublicKey = "" })
	licensePublicKey = ""
	if _, err := licensed(io.Discard, true, path, "private", now); err == nil || !strings.Contains(err.Error(), "no license verification key") {
		t.Fatalf("a build without a key: %v", err)
	}
	licensePublicKey = base64.StdEncoding.EncodeToString(public)
	if l, err := licensed(io.Discard, true, path, "private", now); err != nil || l.MaxNumbers != 5 {
		t.Fatalf("%+v, %v", l, err)
	}
	if _, err := licensed(io.Discard, true, "", "private", now); err == nil {
		t.Fatal("started without a license file")
	}
	if _, err := licensed(io.Discard, true, path, "public", now); err == nil || !strings.Contains(err.Error(), "for a private switch") {
		t.Fatalf("a private license on a public switch: %v", err)
	}
	if _, err := licensed(io.Discard, true, path, "private", good.ExpiresAt); err == nil || !strings.Contains(err.Error(), "install a renewed license") {
		t.Fatalf("an expired license: %v", err)
	}
	if l, err := licensed(io.Discard, false, path, "private", good.ExpiresAt); l != nil || err != nil {
		t.Fatalf("an expired license stopped a switch that does not require one: %+v, %v", l, err)
	}
	other, _, _ := ed25519.GenerateKey(rand.Reader)
	licensePublicKey = base64.StdEncoding.EncodeToString(other)
	if _, err := licensed(io.Discard, true, path, "private", now); err == nil {
		t.Fatal("a license from another key started the switch")
	}
}

func TestADistributedSwitchChecksNoLicenseUnlessRequired(t *testing.T) {
	now := time.Date(2026, 11, 21, 22, 0, 0, 0, time.UTC)
	t.Cleanup(func() { licensePublicKey = "" })
	licensePublicKey = ""
	bad := filepath.Join(t.TempDir(), "license.json")
	if err := os.WriteFile(bad, []byte("not a license"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"", "/nonexistent/license.json", bad} {
		var log strings.Builder
		l, err := licensed(&log, false, path, "private", now)
		if l != nil || err != nil {
			t.Fatalf("%q: %+v, %v", path, l, err)
		}
		said := strings.Contains(log.String(), "licenseFile is set but requireLicense is off: the license is not checked")
		if said != (path != "") || strings.Count(log.String(), "\n") > 1 {
			t.Fatalf("%q logged %q", path, log.String())
		}
	}
}
