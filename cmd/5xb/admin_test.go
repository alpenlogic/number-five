package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/alpenlogic/number-five/internal/adminstore"
)

func TestRegistryAuthoritySurvivesReopenAndRejectsAMissingDatabase(t *testing.T) {
	ctx := context.Background()
	cfg := adminstore.Config{Path: filepath.Join(t.TempDir(), "admin.sqlite")}
	first, err := openRegistry(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	id := first.SwitchID()
	first.Close()
	again, err := openRegistry(ctx, cfg)
	if err != nil || again.SwitchID() != id {
		t.Fatalf("reopen = %v; switch ID must persist", err)
	}
	again.Close()
	// A deleted database must not be silently replaced by an empty switch.
	for _, suffix := range []string{"", "-wal", "-shm"} {
		os.Remove(cfg.Path + suffix)
	}
	if _, err := openRegistry(ctx, cfg); err == nil || !strings.Contains(err.Error(), "refusing empty state") {
		t.Fatalf("missing database with an authority marker = %v; want refusal", err)
	}
}

func TestInvalidOrEarlierAuthorityMarkersFailClosed(t *testing.T) {
	for _, marker := range []string{
		`{"version":1,"switchUUID":"0b9f6c3e-5d2a-4f8e-9c71-2e4b8a6d1f03"}`, // earlier numbering
		`{"version":2,"switchId":"not-an-id"}`,
		`{"version":2,"switchId":"0000000000000","extra":1}`,
		"garbage",
	} {
		cfg := adminstore.Config{Path: filepath.Join(t.TempDir(), "admin.sqlite")}
		if err := os.WriteFile(authorityPath(cfg.Path), []byte(marker), 0600); err != nil {
			t.Fatal(err)
		}
		if r, err := openRegistry(context.Background(), cfg); err == nil {
			r.Close()
			t.Fatalf("accepted marker %s", marker)
		}
	}
}

func TestConcurrentRegistryOpensPublishOneAuthority(t *testing.T) {
	cfg := adminstore.Config{Path: filepath.Join(t.TempDir(), "admin.sqlite")}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			r, err := openRegistry(context.Background(), cfg)
			if err != nil {
				t.Error(err)
				return
			}
			r.Close()
		})
	}
	wg.Wait()
	authority, err := readAuthority(authorityPath(cfg.Path))
	if err != nil || authority == nil || authority.Version != 2 {
		t.Fatalf("authority %+v, %v", authority, err)
	}
}

func TestOnlySQLiteIsSupported(t *testing.T) {
	if _, err := openRegistry(context.Background(), adminstore.Config{Backend: "jsonl", Path: filepath.Join(t.TempDir(), "x")}); err == nil {
		t.Fatal("accepted the retired JSONL backend")
	}
}
