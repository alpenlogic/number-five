package main

import (
	"bytes"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alpenlogic/number-five/internal/auditenvelope"
)

func TestDecryptPrintsOnlyCompleteSegments(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	keyPath := filepath.Join(dir, "key.pem")
	der, _ := x509.MarshalPKCS8PrivateKey(key)
	if err := os.WriteFile(keyPath, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	public, _ := x509.MarshalPKIXPublicKey(&key.PublicKey)
	recipient, err := auditenvelope.ParseRecipient(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: public}))
	if err != nil {
		t.Fatal(err)
	}
	write := func(name string, final bool, lines ...string) string {
		s, data, err := auditenvelope.NewSegment(recipient, "call1", 0, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		for _, l := range lines {
			frame, _ := s.Seal([]byte(l))
			data = append(data, frame...)
		}
		if final {
			frame, _ := s.Final("call_ended")
			data = append(data, frame...)
		}
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	complete := write("complete.vsa", true, "{\"n\":1}\n", "{\"n\":2}\n")
	unfinished := write("unfinished.vsa", false, "{\"n\":3}\n")
	var out, errs bytes.Buffer
	if err := run([]string{"decrypt", "-key", keyPath, complete}, &out, &errs); err != nil {
		t.Fatal(err)
	}
	if out.String() != "{\"n\":1}\n{\"n\":2}\n" || !strings.Contains(errs.String(), "2 records, complete") {
		t.Fatalf("out %q, errs %q", out.String(), errs.String())
	}
	out.Reset()
	errs.Reset()
	if err := run([]string{"decrypt", "-key", keyPath, unfinished, complete}, &out, &errs); err == nil {
		t.Fatal("an unfinished segment decrypted without error")
	}
	if strings.Contains(out.String(), "\"n\":3") || out.String() != "{\"n\":1}\n{\"n\":2}\n" || !strings.Contains(errs.String(), "incomplete") {
		t.Fatalf("out %q, errs %q", out.String(), errs.String())
	}
	if err := os.Chmod(keyPath, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := run([]string{"decrypt", "-key", keyPath, complete}, &out, &errs); err == nil || !strings.Contains(err.Error(), "readable by others") {
		t.Fatalf("an exposed key was used: %v", err)
	}
	if err := run([]string{"decrypt", complete}, &out, &errs); err == nil {
		t.Fatal("decrypted without a key")
	}
}

// TestKeygenScriptMakesAWorkingRecipient runs the real setup script with a
// temporary directory, on whatever platform the test runs, and decrypts a
// segment sealed for its certificate with its key.
func TestKeygenScriptMakesAWorkingRecipient(t *testing.T) {
	for _, tool := range []string{"bash", "openssl"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s is not installed", tool)
		}
	}
	dir := filepath.Join(t.TempDir(), "keys")
	out, err := exec.Command("bash", "../../scripts/audit-keygen.sh", dir).CombinedOutput()
	if err != nil {
		t.Fatalf("keygen: %v\n%s", err, out)
	}
	if info, err := os.Stat(filepath.Join(dir, "key.pem")); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("key.pem: %v, %v", info, err)
	}
	if info, err := os.Stat(dir); err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("directory: %v, %v", info, err)
	}
	cert, err := os.ReadFile(filepath.Join(dir, "cert.pem"))
	if err != nil {
		t.Fatal(err)
	}
	recipient, err := auditenvelope.ParseRecipient(cert)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), "Recipient fingerprint: "+recipient.Fingerprint) {
		t.Fatalf("the script's fingerprint differs from the switch's %s:\n%s", recipient.Fingerprint, out)
	}
	// It never replaces existing key material.
	if again, err := exec.Command("bash", "../../scripts/audit-keygen.sh", dir).CombinedOutput(); err == nil || !strings.Contains(string(again), "never replaced") {
		t.Fatalf("a second run: %v\n%s", err, again)
	}
	s, segment, err := auditenvelope.NewSegment(recipient, "call1", 0, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	frame, _ := s.Seal([]byte("{\"n\":1}\n"))
	final, _ := s.Final("call_ended")
	path := filepath.Join(t.TempDir(), "segment.vsa")
	if err := os.WriteFile(path, append(append(segment, frame...), final...), 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	if err := run([]string{"decrypt", "-key", filepath.Join(dir, "key.pem"), path}, &stdout, &stderr); err != nil || stdout.String() != "{\"n\":1}\n" {
		t.Fatalf("decrypt: %v, %q, %q", err, stdout.String(), stderr.String())
	}
}
