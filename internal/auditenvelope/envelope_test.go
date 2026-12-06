package auditenvelope

import (
	"bytes"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"math/big"
	"strings"
	"sync"
	"testing"
	"time"
)

var (
	keyOnce sync.Once
	keys    [2]*rsa.PrivateKey
)

// testKeys makes two 2,048-bit keys once for the package's tests.
func testKeys(t *testing.T) (*rsa.PrivateKey, *rsa.PrivateKey) {
	t.Helper()
	keyOnce.Do(func() {
		for i := range keys {
			k, err := rsa.GenerateKey(rand.Reader, 2048)
			if err != nil {
				panic(err)
			}
			keys[i] = k
		}
	})
	return keys[0], keys[1]
}

func certificatePEM(t *testing.T, key *rsa.PrivateKey) []byte {
	t.Helper()
	template := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "5xb audit recipient"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

func publicPEM(t *testing.T, key *rsa.PrivateKey) []byte {
	t.Helper()
	der, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der})
}

func recipient(t *testing.T, key *rsa.PrivateKey) *Recipient {
	t.Helper()
	r, err := ParseRecipient(certificatePEM(t, key))
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// segment seals records into a complete segment.
func segment(t *testing.T, r *Recipient, records ...string) []byte {
	t.Helper()
	s, prefix, err := NewSegment(r, "call-1", 0, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	out := append([]byte(nil), prefix...)
	for _, rec := range records {
		frame, err := s.Seal([]byte(rec))
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, frame...)
	}
	frame, err := s.Final("call_ended")
	if err != nil {
		t.Fatal(err)
	}
	if s.Size() != int64(len(out)+len(frame)) {
		t.Fatalf("Size %d, segment %d", s.Size(), len(out)+len(frame))
	}
	return append(out, frame...)
}

func readAll(data []byte, key *rsa.PrivateKey) ([]string, Segment, error) {
	var got []string
	seg, err := Read(bytes.NewReader(data), key, func(b []byte) error {
		got = append(got, string(b))
		return nil
	})
	return got, seg, err
}

func TestSealedSegmentRoundTrips(t *testing.T) {
	key, _ := testKeys(t)
	r := recipient(t, key)
	records := []string{`{"type":"CALL_CREATED"}` + "\n", `{"type":"MESSAGE","message":"secret marker"}` + "\n"}
	data := segment(t, r, records...)
	if bytes.Contains(data, []byte("secret marker")) {
		t.Fatal("plaintext in the sealed segment")
	}
	got, seg, err := readAll(data, key)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(got, "") != strings.Join(records, "") || seg.Records != 2 || seg.Reason != "call_ended" || seg.CallID != "call-1" || seg.Recipient != r.Fingerprint {
		t.Fatalf("read %q, %+v", got, seg)
	}
	// The same key as a bare public key has the same fingerprint.
	if p, err := ParseRecipient(publicPEM(t, key)); err != nil || p.Fingerprint != r.Fingerprint {
		t.Fatalf("public key recipient: %v, %v", p, err)
	}
	// An empty segment is complete too.
	if got, seg, err := readAll(segment(t, r), key); err != nil || len(got) != 0 || seg.Records != 0 {
		t.Fatalf("empty segment: %q, %+v, %v", got, seg, err)
	}
}

func TestDamagedSegmentsEmitNothing(t *testing.T) {
	key, other := testKeys(t)
	r := recipient(t, key)
	data := segment(t, r, "one\n", "two\n", "three\n")
	frames := splitFrames(t, data)
	prefix := data[:len(data)-len(bytes.Join(frames, nil))]
	join := func(parts ...[]byte) []byte { return append(append([]byte(nil), prefix...), bytes.Join(parts, nil)...) }
	flipped := append([]byte(nil), data...)
	flipped[len(prefix)+8] ^= 1
	header := append([]byte(nil), data...)
	header[len(magic)+12] ^= 1
	second := segment(t, r, "one\n", "two\n", "three\n")
	secondFrames := splitFrames(t, second)
	cases := map[string]struct {
		data []byte
		key  *rsa.PrivateKey
		want error
	}{
		"wrong key":           {data, other, ErrWrongKey},
		"truncated mid-frame": {data[:len(data)-3], key, ErrIncomplete},
		"no final frame":      {join(frames[0], frames[1], frames[2]), key, ErrIncomplete},
		"dropped frame":       {join(frames[0], frames[2], frames[3]), key, nil},
		"reordered":           {join(frames[1], frames[0], frames[2], frames[3]), key, nil},
		"duplicated":          {join(frames[0], frames[0], frames[1], frames[2], frames[3]), key, nil},
		"spliced":             {join(frames[0], secondFrames[1], frames[2], frames[3]), key, nil},
		"tampered":            {flipped, key, nil},
		"tampered header":     {header, key, nil},
		"trailing bytes":      {append(append([]byte(nil), data...), 0), key, nil},
		"not a segment":       {[]byte("{\"type\":\"MESSAGE\"}\n"), key, nil},
		"empty":               {nil, key, nil},
	}
	for name, c := range cases {
		got, _, err := readAll(c.data, c.key)
		if err == nil || len(got) != 0 {
			t.Errorf("%s: emitted %q, err %v", name, got, err)
		}
		if c.want != nil && !errors.Is(err, c.want) {
			t.Errorf("%s: err %v, want %v", name, err, c.want)
		}
	}
}

// splitFrames returns a segment's frames after its prefix.
func splitFrames(t *testing.T, data []byte) [][]byte {
	t.Helper()
	n := int(uint32(data[len(magic)])<<24 | uint32(data[len(magic)+1])<<16 | uint32(data[len(magic)+2])<<8 | uint32(data[len(magic)+3]))
	rest := data[len(magic)+4+n:]
	var frames [][]byte
	for len(rest) > 0 {
		size := int(uint32(rest[1])<<24 | uint32(rest[2])<<16 | uint32(rest[3])<<8 | uint32(rest[4]))
		frames = append(frames, rest[:5+size])
		rest = rest[5+size:]
	}
	return frames
}

func TestRecipientKeysAreChecked(t *testing.T) {
	key, _ := testKeys(t)
	small, err := rsa.GenerateKey(rand.Reader, 1024)
	if err != nil {
		t.Fatal(err)
	}
	private := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
	pkcs8, _ := x509.MarshalPKCS8PrivateKey(key)
	for name, data := range map[string][]byte{
		"private key":       private,
		"PKCS #8 key":       pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: pkcs8}),
		"certificate + key": append(certificatePEM(t, key), private...),
		"two certificates":  append(certificatePEM(t, key), certificatePEM(t, key)...),
		"1024 bits":         publicPEM(t, small),
		"not PEM":           []byte("not a key"),
		"oversized":         bytes.Repeat([]byte("a"), MaxKeyFileBytes+1),
		"garbage block":     pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: []byte("junk")}),
	} {
		if _, err := ParseRecipient(data); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if k, err := ParsePrivateKey(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: pkcs8})); err != nil || !k.Equal(key) {
		t.Fatalf("PKCS #8 private key: %v", err)
	}
	if k, err := ParsePrivateKey(private); err != nil || !k.Equal(key) {
		t.Fatalf("PKCS #1 private key: %v", err)
	}
}

func TestSealerBurnsCountersAndRefusesAfterFinal(t *testing.T) {
	key, _ := testKeys(t)
	s, prefix, err := NewSegment(recipient(t, key), "c", 3, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	a, _ := s.Seal([]byte("x"))
	b, _ := s.Seal([]byte("x"))
	if bytes.Equal(a, b) {
		t.Fatal("two frames sealed alike: a nonce was reused")
	}
	if _, err := s.Seal(make([]byte, MaxRecordBytes+1)); err == nil {
		t.Fatal("sealed an oversized record")
	}
	// A lost frame is never resealed: the segment with frame a missing no
	// longer opens.
	last, _ := s.Final("shutdown")
	if _, _, err := readAll(append(append(append([]byte(nil), prefix...), b...), last...), key); err == nil {
		t.Fatal("a segment missing a sealed frame opened")
	}
	if _, err := s.Seal([]byte("y")); err == nil {
		t.Fatal("sealed after the final frame")
	}
	if _, err := s.Final("again"); err == nil {
		t.Fatal("sealed a second final frame")
	}
	full := &Sealer{aead: s.aead, records: MaxRecords}
	if _, err := full.Seal([]byte("z")); !errors.Is(err, ErrSegmentFull) {
		t.Fatalf("a full segment sealed: %v", err)
	}
}
