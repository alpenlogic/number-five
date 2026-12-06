// Package auditenvelope is the encrypted file format of private-switch
// audit (§9): one segment of a call's events, sealed for the administrator's
// RSA recipient key. It only seals and opens bytes; the switch's recorder
// decides what to write, and the administrator's offline tool reads it.
//
// A segment is
//
//	magic "vswitch-audit/1\n"
//	uint32 header length, then the header: strict JSON with the call ID,
//	  segment number, recipient fingerprint, creation time and the segment's
//	  fresh AES-256 key wrapped with RSA-OAEP (SHA-256, MGF1-SHA-256, a
//	  format-specific label)
//	frames: a flag byte (0 record, 1 final), uint32 ciphertext length and
//	  AES-256-GCM ciphertext
//
// Frame n's nonce is four zero bytes and n as a big-endian uint64; its
// additional data binds the SHA-256 of the exact magic and header bytes, n
// and the flag. Counters start at 0 and are consecutive, so a frame that is
// moved, duplicated, dropped or taken from another segment fails to open.
// The final frame states the number of records before it, and nothing may
// follow it: a segment without one is incomplete. A complete segment proves
// only that segment; whether a call has missing segments or gaps is shown by
// the recorder's gap records and segment numbers.
package auditenvelope

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"time"
)

const (
	// MaxRecordBytes bounds one record's plaintext; the switch's encoded
	// events are at most its 1 MiB maximum window.
	MaxRecordBytes = 1 << 20
	// MaxRecords is a segment's record limit, well inside AES-GCM's limits
	// for one key with counter nonces; a writer rolls to a new segment, and
	// a new key, before it.
	MaxRecords = 1 << 24
	// MaxHeaderBytes bounds the header before it is read.
	MaxHeaderBytes = 4096
	// MaxKeyFileBytes bounds a PEM key or certificate file.
	MaxKeyFileBytes = 64 << 10
	// MinRSABits and MaxRSABits bound the recipient key.
	MinRSABits = 2048
	MaxRSABits = 16384

	magic    = "vswitch-audit/1\n"
	format   = "vswitch-audit/1"
	flagNext = 0
	flagLast = 1
	overhead = 16 // the GCM tag
)

// oaepLabel binds wrapped keys to this format.
var oaepLabel = []byte("vswitch-audit/1 segment key")

var (
	// ErrIncomplete reports a segment that ends before its final frame.
	ErrIncomplete = errors.New("the segment is incomplete: it has no final frame")
	// ErrSegmentFull reports a segment at its record limit; seal the final
	// frame and start a new segment.
	ErrSegmentFull = errors.New("the segment is full")
	// ErrWrongKey reports a segment sealed for another recipient.
	ErrWrongKey = errors.New("the segment was sealed for a different recipient key")
)

// Recipient is the administrator's public key, as the switch loads it.
type Recipient struct {
	Key *rsa.PublicKey
	// Fingerprint is "sha256:" and the hex SHA-256 of the key's PKIX DER.
	Fingerprint string
}

// ParseRecipient reads one PEM CERTIFICATE or PUBLIC KEY holding an RSA key
// of 2,048 to 16,384 bits. A certificate is only a container for its key: its
// subject, issuer, signature and validity are not checked. Private keys are
// refused, so a decryption key is never configured into a switch.
func ParseRecipient(data []byte) (*Recipient, error) {
	if len(data) > MaxKeyFileBytes {
		return nil, errors.New("the recipient key file is too large")
	}
	if bytes.Contains(data, []byte("PRIVATE KEY")) {
		return nil, errors.New("the recipient file holds a private key; give the switch only the certificate or public key")
	}
	block, rest := pem.Decode(data)
	if block == nil || len(bytes.TrimSpace(rest)) != 0 {
		return nil, errors.New("the recipient file must hold exactly one PEM certificate or public key")
	}
	var public any
	var err error
	switch block.Type {
	case "CERTIFICATE":
		var cert *x509.Certificate
		if cert, err = x509.ParseCertificate(block.Bytes); err == nil {
			public = cert.PublicKey
		}
	case "PUBLIC KEY":
		public, err = x509.ParsePKIXPublicKey(block.Bytes)
	default:
		return nil, fmt.Errorf("the recipient file holds a %q block; it must be a CERTIFICATE or PUBLIC KEY", block.Type)
	}
	if err != nil {
		return nil, fmt.Errorf("the recipient key does not parse: %w", err)
	}
	key, ok := public.(*rsa.PublicKey)
	if !ok {
		return nil, errors.New("the recipient key must be RSA")
	}
	if bits := key.N.BitLen(); bits < MinRSABits || bits > MaxRSABits {
		return nil, fmt.Errorf("the recipient key has %d bits; it must have %d to %d", bits, MinRSABits, MaxRSABits)
	}
	return &Recipient{Key: key, Fingerprint: fingerprint(key)}, nil
}

// ParsePrivateKey reads the administrator's PEM RSA private key, PKCS #1 or
// PKCS #8 and unencrypted, for the offline reader.
func ParsePrivateKey(data []byte) (*rsa.PrivateKey, error) {
	if len(data) > MaxKeyFileBytes {
		return nil, errors.New("the private key file is too large")
	}
	block, _ := pem.Decode(data)
	if block == nil {
		return nil, errors.New("the private key file holds no PEM block")
	}
	var key any
	var err error
	switch block.Type {
	case "RSA PRIVATE KEY":
		key, err = x509.ParsePKCS1PrivateKey(block.Bytes)
	case "PRIVATE KEY":
		key, err = x509.ParsePKCS8PrivateKey(block.Bytes)
	default:
		return nil, fmt.Errorf("the private key file holds a %q block; it must be an unencrypted RSA private key", block.Type)
	}
	if err != nil {
		return nil, fmt.Errorf("the private key does not parse: %w", err)
	}
	rsaKey, ok := key.(*rsa.PrivateKey)
	if !ok {
		return nil, errors.New("the private key must be RSA")
	}
	if bits := rsaKey.N.BitLen(); bits < MinRSABits || bits > MaxRSABits {
		return nil, fmt.Errorf("the private key has %d bits; it must have %d to %d", bits, MinRSABits, MaxRSABits)
	}
	return rsaKey, nil
}

func fingerprint(key *rsa.PublicKey) string {
	der, err := x509.MarshalPKIXPublicKey(key)
	if err != nil {
		panic(err) // an RSA public key always marshals
	}
	sum := sha256.Sum256(der)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// Header describes a segment. It is authenticated by every frame.
type Header struct {
	Format     string    `json:"format"`
	CallID     string    `json:"callId"`
	Segment    uint64    `json:"segment"`
	Recipient  string    `json:"recipient"`
	CreatedAt  time.Time `json:"createdAt"`
	WrappedKey []byte    `json:"wrappedKey"`
}

// Sealer seals one segment's frames in memory. It does no I/O: the caller
// writes the prefix and then each frame in order. A counter is used up when
// a frame is sealed, whether or not the frame is ever written, so a nonce
// is never reused; after a failed write the caller abandons the segment.
type Sealer struct {
	aead    cipher.AEAD
	hash    [32]byte
	next    uint64
	records uint64
	size    int64
	done    bool
}

// NewSegment makes a segment with a fresh key wrapped for r. It returns the
// sealer and the segment's prefix: the magic and header.
func NewSegment(r *Recipient, callID string, segment uint64, now time.Time) (*Sealer, []byte, error) {
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return nil, nil, err
	}
	wrapped, err := rsa.EncryptOAEP(sha256.New(), rand.Reader, r.Key, key, oaepLabel)
	if err != nil {
		return nil, nil, err
	}
	header, err := json.Marshal(Header{Format: format, CallID: callID, Segment: segment, Recipient: r.Fingerprint, CreatedAt: now.UTC(), WrappedKey: wrapped})
	if err != nil {
		return nil, nil, err
	}
	if len(header) > MaxHeaderBytes {
		return nil, nil, errors.New("the segment header is too large")
	}
	prefix := make([]byte, 0, len(magic)+4+len(header))
	prefix = append(prefix, magic...)
	prefix = binary.BigEndian.AppendUint32(prefix, uint32(len(header)))
	prefix = append(prefix, header...)
	aead, err := newAEAD(key)
	if err != nil {
		return nil, nil, err
	}
	return &Sealer{aead: aead, hash: sha256.Sum256(prefix), size: int64(len(prefix))}, prefix, nil
}

func newAEAD(key []byte) (cipher.AEAD, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

func (s *Sealer) seal(flag byte, plaintext []byte) []byte {
	var nonce [12]byte
	binary.BigEndian.PutUint64(nonce[4:], s.next)
	ad := additional(s.hash, s.next, flag)
	s.next++
	frame := make([]byte, 5, 5+len(plaintext)+overhead)
	frame[0] = flag
	binary.BigEndian.PutUint32(frame[1:], uint32(len(plaintext)+overhead))
	frame = s.aead.Seal(frame, nonce[:], plaintext, ad)
	s.size += int64(len(frame))
	return frame
}

func additional(hash [32]byte, counter uint64, flag byte) []byte {
	ad := make([]byte, 0, 32+8+1)
	ad = append(ad, hash[:]...)
	ad = binary.BigEndian.AppendUint64(ad, counter)
	return append(ad, flag)
}

// Seal seals one record frame.
func (s *Sealer) Seal(record []byte) ([]byte, error) {
	switch {
	case s.done:
		return nil, errors.New("the segment is already final")
	case len(record) > MaxRecordBytes:
		return nil, fmt.Errorf("a record of %d bytes exceeds %d", len(record), MaxRecordBytes)
	case s.records >= MaxRecords:
		return nil, ErrSegmentFull
	}
	s.records++
	return s.seal(flagNext, record), nil
}

// trailer is the final frame's content.
type trailer struct {
	Records uint64 `json:"records"`
	Reason  string `json:"reason"`
}

// Final seals the final frame, stating the records before it and why the
// segment ends (for example call_ended, rollover or shutdown).
func (s *Sealer) Final(reason string) ([]byte, error) {
	if s.done {
		return nil, errors.New("the segment is already final")
	}
	s.done = true
	body, err := json.Marshal(trailer{Records: s.records, Reason: reason})
	if err != nil {
		return nil, err
	}
	return s.seal(flagLast, body), nil
}

// Records is the number of record frames sealed so far.
func (s *Sealer) Records() uint64 { return s.records }

// Size is the segment's sealed size so far, prefix included.
func (s *Sealer) Size() int64 { return s.size }

// Segment is what reading a complete segment found.
type Segment struct {
	Header
	Records uint64
	Reason  string
}

// Read checks that the whole segment is authentic and complete, and only
// then calls emit with each record in order. r is read twice, so a damaged,
// reordered, truncated or wrongly keyed segment emits nothing; no plaintext
// is kept between the passes.
func Read(r io.ReadSeeker, key *rsa.PrivateKey, emit func([]byte) error) (Segment, error) {
	start, err := r.Seek(0, io.SeekCurrent)
	if err != nil {
		return Segment{}, err
	}
	if _, err := read(r, key, nil); err != nil {
		return Segment{}, err
	}
	if _, err := r.Seek(start, io.SeekStart); err != nil {
		return Segment{}, err
	}
	return read(r, key, emit)
}

func read(r io.Reader, key *rsa.PrivateKey, emit func([]byte) error) (Segment, error) {
	var seg Segment
	prefix := make([]byte, len(magic)+4)
	if _, err := io.ReadFull(r, prefix); err != nil {
		return seg, fmt.Errorf("not an audit segment: %w", err)
	}
	if string(prefix[:len(magic)]) != magic {
		return seg, errors.New("not a vswitch-audit/1 segment")
	}
	n := binary.BigEndian.Uint32(prefix[len(magic):])
	if n == 0 || n > MaxHeaderBytes {
		return seg, errors.New("the segment header length is invalid")
	}
	header := make([]byte, n)
	if _, err := io.ReadFull(r, header); err != nil {
		return seg, ErrIncomplete
	}
	d := json.NewDecoder(bytes.NewReader(header))
	d.DisallowUnknownFields()
	if err := d.Decode(&seg.Header); err != nil || d.More() {
		return seg, errors.New("the segment header is invalid")
	}
	if seg.Format != format || seg.CallID == "" {
		return seg, errors.New("the segment header is invalid")
	}
	if seg.Recipient != fingerprint(&key.PublicKey) {
		return seg, ErrWrongKey
	}
	dataKey, err := rsa.DecryptOAEP(sha256.New(), nil, key, seg.WrappedKey, oaepLabel)
	if err != nil || len(dataKey) != 32 {
		return seg, errors.New("the segment key does not unwrap")
	}
	aead, err := newAEAD(dataKey)
	if err != nil {
		return seg, err
	}
	hash := sha256.Sum256(append(prefix, header...))
	var head [5]byte
	buf := make([]byte, 0, 4096)
	for counter := uint64(0); ; counter++ {
		if _, err := io.ReadFull(r, head[:]); err != nil {
			if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
				return seg, ErrIncomplete
			}
			return seg, err
		}
		flag, size := head[0], binary.BigEndian.Uint32(head[1:])
		if flag != flagNext && flag != flagLast || size < overhead || size > MaxRecordBytes+overhead {
			return seg, fmt.Errorf("frame %d is malformed", counter)
		}
		if flag == flagNext && counter >= MaxRecords {
			return seg, fmt.Errorf("frame %d exceeds the segment's record limit", counter)
		}
		if cap(buf) < int(size) {
			buf = make([]byte, 0, size)
		}
		buf = buf[:size]
		if _, err := io.ReadFull(r, buf); err != nil {
			return seg, ErrIncomplete
		}
		var nonce [12]byte
		binary.BigEndian.PutUint64(nonce[4:], counter)
		plain, err := aead.Open(buf[:0], nonce[:], buf, additional(hash, counter, flag))
		if err != nil {
			return seg, fmt.Errorf("frame %d does not authenticate: the segment is damaged, reordered or from another segment", counter)
		}
		if flag == flagLast {
			var t trailer
			d := json.NewDecoder(bytes.NewReader(plain))
			d.DisallowUnknownFields()
			if err := d.Decode(&t); err != nil || t.Records != counter {
				return seg, errors.New("the final frame does not match the segment")
			}
			var extra [1]byte
			if n, _ := io.ReadFull(r, extra[:]); n != 0 {
				return seg, errors.New("data follows the final frame")
			}
			seg.Records, seg.Reason = t.Records, t.Reason
			return seg, nil
		}
		if emit != nil {
			if err := emit(plain); err != nil {
				return seg, err
			}
		}
	}
}
