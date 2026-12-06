package adminstore

import (
	"context"
	"database/sql"
	"time"

	"github.com/alpenlogic/number-five/internal/address"
	"github.com/alpenlogic/number-five/internal/calls"
	"github.com/alpenlogic/number-five/internal/identity"
)

// ActiveCallLimit returns the provisioned number of simultaneous calls for a
// known number; a number without one has the default. Unknown numbers report
// calls.ErrNotFound.
// Admission is enforced by the call engine, not here.
func (r *Registry) ActiveCallLimit(ctx context.Context, vn string) (int, error) {
	if ctx.Err() != nil {
		return 0, calls.ErrUnavailable
	}
	if !address.ValidVN(vn) {
		return 0, calls.ErrNotFound
	}
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	var limit sql.NullInt64
	var known bool
	err := r.db.QueryRowContext(ctx, "SELECT (SELECT max_active_calls FROM entitlements WHERE vn=?1), EXISTS(SELECT 1 FROM subscribers WHERE vn=?1)", vn).Scan(&limit, &known)
	if err != nil {
		return 0, calls.ErrUnavailable
	}
	if !known {
		return 0, calls.ErrNotFound
	}
	if limit.Valid {
		return int(limit.Int64), nil
	}
	return identity.DefaultActiveCallLimit, nil
}
