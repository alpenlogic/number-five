package rest

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/alpenlogic/number-five/internal/adminstore"
	"github.com/alpenlogic/number-five/internal/identity"
)

const (
	vnA = "d7q2m9x4d1f8a:00000000-0000-4000-8000-00000000000a"
	vnB = "d7q2m9x4d1f8a:00000000-0000-4000-8000-00000000000b"
)

var holder = identity.AccountDetails{FirstName: "Ada", LastName: "Lovelace", Email: "ada.private@example.org", Country: "GB", PostalCode: "SW1A 1AA"}

func newRegistry(t *testing.T) *adminstore.Registry {
	t.Helper()
	r, err := adminstore.Open(context.Background(), adminstore.Config{Path: filepath.Join(t.TempDir(), "admin.sqlite")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Close() })
	return r
}

func newAccount(t *testing.T, r *adminstore.Registry) identity.Account {
	t.Helper()
	a, err := r.CreateAccount(context.Background(), holder)
	if err != nil {
		t.Fatal(err)
	}
	return a
}
