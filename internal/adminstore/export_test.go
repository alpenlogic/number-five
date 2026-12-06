package adminstore

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alpenlogic/number-five/internal/cdr"
)

// recordedAt rewrites when a call's termination was recorded, to place it in
// or out of an export period.
func recordedAt(t *testing.T, r *Registry, id, at string) {
	t.Helper()
	if _, err := r.db.Exec("UPDATE cdr_records SET recorded_at=? WHERE call_id=? AND record_type='termination'", at, id); err != nil {
		t.Fatal(err)
	}
}

func exportFixture(t *testing.T) (*Registry, string) {
	t.Helper()
	r := openTest(t, filepath.Join(t.TempDir(), "admin.sqlite"))
	for n := 1; n <= 4; n++ {
		id := callID(n)
		for _, rec := range []cdr.Record{attempt(id, "owner-1"), termination(id, "owner-1")} {
			if n == 4 && rec.Type == cdr.Termination {
				continue // still open: never exported
			}
			rec.SwitchID = r.SwitchID()
			if err := r.Append(ctx, rec); err != nil {
				t.Fatal(err)
			}
		}
	}
	// Mixed precision on purpose: stored times do not sort as text.
	recordedAt(t, r, callID(1), "2026-10-29T02:00:00Z")
	recordedAt(t, r, callID(2), "2026-10-29T02:59:59.999999999Z")
	recordedAt(t, r, callID(3), "2026-10-29T03:00:00Z") // the next period
	return r, t.TempDir()
}

var (
	periodFrom = time.Date(2026, 10, 29, 2, 0, 0, 0, time.UTC)
	periodTo   = periodFrom.Add(time.Hour)
	exportNow  = periodTo.Add(time.Hour)
)

func TestAPeriodExportsWholeTerminatedCallsThenPurgesExactlyThem(t *testing.T) {
	r, dir := exportFixture(t)
	m, err := cdr.Export(ctx, r, r.SwitchID(), periodFrom, periodTo, dir, exportNow)
	if err != nil {
		t.Fatal(err)
	}
	if m.Calls != 2 || m.Records != 4 || m.SwitchID != r.SwitchID() {
		t.Fatalf("manifest %+v", m)
	}
	data, err := os.ReadFile(filepath.Join(dir, m.DataFile))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(data), "\n") != 4 || !strings.Contains(string(data), callID(1)) || strings.Contains(string(data), callID(3)) || strings.Contains(string(data), callID(4)) {
		t.Fatalf("data file selects the wrong calls:\n%s", data)
	}
	if strings.Contains(string(data), "0001-01-01") || !strings.Contains(string(data), `"reconciledAt":null`) || !strings.Contains(string(data), `"protocolErrors":null`) {
		t.Fatalf("unknown facts must be null, never zero values:\n%s", data)
	}
	manifest := filepath.Join(dir, cdr.ExportName(r.SwitchID(), periodFrom, periodTo)+".manifest.json")
	res, err := cdr.Purge(ctx, r, manifest)
	if err != nil || res.Purged != 2 || res.Skipped != 0 {
		t.Fatalf("purge %+v, %v", res, err)
	}
	for n, want := range map[int]int{1: 0, 2: 0, 3: 2, 4: 1} {
		got, err := r.CallRecords(ctx, callID(n))
		if err != nil || len(got) != want {
			t.Fatalf("call %d keeps %d records, want %d (%v)", n, len(got), want, err)
		}
	}
	var orphans int
	r.db.QueryRow("SELECT count(*) FROM cdr_connections WHERE record_id NOT IN (SELECT record_id FROM cdr_records)").Scan(&orphans)
	if orphans != 0 {
		t.Fatalf("%d connection rows outlived their records", orphans)
	}
	if n, err := r.CDRCount(ctx); err != nil || n != 3 {
		t.Fatalf("count %d, %v", n, err)
	}
	// The next period picks up call 3 and still leaves the open call.
	m, err = cdr.Export(ctx, r, r.SwitchID(), periodTo, exportNow, dir, exportNow)
	if err != nil || m.Calls != 1 {
		t.Fatalf("next period %+v, %v", m, err)
	}
}

func TestACallChangedAfterExportIsKeptWhole(t *testing.T) {
	r, dir := exportFixture(t)
	m, err := cdr.Export(ctx, r, r.SwitchID(), periodFrom, periodTo, dir, exportNow)
	if err != nil {
		t.Fatal(err)
	}
	late := attempt(callID(1), "owner-1")
	late.SwitchID = r.SwitchID()
	late.ID, late.Type = cdr.RecordID(callID(1), cdr.Establishment), cdr.Establishment
	if err := r.Append(ctx, late); err != nil {
		t.Fatal(err)
	}
	res, err := cdr.Purge(ctx, r, filepath.Join(dir, strings.TrimSuffix(m.DataFile, ".jsonl")+".manifest.json"))
	if err != nil || res.Purged != 1 || res.Skipped != 1 {
		t.Fatalf("purge %+v, %v", res, err)
	}
	if got, _ := r.CallRecords(ctx, callID(1)); len(got) != 3 {
		t.Fatalf("the changed call kept %d records, want all 3", len(got))
	}
}

func TestAnExportNeverReplacesFilesAndAPurgeChecksTheData(t *testing.T) {
	r, dir := exportFixture(t)
	m, err := cdr.Export(ctx, r, r.SwitchID(), periodFrom, periodTo, dir, exportNow)
	if err != nil {
		t.Fatal(err)
	}
	data := filepath.Join(dir, m.DataFile)
	before, _ := os.ReadFile(data)
	if _, err := cdr.Export(ctx, r, r.SwitchID(), periodFrom, periodTo, dir, exportNow); !errors.Is(err, cdr.ErrExists) {
		t.Fatalf("a second export of the period: %v", err)
	}
	if after, _ := os.ReadFile(data); string(after) != string(before) {
		t.Fatal("the existing export was changed")
	}
	if err := os.WriteFile(data, append(before, '\n'), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := cdr.Purge(ctx, r, strings.TrimSuffix(data, ".jsonl")+".manifest.json"); err == nil {
		t.Fatal("a purge trusted a data file that no longer matches its manifest")
	}
	if n, _ := r.CDRCount(ctx); n != 7 {
		t.Fatalf("records were purged anyway: %d left", n)
	}
	if left, _ := filepath.Glob(filepath.Join(dir, ".cdr-export-*")); len(left) != 0 {
		t.Fatalf("temporary files left: %v", left)
	}
	if _, err := cdr.Export(ctx, r, r.SwitchID(), periodFrom, exportNow.Add(time.Minute), t.TempDir(), exportNow); err == nil {
		t.Fatal("a period ending in the future was exported")
	}
}

func TestOpenCurrentNeverCreatesOrMigrates(t *testing.T) {
	dir := t.TempDir()
	missing := filepath.Join(dir, "missing.sqlite")
	if _, err := OpenCurrent(ctx, missing); err == nil {
		t.Fatal("opened a missing database")
	}
	if _, err := os.Lstat(missing); err == nil {
		t.Fatal("created a database")
	}
	old := filepath.Join(dir, "v3.sqlite")
	writeV3(t, old)
	if _, err := OpenCurrent(ctx, old); err == nil {
		t.Fatal("opened a schema 3 database")
	}
	if b := backups(t, old); len(b) != 0 {
		t.Fatalf("a migration started: %v", b)
	}
	current := filepath.Join(dir, "admin.sqlite")
	openTest(t, current).Close()
	r, err := OpenCurrent(ctx, current)
	if err != nil {
		t.Fatal(err)
	}
	r.Close()
}

// Probes from Codex's review of #57: an exact nanosecond period, and an
// archive transformed to keep only identities while its checksum is updated.
func TestAPeriodKeepsNanosecondBoundaries(t *testing.T) {
	r, _ := exportFixture(t)
	at, _ := time.Parse(time.RFC3339Nano, "2026-10-29T02:00:00.123456789Z")
	recordedAt(t, r, callID(1), at.Format(time.RFC3339Nano))
	for _, c := range []struct {
		from, to time.Time
		want     int
	}{
		{at, at.Add(time.Nanosecond), 1},
		{at.Add(-time.Nanosecond), at, 0},
		{at.Add(time.Nanosecond), at.Add(time.Second), 0},
	} {
		ids, err := r.TerminatedCalls(ctx, c.from, c.to, "", 500)
		if err != nil || len(ids) != c.want {
			t.Fatalf("[%s, %s): %v, %v; want %d", c.from.Format(time.RFC3339Nano), c.to.Format(time.RFC3339Nano), ids, err, c.want)
		}
	}
}

// rewrite replaces an export's data with transformed lines and updates the
// manifest's checksum and counts, as a careless tool might.
func rewrite(t *testing.T, r *Registry, dir string, m cdr.Manifest, transform func([]map[string]any) []map[string]any) string {
	t.Helper()
	path := filepath.Join(dir, m.DataFile)
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var lines []map[string]any
	for _, raw := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		var x map[string]any
		if json.Unmarshal([]byte(raw), &x) != nil {
			t.Fatal("bad fixture")
		}
		lines = append(lines, x)
	}
	lines = transform(lines)
	var out []byte
	calls := map[any]bool{}
	for _, l := range lines {
		row, _ := json.Marshal(l)
		out = append(append(out, row...), '\n')
		calls[l["callId"]] = true
	}
	if err := os.WriteFile(path, out, 0600); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(out)
	m.SHA256, m.Records, m.Calls = hex.EncodeToString(sum[:]), len(lines), len(calls)
	manifest := filepath.Join(dir, cdr.ExportName(r.SwitchID(), periodFrom, periodTo)+".manifest.json")
	j, _ := json.Marshal(m)
	if err := os.WriteFile(manifest, j, 0600); err != nil {
		t.Fatal(err)
	}
	return manifest
}

func TestAPurgeValidatesTheWholeArchiveFirst(t *testing.T) {
	for name, c := range map[string]struct {
		transform func([]map[string]any) []map[string]any
		refused   bool // nothing purged, with an error
	}{
		"identities only": {func(ls []map[string]any) []map[string]any {
			for i, l := range ls {
				ls[i] = map[string]any{"recordId": l["recordId"], "callId": l["callId"], "digest": l["digest"]}
			}
			return ls
		}, true},
		"a fact changed": {func(ls []map[string]any) []map[string]any {
			ls[0]["caller"] = "someone-else"
			return ls
		}, true},
		"a call split up": {func(ls []map[string]any) []map[string]any {
			return []map[string]any{ls[0], ls[2], ls[1], ls[3]}
		}, true},
		"calls out of order": {func(ls []map[string]any) []map[string]any {
			return []map[string]any{ls[2], ls[3], ls[0], ls[1]}
		}, true},
		"an overlong line": {func(ls []map[string]any) []map[string]any {
			ls[0]["outcome"] = strings.Repeat("x", 1<<20)
			return ls
		}, true},
		"a call repeated": {func(ls []map[string]any) []map[string]any {
			return append(ls, ls[0], ls[1])
		}, true},
		"no termination": {func(ls []map[string]any) []map[string]any {
			return ls[:1]
		}, true},
		"an unknown field": {func(ls []map[string]any) []map[string]any {
			ls[0]["payload"] = "x"
			return ls
		}, true},
		"totals changed": {func(ls []map[string]any) []map[string]any {
			for _, l := range ls {
				if l["type"] == "termination" {
					l["totals"] = map[string]any{"messages": 99, "payloadBytes": 1, "protocolErrors": nil}
				}
			}
			return ls
		}, true},
		// A recording time is outside the digest; a call whose stored facts
		// differ from the archive is kept, not deleted.
		"a recording time changed": {func(ls []map[string]any) []map[string]any {
			ls[0]["recordedAt"] = "2026-10-29T02:30:00Z"
			return ls
		}, false},
	} {
		r, dir := exportFixture(t)
		m, err := cdr.Export(ctx, r, r.SwitchID(), periodFrom, periodTo, dir, exportNow)
		if err != nil {
			t.Fatal(err)
		}
		res, err := cdr.Purge(ctx, r, rewrite(t, r, dir, m, c.transform))
		if c.refused && (err == nil || res.Purged != 0) {
			t.Fatalf("%s: purge accepted it: %+v, %v", name, res, err)
		}
		if !c.refused && (err != nil || res.Purged != 1 || res.Skipped != 1) {
			t.Fatalf("%s: purge %+v, %v; want one call kept", name, res, err)
		}
		if n, _ := r.CDRCount(ctx); c.refused && n != 7 || !c.refused && n != 5 {
			t.Fatalf("%s: %d records remain", name, n)
		}
	}
}

func TestACancelledPurgeDeletesNothing(t *testing.T) {
	r, dir := exportFixture(t)
	m, err := cdr.Export(ctx, r, r.SwitchID(), periodFrom, periodTo, dir, exportNow)
	if err != nil {
		t.Fatal(err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := cdr.Purge(cancelled, r, filepath.Join(dir, strings.TrimSuffix(m.DataFile, ".jsonl")+".manifest.json")); err == nil {
		t.Fatal("a cancelled purge succeeded")
	}
	if n, _ := r.CDRCount(ctx); n != 7 {
		t.Fatalf("%d records remain", n)
	}
}
