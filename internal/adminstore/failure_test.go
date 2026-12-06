package adminstore

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// An open failure names SQLite's result class, never the driver's text:
// no path, SQL or file contents.
func TestOpenFailuresNameTheirClassOnly(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "admin.sqlite")
	if err := os.WriteFile(path, []byte(strings.Repeat("not a database; secret-ish bytes ", 512)), 0600); err != nil {
		t.Fatal(err)
	}
	for name, open := range map[string]func() error{
		"Open":        func() error { _, err := Open(ctx, Config{Path: path}); return err },
		"OpenCurrent": func() error { _, err := OpenCurrent(ctx, path); return err },
	} {
		err := open()
		if err == nil {
			t.Fatalf("%s opened garbage", name)
		}
		msg := err.Error()
		if !strings.HasPrefix(msg, "administrative database is corrupt or unavailable") || !strings.Contains(msg, "(SQLite NOTADB, result code 26)") {
			t.Fatalf("%s: %q", name, msg)
		}
		for _, leak := range []string{dir, "SELECT", "pragma", "secret-ish", "file is not a database"} {
			if strings.Contains(msg, leak) {
				t.Fatalf("%s leaks %q: %q", name, leak, msg)
			}
		}
	}
}

func TestALockedDatabaseSaysSo(t *testing.T) {
	path := filepath.Join(t.TempDir(), "admin.sqlite")
	openTest(t, path).Close()
	holder, err := sql.Open("sqlite", dsn(path, "rw"))
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Close()
	conn, err := holder.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, "BEGIN EXCLUSIVE"); err != nil {
		t.Fatal(err)
	}
	defer conn.ExecContext(ctx, "ROLLBACK")
	short, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
	defer cancel()
	_, err = Open(short, Config{Path: path})
	if err == nil {
		t.Fatal("opened a database another connection holds exclusively")
	}
	t.Log(err)
	if msg := err.Error(); !strings.Contains(msg, "(SQLite BUSY") && !strings.Contains(msg, "(SQLite LOCKED") && !strings.Contains(msg, "(timed out)") {
		t.Fatalf("a lock is not identified: %q", msg)
	}
}
