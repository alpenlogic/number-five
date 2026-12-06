package cdr

import (
	"context"
	"errors"
	"time"
)

// Reconcile terminates, as owner_lost, every recorded call whose owner is an
// instance other than current and that has no termination. The caller must
// hold the runtime ownership lock: that is what establishes those owners
// have exited. It rebuilds accounting only, never a call. Facts the dead
// owner never recorded stay unknown: the end time, duration, intervals and
// totals.
//
// It pages through the store and stops at the first outage, returning how
// many calls it terminated; a later start resumes where the records still
// show no termination. A termination stored meanwhile keeps precedence.
func Reconcile(ctx context.Context, store Store, current string, now time.Time, pageSize int) (int, error) {
	done, after := 0, ""
	for {
		page, err := store.Unterminated(ctx, current, after, pageSize)
		if err != nil {
			return done, err
		}
		if len(page) == 0 {
			return done, nil
		}
		for _, id := range page {
			after = id
			records, err := store.CallRecords(ctx, id)
			if err != nil {
				return done, err
			}
			if len(records) == 0 {
				continue
			}
			r := lost(records, now)
			switch err := store.Append(ctx, r); {
			case err == nil:
				done++
			case errors.Is(err, ErrConflict):
				// Terminated meanwhile; that record stands.
			default:
				return done, err
			}
		}
	}
}

// lost is the owner_lost termination built from a call's earlier records.
func lost(records []Record, now time.Time) Record {
	first := records[0]
	r := Record{ID: RecordID(first.CallID, Termination), Type: Termination, CallID: first.CallID, SwitchID: first.SwitchID,
		Owner: first.Owner, ReconciledAt: now, Completeness: Unknown, Caller: first.Caller, Callee: first.Callee, Outcome: OwnerLost}
	for _, prior := range records {
		switch prior.Type {
		case Attempt:
			r.SetupAt = prior.OccurredAt
		case Establishment:
			r.EstablishedAt = prior.OccurredAt
		}
	}
	return r
}
