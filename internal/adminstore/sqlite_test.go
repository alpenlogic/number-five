package adminstore

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"testing"

	"github.com/alpenlogic/number-five/internal/address"
	"github.com/alpenlogic/number-five/internal/calls"
	"github.com/alpenlogic/number-five/internal/identity"
)

var ctx = context.Background()

func openTest(t *testing.T, path string) *Registry {
	t.Helper()
	r, err := Open(ctx, Config{Path: path})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Close() })
	return r
}

var holder = identity.AccountDetails{FirstName: "Ada", LastName: "Lovelace", Email: "ada@example.org", Country: "gb", PostalCode: "SW1A 1AA"}

func account(t *testing.T, r *Registry) identity.Account {
	t.Helper()
	a, err := r.CreateAccount(ctx, holder)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func TestSwitchIDIsGeneratedOncePersistedAndShared(t *testing.T) {
	path := filepath.Join(t.TempDir(), "admin.sqlite")
	var wg sync.WaitGroup
	ids := make(chan string, 8)
	for range 8 {
		wg.Go(func() {
			r, err := Open(ctx, Config{Path: path})
			if err != nil {
				t.Error(err)
				return
			}
			ids <- r.SwitchID()
			r.Close()
		})
	}
	wg.Wait()
	close(ids)
	first := ""
	for id := range ids {
		if !address.ValidID(id) {
			t.Fatalf("switch ID %q is not canonical", id)
		}
		if first == "" {
			first = id
		}
		if id != first {
			t.Fatal("concurrent first opens created different switch IDs")
		}
	}
	if again := openTest(t, path).SwitchID(); again != first {
		t.Fatal("switch ID changed on reopen")
	}
}

func TestAccountDetailsAreValidatedAndNormalized(t *testing.T) {
	r := openTest(t, filepath.Join(t.TempDir(), "admin.sqlite"))
	a := account(t, r)
	if !address.ValidAccountNumber(a.AccountNumber) || len(a.Credential) != 64 {
		t.Fatalf("account = %q / %d-char credential", a.AccountNumber, len(a.Credential))
	}
	var country, postal string
	r.db.QueryRow("SELECT country, postal_code FROM accounts WHERE account_number=?", a.AccountNumber).Scan(&country, &postal)
	if country != "GB" || postal != "SW1A 1AA" {
		t.Fatalf("stored %q %q; want normalized GB and the postal code as given", country, postal)
	}
	for name, change := range map[string]func(*identity.AccountDetails){
		"empty first name": func(d *identity.AccountDetails) { d.FirstName = " " },
		"empty last name":  func(d *identity.AccountDetails) { d.LastName = "" },
		"control in name":  func(d *identity.AccountDetails) { d.FirstName = "A\nda" },
		"no at sign":       func(d *identity.AccountDetails) { d.Email = "ada.example.org" },
		"no domain dot":    func(d *identity.AccountDetails) { d.Email = "ada@localhost" },
		"two at signs":     func(d *identity.AccountDetails) { d.Email = "a@b@example.org" },
		"country length":   func(d *identity.AccountDetails) { d.Country = "GBR" },
		"country digits":   func(d *identity.AccountDetails) { d.Country = "1A" },
		"postal empty":     func(d *identity.AccountDetails) { d.PostalCode = "" },
		"postal symbols":   func(d *identity.AccountDetails) { d.PostalCode = "<script>" },
		"postal too long":  func(d *identity.AccountDetails) { d.PostalCode = "12345678901234567" },
	} {
		d := holder
		change(&d)
		if _, err := r.CreateAccount(ctx, d); !errors.Is(err, calls.ErrInvalid) {
			t.Errorf("%s: %v; want ErrInvalid", name, err)
		}
	}
	var n int
	r.db.QueryRow("SELECT count(*) FROM accounts").Scan(&n)
	if n != 1 {
		t.Fatalf("%d accounts stored; rejected details must store nothing", n)
	}
}

func TestEnrollmentUnderAnAccount(t *testing.T) {
	r := openTest(t, filepath.Join(t.TempDir(), "admin.sqlite"))
	a := account(t, r)
	if _, err := r.Enroll(ctx, "wrong", "x"); !errors.Is(err, calls.ErrForbidden) {
		t.Fatalf("enroll with a wrong account credential = %v; want ErrForbidden", err)
	}
	named, err := r.Enroll(ctx, a.Credential, "  Claude Code  ")
	if err != nil {
		t.Fatal(err)
	}
	generated, err := r.Enroll(ctx, a.Credential, "")
	if err != nil {
		t.Fatal(err)
	}
	switchID, _, ok := address.ParseVN(named.VN)
	if !ok || switchID != r.SwitchID() || named.Name != "Claude Code" {
		t.Fatalf("enrolled %+v", named)
	}
	if !regexp.MustCompile(`^[a-z]+-[a-z]+-[0-9]{4}$`).MatchString(generated.Name) {
		t.Fatalf("generated name %q", generated.Name)
	}
	if named.VN == generated.VN || named.Credential == generated.Credential {
		t.Fatal("two enrollments share a number or credential")
	}
	for _, reg := range []identity.Registration{named, generated} {
		if vn, err := r.ResolveCredential(ctx, reg.Credential); err != nil || vn != reg.VN {
			t.Fatalf("credential resolves to %q, %v", vn, err)
		}
		if known, _ := r.KnownNumber(ctx, reg.VN); !known {
			t.Fatal("enrolled number unknown")
		}
		if name, _ := r.DisplayName(ctx, reg.VN); name != reg.Name {
			t.Fatalf("display name %q; want %q", name, reg.Name)
		}
		if limit, err := r.ActiveCallLimit(ctx, reg.VN); err != nil || limit != identity.DefaultActiveCallLimit {
			t.Fatalf("limit %d, %v", limit, err)
		}
	}
	// The account credential manages the account; it is not a number's.
	if vn, err := r.ResolveCredential(ctx, a.Credential); err != nil || vn != "" {
		t.Fatalf("account credential resolved to number %q", vn)
	}
	for _, name := range []string{"bad\x00name", string(make([]byte, 129))} {
		if _, err := r.Enroll(ctx, a.Credential, name); !errors.Is(err, calls.ErrInvalid) {
			t.Errorf("enroll name %q = %v; want ErrInvalid", name[:3], err)
		}
	}
	unknown := address.VN(r.SwitchID(), "7a1e4c92-3b5f-4d6a-8e20-9f1c7b3a5d48")
	for _, vn := range []string{unknown, "001-0001", ""} {
		if known, err := r.KnownNumber(ctx, vn); known || err != nil {
			t.Errorf("KnownNumber(%q) = %v, %v", vn, known, err)
		}
		if _, err := r.ActiveCallLimit(ctx, vn); !errors.Is(err, calls.ErrNotFound) {
			t.Errorf("ActiveCallLimit(%q) = %v", vn, err)
		}
		if _, err := r.DisplayName(ctx, vn); !errors.Is(err, calls.ErrNotFound) {
			t.Errorf("DisplayName(%q) = %v", vn, err)
		}
	}
}

func TestConcurrentEnrollmentsAreUniqueAndPersist(t *testing.T) {
	path := filepath.Join(t.TempDir(), "admin.sqlite")
	r := openTest(t, path)
	a := account(t, r)
	var mu sync.Mutex
	vns := map[string]string{}
	var wg sync.WaitGroup
	for range 32 {
		wg.Go(func() {
			reg, err := r.Enroll(ctx, a.Credential, "")
			if err != nil {
				t.Error(err)
				return
			}
			mu.Lock()
			vns[reg.VN] = reg.Credential
			mu.Unlock()
		})
	}
	wg.Wait()
	if len(vns) != 32 {
		t.Fatalf("%d distinct numbers from 32 enrollments", len(vns))
	}
	r.Close()
	reopened := openTest(t, path)
	for vn, credential := range vns {
		if got, _ := reopened.ResolveCredential(ctx, credential); got != vn {
			t.Fatal("enrollment lost across reopen")
		}
	}
}

func TestProvisionedLimitsPersist(t *testing.T) {
	path := filepath.Join(t.TempDir(), "admin.sqlite")
	r := openTest(t, path)
	reg, _ := r.Enroll(ctx, account(t, r).Credential, "")
	if _, err := r.db.Exec("INSERT INTO entitlements VALUES(?,3)", reg.VN); err != nil {
		t.Fatal(err)
	}
	r.Close()
	if limit, err := openTest(t, path).ActiveCallLimit(ctx, reg.VN); err != nil || limit != 3 {
		t.Fatalf("limit %d, %v; want the provisioned 3", limit, err)
	}
}

// TestEarlierNumberingDatabaseIsRefusedUnmodified: a schema 1 or 2 database
// (001-NNNN numbers) is never migrated or changed; it must be archived.
func TestEarlierNumberingDatabaseIsRefusedUnmodified(t *testing.T) {
	for _, version := range []int{1, 2} {
		path := filepath.Join(t.TempDir(), "admin.sqlite")
		db, err := sql.Open("sqlite", path)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec("CREATE TABLE subscribers(vn TEXT); INSERT INTO subscribers VALUES('001-0001')"); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec("PRAGMA application_id=1448302385; PRAGMA user_version=" + string(rune('0'+version))); err != nil {
			t.Fatal(err)
		}
		db.Close()
		before, _ := os.ReadFile(path)
		if _, err := Open(ctx, Config{Path: path}); !errors.Is(err, ErrFreshStartRequired) {
			t.Fatalf("schema %d: %v; want ErrFreshStartRequired", version, err)
		}
		if after, _ := os.ReadFile(path); !bytes.Equal(before, after) {
			t.Fatalf("schema %d database was modified", version)
		}
	}
}

func TestUnrelatedOrLinkedDatabasesAreRefused(t *testing.T) {
	dir := t.TempDir()
	foreign := filepath.Join(dir, "foreign.sqlite")
	db, _ := sql.Open("sqlite", foreign)
	db.Exec("CREATE TABLE notes(x TEXT)")
	db.Close()
	if _, err := Open(ctx, Config{Path: foreign}); err == nil {
		t.Fatal("opened an unrelated SQLite database")
	}
	link := filepath.Join(dir, "link.sqlite")
	os.Symlink(foreign, link)
	if _, err := Open(ctx, Config{Path: link}); err == nil {
		t.Fatal("followed a symlinked administrative database")
	}
	if _, err := Open(ctx, Config{Path: ":memory:"}); err == nil {
		t.Fatal("accepted an in-memory administrative database")
	}
}

func TestOutagesAreNotAuthenticationFailures(t *testing.T) {
	r, err := Open(ctx, Config{Path: filepath.Join(t.TempDir(), "admin.sqlite")})
	if err != nil {
		t.Fatal(err)
	}
	r.Close()
	if _, err := r.ResolveCredential(ctx, "anything"); !errors.Is(err, calls.ErrUnavailable) {
		t.Fatalf("closed store resolve = %v; want ErrUnavailable", err)
	}
	if _, err := r.Enroll(ctx, "anything", "x"); !errors.Is(err, calls.ErrUnavailable) {
		t.Fatalf("closed store enroll = %v; want ErrUnavailable", err)
	}
}
