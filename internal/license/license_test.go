package license

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var issued = time.Date(2026, 10, 29, 0, 0, 0, 0, time.UTC)

func sample() License {
	return License{LicenseID: "beta-1", Licensee: "Friendly tester", IssuedAt: issued, ExpiresAt: issued.Add(90 * 24 * time.Hour), NetworkType: "private", MaxNumbers: 5}
}

func keys(t *testing.T) (ed25519.PublicKey, ed25519.PrivateKey) {
	t.Helper()
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return public, private
}

func TestASignedLicenseVerifies(t *testing.T) {
	public, private := keys(t)
	data, err := Sign(sample(), private)
	if err != nil {
		t.Fatal(err)
	}
	got, err := Verify(data, public)
	if err != nil || got != sample() {
		t.Fatalf("verified %+v, %v", got, err)
	}
}

func TestTamperingAndOtherKeysAreRefused(t *testing.T) {
	public, private := keys(t)
	other, _ := keys(t)
	data, _ := Sign(sample(), private)
	var f file
	if err := json.Unmarshal(data, &f); err != nil {
		t.Fatal(err)
	}
	reencode := func(mut func(*file)) []byte {
		g := f
		mut(&g)
		b, _ := json.Marshal(g)
		return b
	}
	payload, _ := base64.StdEncoding.DecodeString(f.Payload)
	richer := strings.Replace(string(payload), `"maxNumbers":5`, `"maxNumbers":500`, 1)
	later := strings.Replace(string(payload), "2027-", "2099-", 1)
	cases := map[string][]byte{
		"more numbers":     reencode(func(g *file) { g.Payload = base64.StdEncoding.EncodeToString([]byte(richer)) }),
		"later expiry":     reencode(func(g *file) { g.Payload = base64.StdEncoding.EncodeToString([]byte(later)) }),
		"other signature":  reencode(func(g *file) { g.Signature = base64.StdEncoding.EncodeToString(ed25519.Sign(private, []byte("other"))) }),
		"other format":     reencode(func(g *file) { g.Format = "vswitch-license/2" }),
		"unknown field":    []byte(strings.Replace(string(data), `"format"`, `"extra": 1, "format"`, 1)),
		"trailing data":    append(append([]byte{}, data...), []byte("{}")...),
		"not json":         []byte("license"),
		"empty":            nil,
		"unsigned payload": reencode(func(g *file) { g.Signature = "" }),
	}
	for name, d := range cases {
		if _, err := Verify(d, public); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := Verify(data, other); !errors.Is(err, ErrInvalid) {
		t.Errorf("another owner's key verified the license: %v", err)
	}
}

func TestOnlyCompleteLicensesAreSigned(t *testing.T) {
	_, private := keys(t)
	for name, mut := range map[string]func(*License){
		"no licensee":       func(l *License) { l.Licensee = "" },
		"control text":      func(l *License) { l.Licensee = "a\nb" },
		"expires at issue":  func(l *License) { l.ExpiresAt = l.IssuedAt },
		"no network type":   func(l *License) { l.NetworkType = "" },
		"no numbers":        func(l *License) { l.MaxNumbers = 0 },
		"unknown network":   func(l *License) { l.NetworkType = "hybrid" },
		"long license ID":   func(l *License) { l.LicenseID = strings.Repeat("x", 65) },
		"missing issue day": func(l *License) { l.IssuedAt = time.Time{} },
	} {
		l := sample()
		mut(&l)
		if _, err := Sign(l, private); err == nil {
			t.Errorf("%s: signed", name)
		}
	}
}

func TestLoadRefusesAnExpiredOrMissingLicense(t *testing.T) {
	public, private := keys(t)
	data, _ := Sign(sample(), private)
	path := filepath.Join(t.TempDir(), "license.json")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path, public, sample().ExpiresAt.Add(-time.Nanosecond)); err != nil {
		t.Fatalf("a nanosecond before expiry: %v", err)
	}
	if _, err := Load(path, public, sample().ExpiresAt); !errors.Is(err, ErrExpired) {
		t.Fatalf("at expiry: %v", err)
	}
	if _, err := Load(filepath.Join(t.TempDir(), "none.json"), public, issued); err == nil {
		t.Fatal("a missing license loaded")
	}
	big := filepath.Join(t.TempDir(), "big.json")
	if err := os.WriteFile(big, make([]byte, MaxFileBytes+1), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(big, public, issued); !errors.Is(err, ErrInvalid) {
		t.Fatalf("an oversized file: %v", err)
	}
}

func TestPublicKeysParseStrictly(t *testing.T) {
	public, _ := keys(t)
	if got, err := ParsePublicKey(base64.StdEncoding.EncodeToString(public) + "\n"); err != nil || !got.Equal(public) {
		t.Fatalf("%v, %v", got, err)
	}
	for _, bad := range []string{"", "not base64!", base64.StdEncoding.EncodeToString(public[:31])} {
		if _, err := ParsePublicKey(bad); err == nil {
			t.Errorf("parsed %q", bad)
		}
	}
}
