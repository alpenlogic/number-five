package adminstore

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alpenlogic/number-five/internal/address"
	"github.com/alpenlogic/number-five/internal/cdr"
)

// v3Schema is schema 3 as it was deployed, before CDRs.
const v3Schema = `
CREATE TABLE service_metadata (
 singleton INTEGER PRIMARY KEY CHECK(singleton=1), schema_version INTEGER NOT NULL CHECK(schema_version=3),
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
`

const (
	v3SwitchID   = "d7q2m9x4d1f8a"
	v3Credential = "number-credential"
)

var v3VN = address.VN(v3SwitchID, "00000000-0000-4000-8000-000000000042")

// writeV3 creates a populated schema 3 database at path.
func writeV3(t *testing.T, path string) {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	for _, stmt := range []string{
		v3Schema,
		fmt.Sprintf("INSERT INTO service_metadata VALUES(1,3,'%s','%s')", v3SwitchID, now),
		fmt.Sprintf("INSERT INTO accounts VALUES('acct-0000000000001','%s','Ada','Lovelace','ada@example.org','GB','SW1A 1AA','%s')", hashOf("account-credential"), now),
		fmt.Sprintf("INSERT INTO subscribers VALUES('%s','acct-0000000000001','%s','Test one','%s')", v3VN, hashOf(v3Credential), now),
		fmt.Sprintf("INSERT INTO entitlements VALUES('%s',3)", v3VN),
		fmt.Sprintf("PRAGMA application_id=%d; PRAGMA user_version=3", applicationID),
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
}

func backups(t *testing.T, path string) []string {
	t.Helper()
	found, err := filepath.Glob(path + ".pre-v4-*")
	if err != nil {
		t.Fatal(err)
	}
	return found
}

func TestSchema3IsMigratedInPlaceKeepingTheRegistry(t *testing.T) {
	path := filepath.Join(t.TempDir(), "admin.sqlite")
	writeV3(t, path)
	r := openTest(t, path)
	if r.SwitchID() != v3SwitchID {
		t.Fatalf("switch ID %q after migration", r.SwitchID())
	}
	if vn, err := r.ResolveCredential(ctx, v3Credential); err != nil || vn != v3VN {
		t.Fatalf("number credential after migration: %q, %v", vn, err)
	}
	if limit, err := r.ActiveCallLimit(ctx, v3VN); err != nil || limit != 3 {
		t.Fatalf("provisioned limit after migration: %d, %v", limit, err)
	}
	if _, err := r.Enroll(ctx, "account-credential", "Test two"); err != nil {
		t.Fatalf("enrolling under a migrated account: %v", err)
	}
	if err := r.Append(ctx, attempt(callID(1), "owner-1")); err != nil {
		t.Fatal(err)
	}
	var version, recorded int
	r.db.QueryRow("PRAGMA user_version").Scan(&version)
	r.db.QueryRow("SELECT schema_version FROM service_metadata").Scan(&recorded)
	if version != 4 || recorded != 4 {
		t.Fatalf("schema %d / metadata %d after migration", version, recorded)
	}
	// The earlier state is kept exactly, privately, and only once.
	kept := backups(t, path)
	if len(kept) != 1 {
		t.Fatalf("backups %v", kept)
	}
	if info, err := os.Stat(kept[0]); err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("backup mode %v, %v", info.Mode().Perm(), err)
	}
	old, err := sql.Open("sqlite", "file:"+kept[0])
	if err != nil {
		t.Fatal(err)
	}
	defer old.Close()
	var oldVersion, subscribers int
	old.QueryRow("PRAGMA user_version").Scan(&oldVersion)
	old.QueryRow("SELECT count(*) FROM subscribers").Scan(&subscribers)
	if oldVersion != 3 || subscribers != 1 {
		t.Fatalf("backup is schema %d with %d subscribers", oldVersion, subscribers)
	}
	r.Close()
	again := openTest(t, path)
	if again.SwitchID() != v3SwitchID || len(backups(t, path)) != 1 {
		t.Fatal("reopening a migrated database changed it or copied it again")
	}
}

func TestConcurrentOpenersMigrateOnce(t *testing.T) {
	path := filepath.Join(t.TempDir(), "admin.sqlite")
	writeV3(t, path)
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			r, err := Open(ctx, Config{Path: path})
			if err != nil {
				t.Error(err)
				return
			}
			if r.SwitchID() != v3SwitchID {
				t.Errorf("switch ID %q", r.SwitchID())
			}
			r.Close()
		})
	}
	wg.Wait()
	r := openTest(t, path)
	if vn, err := r.ResolveCredential(ctx, v3Credential); err != nil || vn != v3VN {
		t.Fatalf("credential after concurrent migration: %q, %v", vn, err)
	}
}

func callID(n int) string { return fmt.Sprintf("%032x", n) }

var t0 = time.Date(2026, 10, 29, 1, 0, 0, 0, time.UTC)

func attempt(id, owner string) cdr.Record {
	return cdr.Record{ID: cdr.RecordID(id, cdr.Attempt), Type: cdr.Attempt, CallID: id, SwitchID: v3SwitchID, Owner: owner,
		OccurredAt: t0, Completeness: cdr.Complete, Caller: "caller-vn", Callee: "callee-vn"}
}

func termination(id, owner string) cdr.Record {
	r := attempt(id, owner)
	r.ID, r.Type = cdr.RecordID(id, cdr.Termination), cdr.Termination
	r.OccurredAt, r.SetupAt, r.EstablishedAt, r.EndedAt = t0.Add(time.Minute), t0, t0.Add(time.Second), t0.Add(time.Minute)
	r.Outcome = "hangup"
	r.Connections = []cdr.Connection{
		{VN: "caller-vn", ConnectionID: "c1", JoinedAt: t0, LeftAt: t0.Add(time.Minute)},
		{VN: "bridged-vn", ConnectionID: "c2", BridgedBy: "caller-vn", JoinedAt: t0.Add(2 * time.Second), LeftAt: t0.Add(30 * time.Second), Reason: "disconnected"},
	}
	r.Totals = &cdr.Totals{Messages: 4, PayloadBytes: 120}
	return r
}

func TestCDRsAreIdempotentImmutableAndDurable(t *testing.T) {
	path := filepath.Join(t.TempDir(), "admin.sqlite")
	r := openTest(t, path)
	id := callID(7)
	end := termination(id, "owner-1")
	for _, rec := range []cdr.Record{attempt(id, "owner-1"), end, end} {
		if err := r.Append(ctx, rec); err != nil {
			t.Fatalf("append %s: %v", rec.Type, err)
		}
	}
	changed := end
	changed.Outcome = "lease_expired"
	if err := r.Append(ctx, changed); !errors.Is(err, cdr.ErrConflict) {
		t.Fatalf("conflicting retry = %v", err)
	}
	bad := attempt(id, "owner-1")
	bad.ID = "elsewhere"
	if err := r.Append(ctx, bad); !errors.Is(err, cdr.ErrInvalid) {
		t.Fatalf("mismatched record ID = %v", err)
	}
	r.Close()
	got, err := openTest(t, path).CallRecords(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Type != cdr.Attempt || got[1].Type != cdr.Termination {
		t.Fatalf("records after reopen: %+v", got)
	}
	if got[1].Digest() != end.Digest() || got[1].RecordedAt.IsZero() {
		t.Fatalf("termination round trip changed it: %+v", got[1])
	}
	if len(got[1].Connections) != 2 || got[1].Connections[1].BridgedBy != "caller-vn" || got[1].Totals.PayloadBytes != 120 || got[1].Totals.ProtocolErrors != nil {
		t.Fatalf("termination facts %+v", got[1])
	}
}

func TestACallHasOneTermination(t *testing.T) {
	r := openTest(t, filepath.Join(t.TempDir(), "admin.sqlite"))
	id := callID(9)
	if err := r.Append(ctx, termination(id, "owner-1")); err != nil {
		t.Fatal(err)
	}
	// A reconciliation for an already terminated call never adds a second
	// summary: the stored termination keeps precedence.
	lost := termination(id, "owner-1")
	lost.Outcome, lost.Completeness, lost.ReconciledAt = cdr.OwnerLost, cdr.Unknown, t0.Add(time.Hour)
	lost.Connections, lost.Totals, lost.EndedAt = nil, nil, time.Time{}
	if err := r.Append(ctx, lost); !errors.Is(err, cdr.ErrConflict) {
		t.Fatalf("second termination = %v", err)
	}
}

func TestUnterminatedCallsArePagedByOwner(t *testing.T) {
	r := openTest(t, filepath.Join(t.TempDir(), "admin.sqlite"))
	for n := 1; n <= 5; n++ {
		if err := r.Append(ctx, attempt(callID(n), "old-owner")); err != nil {
			t.Fatal(err)
		}
	}
	if err := r.Append(ctx, termination(callID(2), "old-owner")); err != nil {
		t.Fatal(err)
	}
	if err := r.Append(ctx, attempt(callID(6), "current-owner")); err != nil {
		t.Fatal(err)
	}
	var all []string
	after := ""
	for {
		page, err := r.Unterminated(ctx, "current-owner", after, 2)
		if err != nil {
			t.Fatal(err)
		}
		if len(page) == 0 {
			break
		}
		all = append(all, page...)
		after = page[len(page)-1]
	}
	if strings.Join(all, ",") != strings.Join([]string{callID(1), callID(3), callID(4), callID(5)}, ",") {
		t.Fatalf("unterminated %v", all)
	}
	if _, err := r.Unterminated(ctx, "current-owner", "", 0); !errors.Is(err, cdr.ErrInvalid) {
		t.Fatalf("unbounded page = %v", err)
	}
}

func TestOneRuntimeOwnerAtATime(t *testing.T) {
	path := filepath.Join(t.TempDir(), "fresh", "install", "admin.sqlite")
	first, err := AcquireRuntimeOwner(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := AcquireRuntimeOwner(path); !errors.Is(err, ErrOwned) {
		t.Fatalf("second owner = %v", err)
	}
	// Provisioning tools open the database without taking ownership.
	openTest(t, path)
	if err := first.Release(); err != nil {
		t.Fatal(err)
	}
	next, err := AcquireRuntimeOwner(path)
	if err != nil {
		t.Fatalf("owner after release: %v", err)
	}
	next.Release()
}

func TestReconciliationAgainstSQLite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "admin.sqlite")
	r := openTest(t, path)
	for n := 1; n <= 5; n++ {
		if err := r.Append(ctx, attempt(callID(n), "crashed-owner")); err != nil {
			t.Fatal(err)
		}
	}
	if err := r.Append(ctx, termination(callID(3), "crashed-owner")); err != nil {
		t.Fatal(err)
	}
	now := t0.Add(time.Hour)
	if n, err := cdr.Reconcile(ctx, r, "new-owner", now, 2); err != nil || n != 4 {
		t.Fatalf("reconciled %d, %v", n, err)
	}
	got, err := r.CallRecords(ctx, callID(1))
	if err != nil || len(got) != 2 || got[1].Outcome != cdr.OwnerLost || !got[1].ReconciledAt.Equal(now) || !got[1].EndedAt.IsZero() {
		t.Fatalf("records %+v, %v", got, err)
	}
	if kept, _ := r.CallRecords(ctx, callID(3)); kept[1].Outcome != "hangup" {
		t.Fatalf("terminated call changed: %+v", kept[1])
	}
	if open, _ := r.Unterminated(ctx, "new-owner", "", 10); len(open) != 0 {
		t.Fatalf("still open %v", open)
	}
}

func TestACallsIdentityIsFixedByItsFirstRecord(t *testing.T) {
	r := openTest(t, filepath.Join(t.TempDir(), "admin.sqlite"))
	id := callID(91)
	if err := r.Append(ctx, attempt(id, "owner-one")); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*cdr.Record){
		"owner":  func(rec *cdr.Record) { rec.Owner = "owner-two" },
		"switch": func(rec *cdr.Record) { rec.SwitchID = "k7q2m9x4d1f8a" },
		"caller": func(rec *cdr.Record) { rec.Caller = "another-caller" },
		"callee": func(rec *cdr.Record) { rec.Callee = "another-callee" },
	} {
		next := attempt(id, "owner-one")
		next.ID, next.Type = cdr.RecordID(id, cdr.Establishment), cdr.Establishment
		change(&next)
		if err := r.Append(ctx, next); !errors.Is(err, cdr.ErrConflict) {
			t.Errorf("an establishment with a different %s = %v", name, err)
		}
	}
	same := attempt(id, "owner-one")
	same.ID, same.Type = cdr.RecordID(id, cdr.Establishment), cdr.Establishment
	if err := r.Append(ctx, same); err != nil {
		t.Fatalf("a consistent establishment: %v", err)
	}
	// Reconciliation keeps the original owner, so it is consistent too.
	if n, err := cdr.Reconcile(ctx, r, "owner-three", t0, 10); err != nil || n != 1 {
		t.Fatalf("reconciled %d, %v", n, err)
	}
}

func TestConcurrentMigrationKeepsOnlySchema3Copies(t *testing.T) {
	for round := range 5 {
		path := filepath.Join(t.TempDir(), "admin.sqlite")
		writeV3(t, path)
		var wg sync.WaitGroup
		for range 8 {
			wg.Go(func() {
				r, err := Open(ctx, Config{Path: path})
				if err != nil {
					t.Error(err)
					return
				}
				r.Close()
			})
		}
		wg.Wait()
		kept := backups(t, path)
		if len(kept) == 0 {
			t.Fatalf("round %d: no pre-migration copy kept", round)
		}
		for _, copy := range kept {
			db, err := sql.Open("sqlite", "file:"+copy+"?mode=ro")
			if err != nil {
				t.Fatal(err)
			}
			var version int
			db.QueryRow("PRAGMA user_version").Scan(&version)
			db.Close()
			if version != 3 {
				t.Fatalf("round %d: %s is schema %d, not a pre-v4 copy", round, copy, version)
			}
		}
	}
}
