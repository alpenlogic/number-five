package cdr

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"
)

// Export moves a period's finished calls out of the switch: the administrator
// writes them to flat files and, once those are durable, may purge exactly
// what was written. Reports are built from the files, outside the switch.
//
// A period selects whole calls by the time their termination was recorded,
// from inclusive to exclusive, so consecutive periods neither overlap nor
// miss a call. Calls without a termination are never exported or purged:
// they remain for reconciliation. The data file holds one record per line;
// the manifest identifies the switch, the period, the counts and the data
// file's SHA-256.

// Archive is the store side of an export.
type Archive interface {
	// TerminatedCalls returns, in Call ID order after after, up to limit
	// Call IDs whose termination was recorded in [from, to).
	TerminatedCalls(ctx context.Context, from, to time.Time, after string, limit int) ([]string, error)
	CallRecords(ctx context.Context, callID string) ([]Record, error)
	// PurgeCall deletes a call's records only when they are still exactly
	// want (record ID to digest); otherwise it deletes nothing and reports
	// false.
	PurgeCall(ctx context.Context, callID string, want map[string]string) (bool, error)
}

// ExportFormat names the files' layout; a change to it gets a new name.
const ExportFormat = "vswitch-cdr-export/1"

// Manifest describes one exported period.
type Manifest struct {
	Format     string    `json:"format"`
	SwitchID   string    `json:"switchId"`
	From       time.Time `json:"from"`
	To         time.Time `json:"to"`
	ExportedAt time.Time `json:"exportedAt"`
	Calls      int       `json:"calls"`
	Records    int       `json:"records"`
	DataFile   string    `json:"dataFile"`
	SHA256     string    `json:"sha256"`
}

// Line is one exported record. Unknown times and unmeasured totals are
// null, never a zero value standing in for a fact.
type Line struct {
	RecordID      string           `json:"recordId"`
	CallID        string           `json:"callId"`
	Type          Type             `json:"type"`
	SwitchID      string           `json:"switchId"`
	Owner         string           `json:"owner"`
	OccurredAt    *time.Time       `json:"occurredAt"`
	RecordedAt    *time.Time       `json:"recordedAt"`
	ReconciledAt  *time.Time       `json:"reconciledAt"`
	Completeness  Completeness     `json:"completeness"`
	Caller        string           `json:"caller"`
	Callee        string           `json:"callee"`
	SetupAt       *time.Time       `json:"setupAt"`
	EstablishedAt *time.Time       `json:"establishedAt"`
	EndedAt       *time.Time       `json:"endedAt"`
	Outcome       string           `json:"outcome,omitempty"`
	Connections   []LineConnection `json:"connections,omitempty"`
	Totals        *LineTotals      `json:"totals"`
	// Digest is the record's stored identity, which a purge rechecks.
	Digest string `json:"digest"`
}

type LineConnection struct {
	VN           string     `json:"vn"`
	ConnectionID string     `json:"connectionId,omitempty"`
	BridgedBy    string     `json:"bridgedBy,omitempty"`
	JoinedAt     *time.Time `json:"joinedAt"`
	LeftAt       *time.Time `json:"leftAt"`
	Reason       string     `json:"reason,omitempty"`
}

type LineTotals struct {
	Messages       int64  `json:"messages"`
	PayloadBytes   int64  `json:"payloadBytes"`
	ProtocolErrors *int64 `json:"protocolErrors"`
}

func instant(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	t = t.UTC()
	return &t
}

func line(r Record) Line {
	l := Line{RecordID: r.ID, CallID: r.CallID, Type: r.Type, SwitchID: r.SwitchID, Owner: r.Owner,
		OccurredAt: instant(r.OccurredAt), RecordedAt: instant(r.RecordedAt), ReconciledAt: instant(r.ReconciledAt),
		Completeness: r.Completeness, Caller: r.Caller, Callee: r.Callee, SetupAt: instant(r.SetupAt),
		EstablishedAt: instant(r.EstablishedAt), EndedAt: instant(r.EndedAt), Outcome: r.Outcome, Digest: r.Digest()}
	for _, c := range r.Connections {
		l.Connections = append(l.Connections, LineConnection{VN: c.VN, ConnectionID: c.ConnectionID, BridgedBy: c.BridgedBy,
			JoinedAt: instant(c.JoinedAt), LeftAt: instant(c.LeftAt), Reason: c.Reason})
	}
	if t := r.Totals; t != nil {
		l.Totals = &LineTotals{Messages: t.Messages, PayloadBytes: t.PayloadBytes, ProtocolErrors: t.ProtocolErrors}
	}
	return l
}

// ExportName is the base name of a period's files; the data file adds
// ".jsonl" and the manifest ".manifest.json".
func ExportName(switchID string, from, to time.Time) string {
	const compact = "20060102T150405.000000000Z"
	return fmt.Sprintf("cdr-%s-%s-%s", switchID, from.UTC().Format(compact), to.UTC().Format(compact))
}

// ErrExists refuses an export whose files are already present; nothing is
// overwritten.
var ErrExists = errors.New("cdr export files already exist")

const exportPage = 500

// Export writes the period's calls to dir and returns the manifest. Both
// files are complete and synced to disk before it returns; an existing file
// of the same name is never replaced.
func Export(ctx context.Context, a Archive, switchID string, from, to time.Time, dir string, now time.Time) (Manifest, error) {
	if !from.Before(to) || to.After(now) {
		return Manifest{}, errors.New("an export period needs from before to, and to not in the future")
	}
	base := filepath.Join(dir, ExportName(switchID, from, to))
	data, manifest := base+".jsonl", base+".manifest.json"
	for _, p := range []string{data, manifest} {
		if _, err := os.Lstat(p); err == nil {
			return Manifest{}, ErrExists
		}
	}
	m := Manifest{Format: ExportFormat, SwitchID: switchID, From: from.UTC(), To: to.UTC(), ExportedAt: now.UTC(), DataFile: filepath.Base(data)}
	sum, err := writeFile(dir, data, func(w io.Writer) error {
		enc := json.NewEncoder(w)
		after := ""
		for {
			page, err := a.TerminatedCalls(ctx, from, to, after, exportPage)
			if err != nil {
				return err
			}
			if len(page) == 0 {
				return nil
			}
			for _, id := range page {
				after = id
				records, err := a.CallRecords(ctx, id)
				if err != nil {
					return err
				}
				for _, r := range records {
					if err := enc.Encode(line(r)); err != nil {
						return err
					}
				}
				m.Calls++
				m.Records += len(records)
			}
		}
	})
	if err != nil {
		return Manifest{}, err
	}
	m.SHA256 = sum
	if _, err := writeFile(dir, manifest, func(w io.Writer) error {
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		return enc.Encode(m)
	}); err != nil {
		return Manifest{}, err
	}
	return m, nil
}

// writeFile writes a private temporary file, syncs it, and links it into
// place, which fails rather than replace an existing file. It returns the
// content's SHA-256.
func writeFile(dir, final string, fill func(io.Writer) error) (string, error) {
	tmp, err := os.CreateTemp(dir, ".cdr-export-*")
	if err != nil {
		return "", err
	}
	defer os.Remove(tmp.Name())
	h := sha256.New()
	buf := bufio.NewWriter(io.MultiWriter(tmp, h))
	err = fill(buf)
	if err == nil {
		err = buf.Flush()
	}
	if err == nil {
		err = tmp.Sync()
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return "", err
	}
	if err := os.Link(tmp.Name(), final); err != nil {
		if errors.Is(err, os.ErrExist) {
			return "", ErrExists
		}
		return "", err
	}
	// The link is durable only once the directory is.
	d, err := os.Open(dir)
	if err != nil {
		return "", err
	}
	err = d.Sync()
	if cerr := d.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// PurgeResult counts a purge's calls.
type PurgeResult struct {
	Purged int `json:"purged"`
	// Skipped calls changed after the export read them; they stay in the
	// store whole and belong to a later export.
	Skipped int `json:"skipped"`
}

// Bounds on what a purge reads: an export line holds one record with at most
// MaxConnections intervals.
const (
	maxManifestBytes = 64 << 10
	maxLineBytes     = 1 << 20
)

// Purge deletes from the store exactly the calls in a completed export. It
// reads the data file twice, holding one call at a time. The first pass
// deletes nothing: it checks the file against its manifest and validates
// every line, namely complete, well-formed records whose facts produce their
// digests, calls in strictly ascending Call ID order with each call's records
// together and exactly one termination inside the period, and the manifest's
// counts. The second pass validates again as it goes and purges call by call,
// each only if its stored records still match the export exactly.
func Purge(ctx context.Context, a Archive, manifestPath string) (PurgeResult, error) {
	var m Manifest
	mf, err := os.Open(manifestPath)
	if err != nil {
		return PurgeResult{}, err
	}
	dec := json.NewDecoder(io.LimitReader(mf, maxManifestBytes))
	dec.DisallowUnknownFields()
	err = dec.Decode(&m)
	trailing := dec.More()
	mf.Close()
	if err != nil || trailing || m.Format != ExportFormat || m.DataFile == "" || filepath.Base(m.DataFile) != m.DataFile || !m.From.Before(m.To) {
		return PurgeResult{}, errors.New("not a CDR export manifest")
	}
	f, err := os.Open(filepath.Join(filepath.Dir(manifestPath), m.DataFile))
	if err != nil {
		return PurgeResult{}, err
	}
	defer f.Close()
	before, err := f.Stat()
	if err != nil {
		return PurgeResult{}, err
	}
	if err := scan(ctx, f, m, nil); err != nil {
		return PurgeResult{}, fmt.Errorf("%w; nothing purged", err)
	}
	var result PurgeResult
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return result, err
	}
	err = scan(ctx, f, m, func(c exportedCall) error {
		// Every stored fact, totals and recording times included, must be
		// what was exported; PurgeCall then rechecks the record set and
		// digests in its own transaction, since records are never changed,
		// only added.
		stored, err := a.CallRecords(ctx, c.id)
		if err != nil {
			return err
		}
		if !sameRecords(stored, c.records) {
			result.Skipped++
			return nil
		}
		ok, err := a.PurgeCall(ctx, c.id, c.want)
		if err != nil {
			return err
		}
		if ok {
			result.Purged++
		} else {
			result.Skipped++
		}
		return nil
	})
	if err != nil {
		return result, fmt.Errorf("purge stopped: %w", err)
	}
	if after, err := f.Stat(); err != nil || after.Size() != before.Size() || !after.ModTime().Equal(before.ModTime()) {
		return result, errors.New("the export data file changed during the purge")
	}
	return result, nil
}

type exportedCall struct {
	id      string
	records []Record          // at most one of each Type
	want    map[string]string // record ID to digest
}

// scan reads an export's data file from its current offset, validating every
// line and calling each, when set, with every complete call in order. It
// holds one call at a time and checks the file's checksum and counts against
// the manifest at the end.
func scan(ctx context.Context, f io.Reader, m Manifest, each func(exportedCall) error) error {
	h := sha256.New()
	in := bufio.NewReaderSize(io.TeeReader(f, h), maxLineBytes)
	var current *exportedCall
	terminated, calls, records := true, 0, 0
	finish := func() error {
		if current == nil {
			return nil
		}
		if !terminated {
			return errors.New("export data file has a call without its termination")
		}
		if each != nil {
			if err := each(*current); err != nil {
				return err
			}
		}
		current = nil
		return nil
	}
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		raw, err := in.ReadSlice('\n')
		if err == io.EOF && len(raw) == 0 {
			break
		}
		if err != nil {
			return errors.New("export data file is malformed or has an overlong line")
		}
		var l Line
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.DisallowUnknownFields()
		if dec.Decode(&l) != nil || dec.More() {
			return errors.New("export data file is malformed")
		}
		r := l.record()
		if r.Validate() != nil || r.Digest() != l.Digest || r.SwitchID != m.SwitchID {
			return fmt.Errorf("export record %q is incomplete or does not match its digest", l.RecordID)
		}
		if current == nil || current.id != r.CallID {
			// An export writes calls in ascending Call ID order, each with
			// its records together.
			if current != nil && r.CallID <= current.id {
				return errors.New("export data file orders calls incorrectly")
			}
			if err := finish(); err != nil {
				return err
			}
			current, terminated = &exportedCall{id: r.CallID, want: map[string]string{}}, false
			calls++
		}
		if current.want[r.ID] != "" || r.Type == Termination && terminated {
			return errors.New("export data file groups calls incorrectly")
		}
		current.want[r.ID] = l.Digest
		current.records = append(current.records, r)
		records++
		if r.Type == Termination {
			if r.RecordedAt.Before(m.From) || !r.RecordedAt.Before(m.To) {
				return fmt.Errorf("export call %q was terminated outside the manifest's period", r.CallID)
			}
			terminated = true
		}
	}
	if hex.EncodeToString(h.Sum(nil)) != m.SHA256 {
		return errors.New("export data file does not match its manifest")
	}
	if calls != m.Calls || records != m.Records {
		return errors.New("export data file does not match its manifest's counts")
	}
	return finish()
}

// sameRecords compares a call's stored records with its exported ones,
// field by field and in order.
func sameRecords(stored, exported []Record) bool {
	if len(stored) != len(exported) {
		return false
	}
	for i := range stored {
		a, b := line(stored[i]), line(exported[i])
		x, errA := json.Marshal(a)
		y, errB := json.Marshal(b)
		if errA != nil || errB != nil || !bytes.Equal(x, y) {
			return false
		}
	}
	return true
}

func at(t *time.Time) time.Time {
	if t == nil {
		return time.Time{}
	}
	return *t
}

// record is the CDR a line describes.
func (l Line) record() Record {
	r := Record{ID: l.RecordID, Type: l.Type, CallID: l.CallID, SwitchID: l.SwitchID, Owner: l.Owner,
		OccurredAt: at(l.OccurredAt), RecordedAt: at(l.RecordedAt), ReconciledAt: at(l.ReconciledAt),
		Completeness: l.Completeness, Caller: l.Caller, Callee: l.Callee, SetupAt: at(l.SetupAt),
		EstablishedAt: at(l.EstablishedAt), EndedAt: at(l.EndedAt), Outcome: l.Outcome}
	for _, c := range l.Connections {
		r.Connections = append(r.Connections, Connection{VN: c.VN, ConnectionID: c.ConnectionID, BridgedBy: c.BridgedBy,
			JoinedAt: at(c.JoinedAt), LeftAt: at(c.LeftAt), Reason: c.Reason})
	}
	if t := l.Totals; t != nil {
		r.Totals = &Totals{Messages: t.Messages, PayloadBytes: t.PayloadBytes, ProtocolErrors: t.ProtocolErrors}
	}
	return r
}
