package main

import (
	"bytes"
	"context"
	"io"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alpenlogic/number-five/internal/adminstore"
	"github.com/alpenlogic/number-five/internal/cdr"
)

func TestExportAndPurgeFromTheCommandLine(t *testing.T) {
	ctx := context.Background()
	db := filepath.Join(t.TempDir(), "admin.sqlite")
	r, err := adminstore.Open(ctx, adminstore.Config{Path: db})
	if err != nil {
		t.Fatal(err)
	}
	id := strings.Repeat("ab", 16)
	at := time.Now().UTC().Add(-time.Hour)
	for _, kind := range []cdr.Type{cdr.Attempt, cdr.Termination} {
		rec := cdr.Record{ID: cdr.RecordID(id, kind), Type: kind, CallID: id, SwitchID: r.SwitchID(), Owner: "owner-1",
			OccurredAt: at, Completeness: cdr.Complete, Caller: "caller-vn", Callee: "callee-vn"}
		if err := r.Append(ctx, rec); err != nil {
			t.Fatal(err)
		}
	}
	r.Close()
	now := time.Now().UTC().Add(2 * time.Minute)
	out, stdout := t.TempDir(), &bytes.Buffer{}
	from := now.Add(-24 * time.Hour).Format(time.RFC3339)
	if err := run([]string{"export", "-db", db, "-from", from, "-out", out, "-purge"}, stdout, io.Discard, now); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stdout.String(), "Exported 1 calls (2 records)") || !strings.Contains(stdout.String(), "Purged 1 exported calls; 0 changed") {
		t.Fatalf("output %q", stdout)
	}
	stdout.Reset()
	if err := run([]string{"count", "-db", db}, stdout, io.Discard, now); err != nil || strings.TrimSpace(stdout.String()) != `{"records":0}` {
		t.Fatalf("count %q, %v", stdout, err)
	}
	for _, args := range [][]string{{}, {"export", "-db", db, "-out", out}, {"purge", "-db", db}, {"count", "-db", db, "-purge"}, {"unknown"}} {
		if run(args, io.Discard, io.Discard, now) == nil {
			t.Fatalf("accepted %q", args)
		}
	}
	if run([]string{"count", "-db", filepath.Join(out, "absent.sqlite")}, io.Discard, io.Discard, now) == nil {
		t.Fatal("counted a missing database")
	}
}
