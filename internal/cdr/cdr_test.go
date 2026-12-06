package cdr

import (
	"strings"
	"testing"
	"time"
)

func sample() Record {
	id := strings.Repeat("ab", 16)
	return Record{ID: RecordID(id, Attempt), Type: Attempt, CallID: id, SwitchID: "d7q2m9x4d1f8a", Owner: "owner",
		OccurredAt: time.Date(2026, 10, 29, 1, 0, 0, 0, time.UTC), Completeness: Complete, Caller: "a", Callee: "b"}
}

func TestValidateRefusesMalformedRecords(t *testing.T) {
	if err := sample().Validate(); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*Record){
		"type":            func(r *Record) { r.Type = "message" },
		"record ID":       func(r *Record) { r.ID = "other" },
		"call ID":         func(r *Record) { r.CallID = "short"; r.ID = RecordID(r.CallID, r.Type) },
		"completeness":    func(r *Record) { r.Completeness = "" },
		"owner":           func(r *Record) { r.Owner = "" },
		"control text":    func(r *Record) { r.Outcome = "hang\nup" },
		"connections":     func(r *Record) { r.Connections = make([]Connection, MaxConnections+1) },
		"negative sums":   func(r *Record) { r.Totals = &Totals{Messages: -1} },
		"negative errors": func(r *Record) { n := int64(-1); r.Totals = &Totals{ProtocolErrors: &n} },
	} {
		r := sample()
		change(&r)
		if r.Validate() == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestDigestIgnoresOnlyTheRecordingTime(t *testing.T) {
	a, b := sample(), sample()
	b.RecordedAt = time.Now()
	if a.Digest() != b.Digest() {
		t.Fatal("recording time changed the digest")
	}
	b.Outcome = "hangup"
	if a.Digest() == b.Digest() {
		t.Fatal("a different fact kept the digest")
	}
	c := sample()
	c.Totals = &Totals{}
	if a.Digest() == c.Digest() {
		t.Fatal("zero totals and absent totals share a digest")
	}
	zero := int64(0)
	d := sample()
	d.Totals = &Totals{ProtocolErrors: &zero}
	if c.Digest() == d.Digest() {
		t.Fatal("an unmeasured error count and a measured zero share a digest")
	}
}
