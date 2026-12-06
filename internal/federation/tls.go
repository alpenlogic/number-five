package federation

import (
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/tls"
	"errors"
	"time"
)

// Trust is pin-only: chains, names and issuers grant nothing. Checks run in
// VerifyConnection, which every handshake reaches, and resumption is off.

// checkLeaf accepts a peer leaf certificate only with the expected pin,
// inside its validity period and with an Ed25519 or ECDSA P-256 key.
func checkLeaf(cs tls.ConnectionState, now time.Time, accept func(pin string) bool) error {
	if len(cs.PeerCertificates) == 0 {
		return errors.New("trunk: peer sent no certificate")
	}
	leaf := cs.PeerCertificates[0]
	if now.Before(leaf.NotBefore) || now.After(leaf.NotAfter) {
		return errors.New("trunk: peer certificate is outside its validity period")
	}
	switch k := leaf.PublicKey.(type) {
	case ed25519.PublicKey:
	case *ecdsa.PublicKey:
		if k.Curve != elliptic.P256() {
			return errors.New("trunk: peer key must be Ed25519 or ECDSA P-256")
		}
	default:
		return errors.New("trunk: peer key must be Ed25519 or ECDSA P-256")
	}
	if !accept(Pin(leaf)) {
		return errors.New("trunk: peer certificate is not pinned")
	}
	return nil
}

// serverTLS accepts only the configured peers' pinned client certificates.
func serverTLS(cert tls.Certificate, pins map[string]string, now func() time.Time) *tls.Config {
	return &tls.Config{
		MinVersion:             tls.VersionTLS13,
		Certificates:           []tls.Certificate{cert},
		ClientAuth:             tls.RequireAnyClientCert,
		SessionTicketsDisabled: true,
		VerifyConnection: func(cs tls.ConnectionState) error {
			return checkLeaf(cs, now(), func(pin string) bool { _, ok := pins[pin]; return ok })
		},
	}
}

// clientTLS dials one peer and accepts only its pinned server certificate.
// InsecureSkipVerify disables chain and name checks only; VerifyConnection
// still runs on every handshake and enforces the pin.
func clientTLS(cert tls.Certificate, pin string, now func() time.Time) *tls.Config {
	return &tls.Config{
		MinVersion:         tls.VersionTLS13,
		Certificates:       []tls.Certificate{cert},
		InsecureSkipVerify: true,
		ClientSessionCache: nil,
		VerifyConnection: func(cs tls.ConnectionState) error {
			return checkLeaf(cs, now(), func(p string) bool { return p == pin })
		},
	}
}
