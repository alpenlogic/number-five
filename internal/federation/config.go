// Package federation is the first direct-trunk increment (§12): a static,
// pinned mTLS vtrunk between two private switches carrying two-party calls.
// The caller's home owns each call; the callee's home forwards its own
// subscriber's operations and keeps only a bounded forwarding entry.
package federation

import (
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/alpenlogic/number-five/internal/address"
)

// Peer is one operator-configured trunk partner. SPKISHA256 is the hex
// SHA-256 of its certificate's SubjectPublicKeyInfo, exchanged out of band.
type Peer struct {
	SwitchID   string `json:"switchId"`
	URL        string `json:"url"`
	SPKISHA256 string `json:"spkiSha256"`
	MaxCalls   int    `json:"maxCalls,omitempty"`
}

// Config is a switch's trunk block. Without one nothing listens or dials.
type Config struct {
	Address  string `json:"address"`
	CertFile string `json:"certFile"`
	KeyFile  string `json:"keyFile"`
	Peers    []Peer `json:"peers"`
}

// DefaultMaxCalls is a peer's call bound when its configuration names none.
const DefaultMaxCalls = 16

// Validate refuses a trunk configuration this increment does not support.
func (c *Config) Validate(local, networkType string) error {
	if networkType != "private" {
		return errors.New("trunk: only a private switch may trunk")
	}
	if c.Address == "" || c.CertFile == "" || c.KeyFile == "" || len(c.Peers) == 0 {
		return errors.New("trunk: address, certFile, keyFile and peers are required")
	}
	ids, pins := map[string]bool{}, map[string]bool{}
	for i := range c.Peers {
		p := &c.Peers[i]
		p.SPKISHA256 = strings.ToLower(p.SPKISHA256)
		switch {
		case !address.ValidID(p.SwitchID):
			return fmt.Errorf("trunk: peer %d has a malformed switch ID", i)
		case p.SwitchID == local:
			return errors.New("trunk: a peer cannot be this switch")
		case ids[p.SwitchID]:
			return errors.New("trunk: a peer is configured twice")
		case !validPin(p.SPKISHA256) || pins[p.SPKISHA256]:
			return fmt.Errorf("trunk: peer %s needs its own 64-hex-digit spkiSha256", p.SwitchID)
		case !validURL(p.URL):
			return fmt.Errorf("trunk: peer %s url must be https://host:port[/path]", p.SwitchID)
		case p.MaxCalls < 0 || p.MaxCalls > 1024:
			return fmt.Errorf("trunk: peer %s maxCalls must be 0 to 1024", p.SwitchID)
		}
		if p.MaxCalls == 0 {
			p.MaxCalls = DefaultMaxCalls
		}
		ids[p.SwitchID], pins[p.SPKISHA256] = true, true
	}
	return nil
}

func validPin(s string) bool {
	b, err := hex.DecodeString(s)
	return err == nil && len(b) == sha256.Size
}

func validURL(s string) bool {
	u, err := url.Parse(s)
	return err == nil && u.Scheme == "https" && u.Host != "" && u.Port() != "" && u.User == nil && u.RawQuery == "" && u.Fragment == "" && !u.ForceQuery
}

// Pin is a certificate's SPKI SHA-256 in lowercase hex.
func Pin(cert *x509.Certificate) string {
	sum := sha256.Sum256(cert.RawSubjectPublicKeyInfo)
	return hex.EncodeToString(sum[:])
}
