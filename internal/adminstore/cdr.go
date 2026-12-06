package adminstore

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/alpenlogic/number-five/internal/cdr"
)

// The SQLite CDR store shares the administrative database and its backup.
// Records are immutable: a retry of a stored record is accepted; a different
// record under the same ID, a second termination for a call, or a record
// naming a different owner, switch or parties for the call is a conflict.

func when(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return t.UTC().Format(time.RFC3339Nano)
}

func parsed(s sql.NullString) time.Time {
	if !s.Valid {
		return time.Time{}
	}
	t, _ := time.Parse(time.RFC3339Nano, s.String)
	return t
}

func optional(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func (r *Registry) Append(ctx context.Context, rec cdr.Record) error {
	if rec.Validate() != nil {
		return cdr.ErrInvalid
	}
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	digest := rec.Digest()
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return cdr.ErrUnavailable
	}
	defer tx.Rollback()
	var stored string
	switch err := tx.QueryRowContext(ctx, "SELECT digest FROM cdr_records WHERE record_id=?", rec.ID).Scan(&stored); {
	case err == nil && stored == digest:
		return nil // an identical retry
	case err == nil:
		return cdr.ErrConflict
	case !errors.Is(err, sql.ErrNoRows):
		return cdr.ErrUnavailable
	}
	// A call's identity is fixed by its first record: every later record
	// must name the same owner, switch and parties.
	var owner, switchID, caller, callee string
	switch err := tx.QueryRowContext(ctx, "SELECT owner_instance, switch_id, caller, callee FROM cdr_records WHERE call_id=? LIMIT 1", rec.CallID).Scan(&owner, &switchID, &caller, &callee); {
	case err == nil && (owner != rec.Owner || switchID != rec.SwitchID || caller != rec.Caller || callee != rec.Callee):
		return cdr.ErrConflict
	case err != nil && !errors.Is(err, sql.ErrNoRows):
		return cdr.ErrUnavailable
	}
	var messages, bytes, errs any
	if t := rec.Totals; t != nil {
		messages, bytes = t.Messages, t.PayloadBytes
		if t.ProtocolErrors != nil {
			errs = *t.ProtocolErrors
		}
	}
	_, err = tx.ExecContext(ctx, "INSERT INTO cdr_records VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)",
		rec.ID, rec.CallID, string(rec.Type), rec.SwitchID, rec.Owner,
		when(rec.OccurredAt), time.Now().UTC().Format(time.RFC3339Nano), when(rec.ReconciledAt),
		string(rec.Completeness), rec.Caller, rec.Callee,
		when(rec.SetupAt), when(rec.EstablishedAt), when(rec.EndedAt), optional(rec.Outcome),
		messages, bytes, errs, digest)
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			return cdr.ErrConflict // the call already has a termination
		}
		return cdr.ErrUnavailable
	}
	for i, c := range rec.Connections {
		if _, err := tx.ExecContext(ctx, "INSERT INTO cdr_connections VALUES(?,?,?,?,?,?,?,?)",
			rec.ID, i, c.VN, optional(c.ConnectionID), optional(c.BridgedBy), when(c.JoinedAt), when(c.LeftAt), optional(c.Reason)); err != nil {
			return cdr.ErrUnavailable
		}
	}
	if tx.Commit() != nil {
		return cdr.ErrUnavailable
	}
	return nil
}

func (r *Registry) CallRecords(ctx context.Context, callID string) ([]cdr.Record, error) {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	rows, err := r.db.QueryContext(ctx, `SELECT record_id, record_type, switch_id, owner_instance, occurred_at, recorded_at,
 reconciled_at, completeness, caller, callee, setup_at, established_at, ended_at, outcome,
 message_count, payload_bytes, protocol_error_count FROM cdr_records WHERE call_id=? ORDER BY rowid`, callID)
	if err != nil {
		return nil, cdr.ErrUnavailable
	}
	defer rows.Close()
	out := []cdr.Record{}
	for rows.Next() {
		rec := cdr.Record{CallID: callID}
		var kind, completeness string
		var occurred, recorded, reconciled, setup, established, ended, outcome sql.NullString
		var messages, bytes, errs sql.NullInt64
		if rows.Scan(&rec.ID, &kind, &rec.SwitchID, &rec.Owner, &occurred, &recorded, &reconciled, &completeness,
			&rec.Caller, &rec.Callee, &setup, &established, &ended, &outcome, &messages, &bytes, &errs) != nil {
			return nil, cdr.ErrUnavailable
		}
		rec.Type, rec.Completeness, rec.Outcome = cdr.Type(kind), cdr.Completeness(completeness), outcome.String
		rec.OccurredAt, rec.RecordedAt, rec.ReconciledAt = parsed(occurred), parsed(recorded), parsed(reconciled)
		rec.SetupAt, rec.EstablishedAt, rec.EndedAt = parsed(setup), parsed(established), parsed(ended)
		if messages.Valid {
			rec.Totals = &cdr.Totals{Messages: messages.Int64, PayloadBytes: bytes.Int64}
			if errs.Valid {
				rec.Totals.ProtocolErrors = &errs.Int64
			}
		}
		out = append(out, rec)
	}
	if rows.Err() != nil {
		return nil, cdr.ErrUnavailable
	}
	rows.Close()
	for i := range out {
		connections, err := r.connections(ctx, out[i].ID)
		if err != nil {
			return nil, err
		}
		out[i].Connections = connections
	}
	return out, nil
}

func (r *Registry) connections(ctx context.Context, recordID string) ([]cdr.Connection, error) {
	rows, err := r.db.QueryContext(ctx, "SELECT vn, connection_id, bridged_by, joined_at, left_at, reason FROM cdr_connections WHERE record_id=? ORDER BY ordinal", recordID)
	if err != nil {
		return nil, cdr.ErrUnavailable
	}
	defer rows.Close()
	var out []cdr.Connection
	for rows.Next() {
		var c cdr.Connection
		var connection, bridgedBy, joined, left, reason sql.NullString
		if rows.Scan(&c.VN, &connection, &bridgedBy, &joined, &left, &reason) != nil {
			return nil, cdr.ErrUnavailable
		}
		c.ConnectionID, c.BridgedBy, c.Reason = connection.String, bridgedBy.String, reason.String
		c.JoinedAt, c.LeftAt = parsed(joined), parsed(left)
		out = append(out, c)
	}
	if rows.Err() != nil {
		return nil, cdr.ErrUnavailable
	}
	return out, nil
}

func (r *Registry) Unterminated(ctx context.Context, excludeOwner, after string, limit int) ([]string, error) {
	if limit <= 0 || limit > 1000 {
		return nil, cdr.ErrInvalid
	}
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	rows, err := r.db.QueryContext(ctx, `SELECT DISTINCT call_id FROM cdr_records AS r
 WHERE owner_instance<>? AND call_id>? AND NOT EXISTS
 (SELECT 1 FROM cdr_records AS t WHERE t.call_id=r.call_id AND t.record_type='termination')
 ORDER BY call_id LIMIT ?`, excludeOwner, after, limit)
	if err != nil {
		return nil, cdr.ErrUnavailable
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var id string
		if rows.Scan(&id) != nil {
			return nil, cdr.ErrUnavailable
		}
		out = append(out, id)
	}
	if rows.Err() != nil {
		return nil, cdr.ErrUnavailable
	}
	return out, nil
}

// TerminatedCalls returns, in Call ID order after after, up to limit Call
// IDs whose termination was recorded at or after from and before to. Calls
// without a termination are never selected, so they stay for reconciliation.
func (r *Registry) TerminatedCalls(ctx context.Context, from, to time.Time, after string, limit int) ([]string, error) {
	if limit <= 0 || limit > 1000 || !from.Before(to) {
		return nil, cdr.ErrInvalid
	}
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	// Stored times are RFC 3339 text of varying precision, which does not
	// sort as text, and julianday keeps only about a millisecond. It narrows
	// the candidates with a second's margin; the exact nanosecond comparison
	// is made here.
	margin := time.Second
	out := []string{}
	for len(out) < limit {
		rows, err := r.db.QueryContext(ctx, `SELECT call_id, recorded_at FROM cdr_records WHERE record_type='termination'
 AND julianday(recorded_at)>=julianday(?) AND julianday(recorded_at)<julianday(?) AND call_id>?
 ORDER BY call_id LIMIT ?`, when(from.Add(-margin)), when(to.Add(margin)), after, limit)
		if err != nil {
			return nil, cdr.ErrUnavailable
		}
		n := 0
		for rows.Next() {
			var id, recorded string
			if rows.Scan(&id, &recorded) != nil {
				rows.Close()
				return nil, cdr.ErrUnavailable
			}
			n, after = n+1, id
			at, err := time.Parse(time.RFC3339Nano, recorded)
			if err != nil {
				rows.Close()
				return nil, cdr.ErrUnavailable
			}
			if !at.Before(from) && at.Before(to) && len(out) < limit {
				out = append(out, id)
			}
		}
		if rows.Close() != nil || rows.Err() != nil {
			return nil, cdr.ErrUnavailable
		}
		if n < limit {
			break // no more candidates
		}
	}
	return out, nil
}

// PurgeCall deletes a terminated call's records only if they are still
// exactly want, record ID to digest. Otherwise, such as when a record arrived
// after the export read the call, it deletes nothing and reports false, so a
// purge never leaves part of a call or deletes what was not exported.
func (r *Registry) PurgeCall(ctx context.Context, callID string, want map[string]string) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return false, cdr.ErrUnavailable
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, "SELECT record_id, record_type, digest FROM cdr_records WHERE call_id=?", callID)
	if err != nil {
		return false, cdr.ErrUnavailable
	}
	stored, terminated := map[string]string{}, false
	for rows.Next() {
		var id, kind, digest string
		if rows.Scan(&id, &kind, &digest) != nil {
			rows.Close()
			return false, cdr.ErrUnavailable
		}
		stored[id], terminated = digest, terminated || kind == string(cdr.Termination)
	}
	if rows.Close() != nil || rows.Err() != nil {
		return false, cdr.ErrUnavailable
	}
	if !terminated || len(stored) != len(want) {
		return false, nil
	}
	for id, digest := range want {
		if stored[id] != digest {
			return false, nil
		}
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM cdr_connections WHERE record_id IN (SELECT record_id FROM cdr_records WHERE call_id=?)", callID); err != nil {
		return false, cdr.ErrUnavailable
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM cdr_records WHERE call_id=?", callID); err != nil {
		return false, cdr.ErrUnavailable
	}
	if tx.Commit() != nil {
		return false, cdr.ErrUnavailable
	}
	return true, nil
}

// CDRCount is the number of stored CDRs, for the size warning.
func (r *Registry) CDRCount(ctx context.Context) (int64, error) {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	var n int64
	if r.db.QueryRowContext(ctx, "SELECT count(*) FROM cdr_records").Scan(&n) != nil {
		return 0, cdr.ErrUnavailable
	}
	return n, nil
}

var _ cdr.Store = (*Registry)(nil)
var _ cdr.Archive = (*Registry)(nil)
