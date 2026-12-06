package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/alpenlogic/number-five/internal/calls"
)

func TestAuditStartupFollowsTheBuildProfile(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "audit")
	plaintext := auditConfig{Mode: "plaintext", Directory: dir}
	if !calls.PrivateAudit {
		// Developer and public production builds have no audit to enable.
		for _, cfg := range []auditConfig{plaintext, {Mode: "encrypted"}, {Directory: dir}} {
			if _, _, err := openAudit(cfg, "private"); err == nil {
				t.Fatalf("%+v: a build without private audit enabled it", cfg)
			}
		}
		if r, closeAudit, err := openAudit(auditConfig{Mode: "off"}, "public"); err != nil || r != nil {
			t.Fatalf("audit off: %v, %v", r, err)
		} else {
			closeAudit()
		}
		return
	}
	// This build contains the recorder: a public switch refuses it even with
	// audit off.
	for _, cfg := range []auditConfig{{}, {Mode: "off"}, plaintext} {
		if _, _, err := openAudit(cfg, "public"); err == nil {
			t.Fatalf("%+v: a public switch started the private-audit build", cfg)
		}
	}
	if _, _, err := openAudit(auditConfig{Mode: "off", Directory: dir}, "private"); err == nil {
		t.Fatal("audit off with a directory was accepted")
	}
	if r, closeAudit, err := openAudit(auditConfig{}, "private"); err != nil || r != nil {
		t.Fatalf("private, audit off: %v, %v", r, err)
	} else {
		closeAudit()
	}
	r, closeAudit, err := openAudit(plaintext, "private")
	if err != nil || r == nil {
		t.Fatalf("plaintext: %v, %v", r, err)
	}
	closeAudit()
	if _, err := os.Stat(filepath.Join(dir, "audit-health.jsonl")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := openAudit(auditConfig{Mode: "encrypted", Directory: dir, RecipientCertificate: filepath.Join(dir, "missing.pem")}, "private"); err == nil {
		t.Fatal("encrypted with a missing certificate was accepted")
	}
}
