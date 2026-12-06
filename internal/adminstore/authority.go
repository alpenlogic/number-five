package adminstore

import (
	"context"
	"time"

	"github.com/alpenlogic/number-five/internal/address"
	"github.com/alpenlogic/number-five/internal/calls"
)

// AuthorityID identifies the durable logical registry, independently of its
// physical file location: the switch ID. It is not a credential.
func (r *Registry) AuthorityID(ctx context.Context) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	var id string
	if err := r.db.QueryRowContext(ctx, "SELECT switch_id FROM service_metadata WHERE singleton=1").Scan(&id); err != nil || !address.ValidID(id) {
		return "", calls.ErrUnavailable
	}
	return id, nil
}
