// Package adminstore supplies the embedded administrative backend. Alternative
// implementer backends, including a future DynamoDB adapter, implement identity.Store.
// This database contains no call content, contact bodies or endpoint secrets.
package adminstore

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
	"unicode"

	"github.com/alpenlogic/number-five/internal/address"
	"github.com/alpenlogic/number-five/internal/calls"
	"github.com/alpenlogic/number-five/internal/identity"
	"modernc.org/sqlite"
)

const applicationID = 0x56535731 // VSW1

// schemaVersion 4 adds metadata-only CDRs to schema 3, UUID addressing with
// accounts. A version 3 database is migrated in place, additively: its
// registry rows are kept as they are. Versions 1 and 2 held demonstration
// 001-NNNN numbers; they are refused, never migrated.
const schemaVersion = 4

const schema = `
CREATE TABLE service_metadata (
 singleton INTEGER PRIMARY KEY CHECK(singleton=1), schema_version INTEGER NOT NULL CHECK(schema_version=4),
 switch_id TEXT NOT NULL CHECK(length(switch_id)=13), created_at TEXT NOT NULL
) STRICT;
CREATE TABLE accounts (
 account_number TEXT PRIMARY KEY CHECK(length(account_number)=18 AND account_number GLOB 'acct-*'),
 credential_hash TEXT NOT NULL UNIQUE CHECK(length(credential_hash)=64 AND credential_hash NOT GLOB '*[^0-9a-f]*'),
 first_name TEXT NOT NULL CHECK(length(first_name) BETWEEN 1 AND 128),
 last_name TEXT NOT NULL CHECK(length(last_name) BETWEEN 1 AND 128),
 email TEXT NOT NULL CHECK(length(email) BETWEEN 3 AND 254),
 country TEXT NOT NULL CHECK(length(country)=2 AND country NOT GLOB '*[^A-Z]*'),
 postal_code TEXT NOT NULL CHECK(length(postal_code) BETWEEN 1 AND 16),
 created_at TEXT NOT NULL
) STRICT;
CREATE TABLE subscribers (
 vn TEXT PRIMARY KEY CHECK(length(vn)=50),
 account_number TEXT NOT NULL REFERENCES accounts(account_number),
 credential_hash TEXT NOT NULL UNIQUE CHECK(length(credential_hash)=64 AND credential_hash NOT GLOB '*[^0-9a-f]*'),
 name TEXT NOT NULL CHECK(length(CAST(name AS BLOB)) BETWEEN 1 AND 128),
 created_at TEXT NOT NULL
) STRICT;
CREATE INDEX subscribers_by_account ON subscribers(account_number);
CREATE TABLE entitlements (
 vn TEXT PRIMARY KEY REFERENCES subscribers(vn),
 max_active_calls INTEGER NOT NULL CHECK(max_active_calls>=1)
) STRICT;
` + cdrSchema

// cdrSchema holds typed, metadata-only call records: no payload, message or
// per-message column exists. A call has at most one termination record.
const cdrSchema = `
CREATE TABLE cdr_records (
 record_id TEXT PRIMARY KEY CHECK(length(record_id) BETWEEN 34 AND 64),
 call_id TEXT NOT NULL CHECK(length(call_id)=32),
 record_type TEXT NOT NULL CHECK(record_type IN ('attempt','establishment','termination')),
 switch_id TEXT NOT NULL, owner_instance TEXT NOT NULL,
 occurred_at TEXT, recorded_at TEXT NOT NULL, reconciled_at TEXT,
 completeness TEXT NOT NULL CHECK(completeness IN ('complete','partial','unknown')),
 caller TEXT NOT NULL, callee TEXT NOT NULL,
 setup_at TEXT, established_at TEXT, ended_at TEXT, outcome TEXT,
 message_count INTEGER CHECK(message_count>=0),
 payload_bytes INTEGER CHECK(payload_bytes>=0),
 protocol_error_count INTEGER CHECK(protocol_error_count>=0),
 digest TEXT NOT NULL CHECK(length(digest)=64)
) STRICT;
CREATE INDEX cdr_records_by_call ON cdr_records(call_id);
CREATE UNIQUE INDEX cdr_one_termination ON cdr_records(call_id) WHERE record_type='termination';
CREATE TABLE cdr_connections (
 record_id TEXT NOT NULL REFERENCES cdr_records(record_id),
 ordinal INTEGER NOT NULL CHECK(ordinal BETWEEN 0 AND 255),
 vn TEXT NOT NULL, connection_id TEXT, bridged_by TEXT,
 joined_at TEXT, left_at TEXT, reason TEXT,
 PRIMARY KEY(record_id, ordinal)
) STRICT;
`

// migrateV3 adds the CDR tables to a schema 3 database inside the caller's
// transaction. service_metadata is rebuilt only to accept the new version;
// its switch ID and creation time are copied unchanged.
const migrateV3 = `
CREATE TABLE service_metadata_v4 (
 singleton INTEGER PRIMARY KEY CHECK(singleton=1), schema_version INTEGER NOT NULL CHECK(schema_version=4),
 switch_id TEXT NOT NULL CHECK(length(switch_id)=13), created_at TEXT NOT NULL
) STRICT;
INSERT INTO service_metadata_v4 SELECT singleton,4,switch_id,created_at FROM service_metadata WHERE schema_version=3;
DROP TABLE service_metadata;
ALTER TABLE service_metadata_v4 RENAME TO service_metadata;
` + cdrSchema

// ErrFreshStartRequired refuses a database from the earlier 001-NNNN
// numbering. It is left exactly as found.
var ErrFreshStartRequired = errors.New("administrative database is from an earlier 5XB numbering scheme (001-NNNN); archive it and remove it to start fresh with UUID addressing")

type Config struct {
	Backend string `json:"backend"`
	Path    string `json:"path,omitempty"`
}

type Registry struct {
	db       *sql.DB
	path     string
	switchID string
	// maxNumbers, when positive, bounds enrolled numbers (a distributed
	// build's license cap).
	maxNumbers atomic.Int64
}

// SetNumberLimit bounds the numbers enrollment may reach; zero is none.
// Numbers already enrolled beyond it keep working.
func (r *Registry) SetNumberLimit(n int) { r.maxNumbers.Store(int64(n)) }

// NumberCount is how many numbers are enrolled.
func (r *Registry) NumberCount(ctx context.Context) (int64, error) {
	var n int64
	if err := r.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM subscribers").Scan(&n); err != nil {
		return 0, calls.ErrUnavailable
	}
	return n, nil
}

// OpenCurrent opens an existing database already at the current schema, for
// administrative tools run beside a switch. It never creates, migrates or
// bootstraps one: the switch itself does that when it starts. The handle it
// validates is the one it returns.
func OpenCurrent(ctx context.Context, path string) (*Registry, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	if info, err := os.Lstat(abs); err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
		return nil, errors.New("administrative database not found")
	}
	// mode=rw opens an existing file only; SQLite never creates it.
	db, err := sql.Open("sqlite", dsn(abs, "rw"))
	if err != nil {
		return nil, errors.New("cannot open administrative database")
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	r := &Registry{db: db, path: abs}
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	var app, version, recorded int
	err = db.QueryRowContext(ctx, "SELECT (SELECT application_id FROM pragma_application_id()), (SELECT user_version FROM pragma_user_version())").Scan(&app, &version)
	if err != nil {
		db.Close()
		return nil, failure("administrative database is corrupt or unavailable", err)
	}
	if app != applicationID || version != schemaVersion {
		db.Close()
		return nil, fmt.Errorf("administrative database is not at schema %d; start the switch once to migrate it", schemaVersion)
	}
	if db.QueryRowContext(ctx, "SELECT schema_version,switch_id FROM service_metadata WHERE singleton=1").Scan(&recorded, &r.switchID) != nil || recorded != schemaVersion || !address.ValidID(r.switchID) {
		db.Close()
		return nil, errors.New("administrative metadata is incompatible")
	}
	return r, nil
}

// dsn is the administrative database's connection string. mode "rw" opens
// an existing file only; empty also creates one.
func dsn(path, mode string) string {
	u := url.URL{Scheme: "file", Path: path}
	q := u.Query()
	if mode != "" {
		q.Set("mode", mode)
	}
	q.Set("_txlock", "immediate")
	q.Add("_pragma", "busy_timeout(5000)")
	q.Add("_pragma", "synchronous(FULL)")
	q.Add("_pragma", "foreign_keys(ON)")
	u.RawQuery = q.Encode()
	return u.String()
}

// Open bootstraps a fresh database or validates the existing one. A database
// from an earlier numbering scheme is refused unmodified: development
// switches move to UUID addressing by archiving it and starting fresh.
func Open(ctx context.Context, cfg Config) (*Registry, error) {
	if cfg.Path == "" || cfg.Path == ":memory:" {
		return nil, errors.New("SQLite requires a persistent administrative file path")
	}
	path, err := filepath.Abs(cfg.Path)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return nil, errors.New("cannot create administrative directory")
	}
	fd, err := syscall.Open(path, syscall.O_CREAT|syscall.O_RDWR|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0600)
	if err != nil {
		return nil, errors.New("cannot open private administrative database")
	}
	f := os.NewFile(uintptr(fd), "administrative-database")
	err = errors.Join(f.Chmod(0600), f.Close())
	if err != nil {
		return nil, errors.New("cannot protect administrative database")
	}
	db, err := sql.Open("sqlite", dsn(path, ""))
	if err != nil {
		return nil, errors.New("cannot configure SQLite administration")
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	r := &Registry{db: db, path: path}
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	if err := r.initialize(ctx); err != nil {
		db.Close()
		return nil, err
	}
	return r, nil
}

func (r *Registry) initialize(ctx context.Context) error {
	// One statement reads one snapshot, so a concurrent initializer's commit
	// cannot fall between these reads and make our own database look foreign.
	var app, version, tables int
	if err := r.db.QueryRowContext(ctx, "SELECT (SELECT application_id FROM pragma_application_id()), (SELECT user_version FROM pragma_user_version()), (SELECT count(*) FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%')").Scan(&app, &version, &tables); err != nil {
		return failure("administrative database is corrupt or unavailable", err)
	}
	if app == applicationID && (version == 1 || version == 2) {
		return ErrFreshStartRequired
	}
	if app != 0 && app != applicationID || version > schemaVersion {
		return errors.New("unsupported administrative database schema")
	}
	if app == 0 && tables != 0 {
		return errors.New("refusing to use an unrelated SQLite database")
	}
	if err := enableWAL(ctx, r.db); err != nil {
		return failure("administrative WAL mode unavailable", err)
	}
	if app == applicationID && version == 3 {
		if err := r.backupBeforeMigration(ctx); err != nil {
			return err
		}
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return failure("administrative database is busy or unavailable", err)
	}
	defer tx.Rollback()
	if err := tx.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
		return failure("cannot inspect administrative schema", err)
	}
	if version == 1 || version == 2 {
		return ErrFreshStartRequired
	}
	if version == 0 {
		if tx.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%'").Scan(&tables) != nil || tables != 0 {
			return errors.New("refusing to use an unrelated SQLite database")
		}
		if _, err := tx.ExecContext(ctx, schema); err != nil {
			return errors.New("cannot initialize administrative schema")
		}
		id, err := address.NewSwitchID()
		if err != nil {
			return errors.New("cannot create switch identity")
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO service_metadata VALUES(1,?,?,?)", schemaVersion, id, time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
			return errors.New("cannot persist switch metadata")
		}
		if _, err := tx.ExecContext(ctx, fmt.Sprintf("PRAGMA application_id=%d; PRAGMA user_version=%d", applicationID, schemaVersion)); err != nil {
			return errors.New("cannot persist administrative schema version")
		}
		version = schemaVersion
	}
	if version == 3 {
		var rows int
		if tx.QueryRowContext(ctx, "SELECT count(*) FROM service_metadata WHERE schema_version=3").Scan(&rows) != nil || rows != 1 {
			return errors.New("administrative metadata is incompatible")
		}
		if _, err := tx.ExecContext(ctx, migrateV3); err != nil {
			return errors.New("cannot migrate administrative schema to version 4")
		}
		if _, err := tx.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version=%d", schemaVersion)); err != nil {
			return errors.New("cannot persist administrative schema version")
		}
		version = schemaVersion
	}
	if version != schemaVersion {
		return errors.New("unsupported administrative schema version")
	}
	var recorded int
	if tx.QueryRowContext(ctx, "SELECT schema_version,switch_id FROM service_metadata WHERE singleton=1").Scan(&recorded, &r.switchID) != nil || recorded != schemaVersion || !address.ValidID(r.switchID) {
		return errors.New("administrative metadata is incompatible")
	}
	if err := tx.Commit(); err != nil {
		return failure("cannot commit administrative initialization", err)
	}
	var integrity string
	if err := r.db.QueryRowContext(ctx, "PRAGMA quick_check").Scan(&integrity); err != nil || integrity != "ok" {
		return failure("administrative database integrity check failed", err)
	}
	return nil
}

// backupBeforeMigration copies a schema 3 database to a private sibling
// file before it is migrated, so the operator keeps the exact earlier state.
// Concurrent openers may each copy it, under distinct names; a copy taken
// after another opener already migrated is not a pre-v4 copy and is removed.
// Whichever opener migrates copied the database before its own migration,
// so a schema 3 copy always remains.
func (r *Registry) backupBeforeMigration(ctx context.Context) error {
	var suffix [6]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		return errors.New("cannot name pre-migration administrative backup")
	}
	path := r.path + ".pre-v4-" + time.Now().UTC().Format("20060102T150405Z") + "-" + hex.EncodeToString(suffix[:])
	fd, err := syscall.Open(path, syscall.O_CREAT|syscall.O_EXCL|syscall.O_RDWR|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0600)
	if err != nil {
		return errors.New("cannot create pre-migration administrative backup")
	}
	syscall.Close(fd)
	if _, err := r.db.ExecContext(ctx, "VACUUM INTO ?", path); err != nil {
		os.Remove(path)
		return errors.New("cannot write pre-migration administrative backup")
	}
	copied, err := sql.Open("sqlite", (&url.URL{Scheme: "file", Path: path, RawQuery: "mode=ro"}).String())
	if err != nil {
		os.Remove(path)
		return errors.New("cannot check pre-migration administrative backup")
	}
	defer copied.Close()
	var version int
	if copied.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version) != nil {
		os.Remove(path)
		return errors.New("cannot check pre-migration administrative backup")
	}
	if version != 3 {
		copied.Close()
		os.Remove(path) // another opener migrated first and kept its own copy
	}
	return nil
}

// sqliteResults names SQLite's primary result codes.
var sqliteResults = map[int]string{1: "ERROR", 2: "INTERNAL", 3: "PERM", 4: "ABORT", 5: "BUSY", 6: "LOCKED", 7: "NOMEM",
	8: "READONLY", 9: "INTERRUPT", 10: "IOERR", 11: "CORRUPT", 12: "NOTFOUND", 13: "FULL", 14: "CANTOPEN", 15: "PROTOCOL",
	16: "EMPTY", 17: "SCHEMA", 18: "TOOBIG", 19: "CONSTRAINT", 20: "MISMATCH", 21: "MISUSE", 22: "NOLFS", 23: "AUTH",
	24: "FORMAT", 25: "RANGE", 26: "NOTADB"}

// failure is an administrative store error that names its cause's class,
// so an operator can tell a lock from a permission or corruption problem.
// It reports only SQLite's result code, never the driver's message, which
// can carry SQL, paths or values.
func failure(message string, cause error) error {
	var e *sqlite.Error
	switch {
	case errors.As(cause, &e):
		code := e.Code()
		name := sqliteResults[code&0xff]
		if name == "" {
			name = "UNKNOWN"
		}
		return fmt.Errorf("%s (SQLite %s, result code %d)", message, name, code)
	case errors.Is(cause, context.DeadlineExceeded):
		return errors.New(message + " (timed out)")
	case errors.Is(cause, context.Canceled):
		return errors.New(message + " (cancelled)")
	}
	return errors.New(message)
}

// enableWAL retries while a concurrent opener holds the database: changing the
// journal mode does not wait on busy_timeout. ctx bounds the wait.
func enableWAL(ctx context.Context, db *sql.DB) error {
	for {
		var mode string
		if db.QueryRowContext(ctx, "PRAGMA journal_mode=WAL").Scan(&mode) == nil && mode == "wal" {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(10 * time.Millisecond):
		}
	}
}

var (
	countryPattern = regexp.MustCompile(`^[A-Z]{2}$`)
	postalPattern  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9 -]{0,15}$`)
)

// text trims s and accepts it if it is nonempty, at most max bytes and free
// of control characters.
func text(s string, max int) (string, bool) {
	s = strings.TrimSpace(s)
	if s == "" || len(s) > max || strings.IndexFunc(s, unicode.IsControl) >= 0 {
		return "", false
	}
	return s, true
}

// validEmail is a format check only; verification is not implemented.
func validEmail(s string) bool {
	local, domain, ok := strings.Cut(s, "@")
	return ok && len(s) <= 254 && local != "" && len(local) <= 64 && !strings.ContainsAny(s, " \t") &&
		!strings.Contains(domain, "@") && strings.Contains(domain, ".") && !strings.HasPrefix(domain, ".") && !strings.HasSuffix(domain, ".")
}

// normalize validates an account holder's details. Errors never echo them.
func normalize(d identity.AccountDetails) (identity.AccountDetails, bool) {
	var ok1, ok2, ok3 bool
	d.FirstName, ok1 = text(d.FirstName, 128)
	d.LastName, ok2 = text(d.LastName, 128)
	d.PostalCode, ok3 = text(d.PostalCode, 16)
	d.Email = strings.TrimSpace(d.Email)
	d.Country = strings.ToUpper(strings.TrimSpace(d.Country))
	return d, ok1 && ok2 && ok3 && validEmail(d.Email) && countryPattern.MatchString(d.Country) && postalPattern.MatchString(d.PostalCode)
}

// newCredential returns a random bearer secret and its stored hash.
func newCredential() (string, string, error) {
	var secret [32]byte
	if _, err := rand.Read(secret[:]); err != nil {
		return "", "", err
	}
	credential := hex.EncodeToString(secret[:])
	digest := sha256.Sum256([]byte(credential))
	return credential, hex.EncodeToString(digest[:]), nil
}

func hashOf(credential string) string {
	digest := sha256.Sum256([]byte(credential))
	return hex.EncodeToString(digest[:])
}

func (r *Registry) CreateAccount(ctx context.Context, details identity.AccountDetails) (identity.Account, error) {
	details, ok := normalize(details)
	if !ok {
		return identity.Account{}, calls.ErrInvalid
	}
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	number, err := address.NewAccountNumber()
	if err != nil {
		return identity.Account{}, calls.ErrUnavailable
	}
	credential, hash, err := newCredential()
	if err != nil {
		return identity.Account{}, calls.ErrUnavailable
	}
	created := time.Now().UTC()
	if _, err := r.db.ExecContext(ctx, "INSERT INTO accounts VALUES(?,?,?,?,?,?,?,?)", number, hash, details.FirstName, details.LastName, details.Email, details.Country, details.PostalCode, created.Format(time.RFC3339Nano)); err != nil {
		return identity.Account{}, calls.ErrUnavailable
	}
	return identity.Account{AccountNumber: number, Credential: credential, CreatedAt: created}, nil
}

func (r *Registry) Enroll(ctx context.Context, accountCredential, name string) (identity.Registration, error) {
	if strings.TrimSpace(name) == "" {
		generated, err := address.GenerateName()
		if err != nil {
			return identity.Registration{}, calls.ErrUnavailable
		}
		name = generated
	}
	name, ok := text(name, 128)
	if !ok {
		return identity.Registration{}, calls.ErrInvalid
	}
	if accountCredential == "" {
		return identity.Registration{}, calls.ErrForbidden
	}
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	subscriber, err := address.NewSubscriber()
	if err != nil {
		return identity.Registration{}, calls.ErrUnavailable
	}
	credential, hash, err := newCredential()
	if err != nil {
		return identity.Registration{}, calls.ErrUnavailable
	}
	vn := address.VN(r.switchID, subscriber)
	created := time.Now().UTC()
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return identity.Registration{}, calls.ErrUnavailable
	}
	defer tx.Rollback()
	var account string
	err = tx.QueryRowContext(ctx, "SELECT account_number FROM accounts WHERE credential_hash=?", hashOf(accountCredential)).Scan(&account)
	if errors.Is(err, sql.ErrNoRows) {
		return identity.Registration{}, calls.ErrForbidden
	}
	if err != nil {
		return identity.Registration{}, calls.ErrUnavailable
	}
	if limit := r.maxNumbers.Load(); limit > 0 {
		var n int64
		if tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM subscribers").Scan(&n) != nil {
			return identity.Registration{}, calls.ErrUnavailable
		}
		if n >= limit {
			return identity.Registration{}, calls.ErrNumberLimit
		}
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO subscribers VALUES(?,?,?,?,?)", vn, account, hash, name, created.Format(time.RFC3339Nano)); err != nil {
		return identity.Registration{}, calls.ErrUnavailable
	}
	if tx.Commit() != nil {
		return identity.Registration{}, calls.ErrUnavailable
	}
	return identity.Registration{VN: vn, Credential: credential, Name: name, CreatedAt: created}, nil
}

func (r *Registry) ResolveCredential(ctx context.Context, credential string) (string, error) {
	if credential == "" {
		return "", nil
	}
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	var vn string
	err := r.db.QueryRowContext(ctx, "SELECT vn FROM subscribers WHERE credential_hash=?", hashOf(credential)).Scan(&vn)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", calls.ErrUnavailable
	}
	return vn, nil
}

func (r *Registry) KnownNumber(ctx context.Context, vn string) (bool, error) {
	if !address.ValidVN(vn) {
		return false, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	var exists bool
	if r.db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM subscribers WHERE vn=?)", vn).Scan(&exists) != nil {
		return false, calls.ErrUnavailable
	}
	return exists, nil
}

func (r *Registry) DisplayName(ctx context.Context, vn string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	var name string
	err := r.db.QueryRowContext(ctx, "SELECT name FROM subscribers WHERE vn=?", vn).Scan(&name)
	if errors.Is(err, sql.ErrNoRows) {
		return "", calls.ErrNotFound
	}
	if err != nil {
		return "", calls.ErrUnavailable
	}
	return name, nil
}

func (r *Registry) SwitchID() string { return r.switchID }
func (r *Registry) Close() error     { return r.db.Close() }

var _ identity.Store = (*Registry)(nil)
