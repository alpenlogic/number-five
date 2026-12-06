package migration

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	_ "modernc.org/sqlite"
)

// transient files are recreated by the programs that use them and are never
// copied: locks, sockets, PID files and SQLite's side files (the database
// itself is copied whole through SQLite, below).
func transient(name string) bool {
	for _, suffix := range []string{".lock", ".pid", ".sock", ".sqlite-wal", ".sqlite-shm", ".sqlite-journal"} {
		if strings.HasSuffix(name, suffix) {
			return true
		}
	}
	return false
}

// checkPrivate refuses a folder another user owns or can write: copying it
// could pick up or widen someone else's files.
func checkPrivate(dir string) error {
	st, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	sys, ok := st.Sys().(*syscall.Stat_t)
	if !st.IsDir() || !ok || int(sys.Uid) != os.Getuid() || st.Mode().Perm()&0022 != 0 {
		return fmt.Errorf("%s must be a folder you own that no one else can write", dir)
	}
	return nil
}

// copyTree copies root r's old folder into dst, an empty folder. It
// follows no links and refuses anything but folders and regular files;
// sockets and transient files are skipped. Modes and modification times
// are kept. SQLite databases (*.sqlite) are copied with VACUUM INTO, which
// reads one consistent snapshot including the write-ahead log.
func copyTree(r Root, dst string) (files int, err error) {
	if err := checkPrivate(r.Old); err != nil {
		return 0, err
	}
	type dirMeta struct {
		path string
		mode fs.FileMode
		mod  time.Time
	}
	var dirs []dirMeta
	err = filepath.WalkDir(r.Old, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(r.Old, p)
		if rel == Marker || rel == stamp {
			return nil
		}
		out := filepath.Join(dst, rel)
		if to, ok := r.Files[rel]; ok {
			out = filepath.Join(dst, to)
		}
		st, err := os.Lstat(p)
		if err != nil {
			return err
		}
		switch {
		case st.IsDir():
			if rel != "." {
				if err := os.Mkdir(out, 0700); err != nil {
					return err
				}
			}
			dirs = append(dirs, dirMeta{out, st.Mode().Perm(), st.ModTime()})
		case st.Mode()&fs.ModeSocket != 0 || transient(d.Name()) && st.Mode().IsRegular():
		case st.Mode().IsRegular() && strings.HasSuffix(d.Name(), ".sqlite"):
			if err := copyDatabase(p, out); err != nil {
				return fmt.Errorf("%s: %w", p, err)
			}
			if err := os.Chmod(out, st.Mode().Perm()); err != nil {
				return err
			}
			files++
		case st.Mode().IsRegular():
			if err := copyFile(p, out, st); err != nil {
				return err
			}
			files++
		default:
			return fmt.Errorf("%s is a link or special file; move it out of the way and run 5xb-migrate again", p)
		}
		return nil
	})
	if err != nil {
		return files, err
	}
	// Folders last, deepest first, so writing their contents does not
	// change the times just set.
	for i := len(dirs) - 1; i >= 0; i-- {
		if err := os.Chmod(dirs[i].path, dirs[i].mode); err != nil {
			return files, err
		}
		if err := os.Chtimes(dirs[i].path, dirs[i].mod, dirs[i].mod); err != nil {
			return files, err
		}
	}
	return files, nil
}

// copyFile copies one regular file without following a link, checking the
// file it opened is the one it examined.
func copyFile(src, dst string, st fs.FileInfo) error {
	fd, err := syscall.Open(src, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		return fmt.Errorf("cannot open %s: %w", src, err)
	}
	in := os.NewFile(uintptr(fd), src)
	defer in.Close()
	opened, err := in.Stat()
	if err != nil || !os.SameFile(opened, st) {
		return fmt.Errorf("%s changed while it was being copied", src)
	}
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	n, err := io.Copy(out, in)
	if err == nil && n != opened.Size() {
		err = fmt.Errorf("%s changed size while it was being copied", src)
	}
	err = errors.Join(err, out.Sync(), out.Close())
	if err != nil {
		return err
	}
	if err := os.Chmod(dst, st.Mode().Perm()); err != nil {
		return err
	}
	return os.Chtimes(dst, st.ModTime(), st.ModTime())
}

// copyDatabase writes a consistent copy of the SQLite database src to dst
// and checks that it holds the same tables, rows, schema version and
// application ID.
func copyDatabase(src, dst string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	from, err := openDB(src, "ro")
	if err != nil {
		return err
	}
	defer from.Close()
	if _, err := from.ExecContext(ctx, "VACUUM INTO ?", dst); err != nil {
		return fmt.Errorf("cannot copy the database: %w", err)
	}
	to, err := openDB(dst, "ro")
	if err != nil {
		return err
	}
	defer to.Close()
	var ok string
	if err := to.QueryRowContext(ctx, "PRAGMA integrity_check").Scan(&ok); err != nil || ok != "ok" {
		return errors.New("the copied database fails its integrity check")
	}
	a, err := dbSummary(ctx, from)
	if err != nil {
		return err
	}
	b, err := dbSummary(ctx, to)
	if err != nil {
		return err
	}
	if a != b {
		return errors.New("the copied database differs from the original")
	}
	return nil
}

func openDB(path, mode string) (*sql.DB, error) {
	u := url.URL{Scheme: "file", Path: path, RawQuery: "mode=" + mode + "&_pragma=busy_timeout(5000)"}
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	return db, nil
}

// dbSummary describes a database's header numbers and every table's row count.
func dbSummary(ctx context.Context, db *sql.DB) (string, error) {
	var app, version int
	if err := db.QueryRowContext(ctx, "SELECT (SELECT application_id FROM pragma_application_id()), (SELECT user_version FROM pragma_user_version())").Scan(&app, &version); err != nil {
		return "", fmt.Errorf("cannot read the database: %w", err)
	}
	rows, err := db.QueryContext(ctx, "SELECT name FROM sqlite_master WHERE type='table' ORDER BY name")
	if err != nil {
		return "", err
	}
	var tables []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			rows.Close()
			return "", err
		}
		tables = append(tables, name)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return "", err
	}
	summary := fmt.Sprintf("app=%d version=%d", app, version)
	for _, t := range tables {
		var n int64
		if err := db.QueryRowContext(ctx, `SELECT count(*) FROM "`+strings.ReplaceAll(t, `"`, `""`)+`"`).Scan(&n); err != nil {
			return "", err
		}
		summary += fmt.Sprintf(" %s=%d", t, n)
	}
	return summary, nil
}

// switchID reads the database's switch ID.
func switchID(path string) (string, error) {
	db, err := openDB(path, "ro")
	if err != nil {
		return "", err
	}
	defer db.Close()
	var id string
	if err := db.QueryRow("SELECT switch_id FROM service_metadata WHERE singleton=1").Scan(&id); err != nil {
		return "", errors.New("the database has no switch ID")
	}
	return id, nil
}
