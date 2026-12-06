package cdr

import (
	"context"
	"errors"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

// memoryStore is an in-memory Store with the SQLite store's rules.
type memoryStore struct {
	mu      sync.Mutex
	records map[string][]Record
	down    bool
	appends int
}

func (m *memoryStore) Append(_ context.Context, r Record) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.down {
		return ErrUnavailable
	}
	if r.Validate() != nil {
		return ErrInvalid
	}
	for _, prior := range m.records[r.CallID] {
		if prior.ID == r.ID || prior.Type == Termination && r.Type == Termination {
			if prior.Digest() == r.Digest() {
				return nil
			}
			return ErrConflict
		}
	}
	if m.records == nil {
		m.records = map[string][]Record{}
	}
	m.records[r.CallID] = append(m.records[r.CallID], r)
	m.appends++
	return nil
}

func (m *memoryStore) CallRecords(_ context.Context, id string) ([]Record, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.down {
		return nil, ErrUnavailable
	}
	return append([]Record(nil), m.records[id]...), nil
}

func (m *memoryStore) Unterminated(_ context.Context, exclude, after string, limit int) ([]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.down {
		return nil, ErrUnavailable
	}
	ids := []string{}
	for id, rs := range m.records {
		terminated := false
		for _, r := range rs {
			terminated = terminated || r.Type == Termination
		}
		if !terminated && rs[0].Owner != exclude && id > after {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	if len(ids) > limit {
		ids = ids[:limit]
	}
	return ids, nil
}

func callNumbered(n int) string {
	return strings.Repeat("0", 30) + string("0123456789abcdef"[n/16]) + string("0123456789abcdef"[n%16])
}

func seed(m *memoryStore, n int, owner string, established bool) string {
	id := callNumbered(n)
	at := time.Date(2026, 10, 29, 1, 0, n, 0, time.UTC)
	a := Record{ID: RecordID(id, Attempt), Type: Attempt, CallID: id, SwitchID: "d7q2m9x4d1f8a", Owner: owner, OccurredAt: at, Completeness: Complete, Caller: "A", Callee: "B"}
	m.Append(context.Background(), a)
	if established {
		e := a
		e.ID, e.Type, e.OccurredAt = RecordID(id, Establishment), Establishment, at.Add(time.Second)
		m.Append(context.Background(), e)
	}
	return id
}

func TestReconcileTerminatesOnlyADeadOwnersOpenCalls(t *testing.T) {
	m := &memoryStore{}
	now := time.Date(2026, 10, 29, 2, 0, 0, 0, time.UTC)
	for n := range 7 {
		seed(m, n, "dead", n%2 == 0)
	}
	done := seed(m, 20, "dead", true)
	end := m.records[done][0]
	end.ID, end.Type, end.Outcome, end.EndedAt = RecordID(done, Termination), Termination, "hangup", now
	m.Append(context.Background(), end)
	mine := seed(m, 21, "current", true)
	n, err := Reconcile(context.Background(), m, "current", now, 3)
	if err != nil || n != 7 {
		t.Fatalf("reconciled %d, %v; want 7", n, err)
	}
	for id, rs := range m.records {
		last := rs[len(rs)-1]
		switch id {
		case done:
			if last.Outcome != "hangup" {
				t.Fatalf("an already terminated call was changed: %+v", last)
			}
		case mine:
			if last.Type == Termination {
				t.Fatal("the current owner's live call was reconciled")
			}
		default:
			if last.Type != Termination || last.Outcome != OwnerLost || last.Completeness != Unknown ||
				!last.ReconciledAt.Equal(now) || !last.EndedAt.IsZero() || last.Totals != nil || last.Owner != "dead" ||
				last.SetupAt.IsZero() || last.EstablishedAt.IsZero() != (len(rs) == 2) {
				t.Fatalf("reconciled termination %+v", last)
			}
		}
	}
	// Running again finds nothing more to do.
	if n, err := Reconcile(context.Background(), m, "current", now, 3); err != nil || n != 0 {
		t.Fatalf("second reconciliation %d, %v", n, err)
	}
}

func TestReconcileStopsAtAnOutage(t *testing.T) {
	m := &memoryStore{}
	seed(m, 1, "dead", false)
	m.down = true
	if _, err := Reconcile(context.Background(), m, "current", time.Now(), 10); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("reconcile during an outage = %v", err)
	}
	m.down = false
	if n, err := Reconcile(context.Background(), m, "current", time.Now(), 10); err != nil || n != 1 {
		t.Fatalf("after the outage: %d, %v", n, err)
	}
}
