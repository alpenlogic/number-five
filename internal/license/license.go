// Package license verifies the offline license a distributed 5XB build
// needs to run. The owner signs licenses with a private Ed25519 key that
// never leaves the issuing machine; a distributed build carries only the
// public key. It is licensing deterrence, not DRM: there is no phone-home,
// and the switch's own clock decides expiry.
package license

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"
	"unicode"
)

// Format names the license file envelope and its signature domain.
const Format = "vswitch-license/1"

// WarningWindow is how long before expiry the switch warns its participants.
const WarningWindow = 15 * 24 * time.Hour

// MaxFileBytes bounds a license file.
const MaxFileBytes = 8192

// License is the signed payload: what the owner granted.
type License struct {
	LicenseID string    `json:"licenseId"`
	Licensee  string    `json:"licensee"`
	IssuedAt  time.Time `json:"issuedAt"`
	ExpiresAt time.Time `json:"expiresAt"`
	// NetworkType is the classification the switch must run as, "public"
	// or "private".
	NetworkType string `json:"networkType"`
	// MaxNumbers bounds the numbers enrolled on the switch.
	MaxNumbers int `json:"maxNumbers"`
}

// file is the envelope: the payload's exact bytes and their signature.
type file struct {
	Format    string `json:"format"`
	Payload   string `json:"payload"`
	Signature string `json:"signature"`
}

var (
	ErrInvalid = errors.New("the license file is malformed or its signature does not verify")
	ErrExpired = errors.New("the license expired")
)

func (l License) validate() error {
	ok := func(s string, n int) bool {
		return s != "" && len(s) <= n && strings.IndexFunc(s, unicode.IsControl) < 0
	}
	switch {
	case !ok(l.LicenseID, 64), !ok(l.Licensee, 256):
		return errors.New("license ID and licensee must be 1-64 and 1-256 bytes of text")
	case l.IssuedAt.IsZero(), !l.ExpiresAt.After(l.IssuedAt):
		return errors.New("a license must expire after it was issued")
	case l.NetworkType != "public" && l.NetworkType != "private":
		return errors.New("a license's networkType must be public or private")
	case l.MaxNumbers < 1:
		return errors.New("a license must allow at least one number")
	}
	return nil
}

// signed is what a signature covers: the format, then the payload bytes.
func signed(payload []byte) []byte {
	return append([]byte(Format+"\x00"), payload...)
}

// Sign returns a license file for l.
func Sign(l License, key ed25519.PrivateKey) ([]byte, error) {
	if err := l.validate(); err != nil {
		return nil, err
	}
	l.IssuedAt, l.ExpiresAt = l.IssuedAt.UTC(), l.ExpiresAt.UTC()
	payload, err := json.Marshal(l)
	if err != nil {
		return nil, err
	}
	out, err := json.MarshalIndent(file{Format: Format, Payload: base64.StdEncoding.EncodeToString(payload),
		Signature: base64.StdEncoding.EncodeToString(ed25519.Sign(key, signed(payload)))}, "", "  ")
	return append(out, '\n'), err
}

// Verify checks a license file's signature against the public key and
// returns its payload. Nothing in the file is trusted before that.
func Verify(data []byte, public ed25519.PublicKey) (License, error) {
	var f file
	if len(public) != ed25519.PublicKeySize || strictJSON(data, &f) != nil || f.Format != Format {
		return License{}, ErrInvalid
	}
	payload, err := base64.StdEncoding.Strict().DecodeString(f.Payload)
	if err != nil {
		return License{}, ErrInvalid
	}
	signature, err := base64.StdEncoding.Strict().DecodeString(f.Signature)
	if err != nil || !ed25519.Verify(public, signed(payload), signature) {
		return License{}, ErrInvalid
	}
	var l License
	if strictJSON(payload, &l) != nil {
		return License{}, ErrInvalid
	}
	if err := l.validate(); err != nil {
		return License{}, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	return l, nil
}

// Load reads and verifies the license file at path, and refuses one that
// has expired at now.
func Load(path string, public ed25519.PublicKey, now time.Time) (License, error) {
	f, err := os.Open(path)
	if err != nil {
		return License{}, fmt.Errorf("cannot read the license file: %w", err)
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, MaxFileBytes+1))
	if err != nil {
		return License{}, fmt.Errorf("cannot read the license file: %w", err)
	}
	if len(data) > MaxFileBytes {
		return License{}, ErrInvalid
	}
	l, err := Verify(data, public)
	if err != nil {
		return License{}, err
	}
	if !now.Before(l.ExpiresAt) {
		return l, fmt.Errorf("%w at %s; install a renewed license", ErrExpired, l.ExpiresAt.UTC().Format(time.RFC3339))
	}
	return l, nil
}

// ParsePublicKey decodes a base64 Ed25519 public key.
func ParsePublicKey(s string) (ed25519.PublicKey, error) {
	b, err := base64.StdEncoding.Strict().DecodeString(strings.TrimSpace(s))
	if err != nil || len(b) != ed25519.PublicKeySize {
		return nil, errors.New("the license verification key is not a base64 Ed25519 public key")
	}
	return ed25519.PublicKey(b), nil
}

func strictJSON(data []byte, v any) error {
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil {
		return err
	}
	if d.Decode(new(any)) != io.EOF {
		return errors.New("trailing data")
	}
	return nil
}
