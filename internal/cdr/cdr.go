// Package cdr defines metadata-only call detail records and the store that
// keeps them. A record never carries call content: no payloads or
// ciphertext, prompts, message IDs, per-message times or sizes. It is
// accounting evidence about a call, never a way to rebuild one.
package cdr

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"
)

// Type is a record's place in a call's lifecycle.
type Type string

const (
	// Attempt is emitted when a dial creates a Call ID, answered or not.
	Attempt Type = "attempt"
	// Establishment is the call's first establishment, once. Invitations and
	// answer retries are not establishment.
	Establishment Type = "establishment"
	// Termination is the complete available summary of the call. When
	// present it takes precedence for the whole Call ID: reporting ignores
	// the call's earlier records rather than adding to them.
	Termination Type = "termination"
)

// Completeness says how much of a record's facts are known.
type Completeness string

const (
	Complete Completeness = "complete"
	// Partial records omit some facts, such as connection intervals beyond
	// MaxConnections or totals lost to a crash.
	Partial Completeness = "partial"
	// Unknown records, such as an owner_lost reconciliation, know little
	// beyond the call's identity.
	Unknown Completeness = "unknown"
)

// OwnerLost is the termination outcome reconciliation records for a call
// whose owning process died before terminating it.
const OwnerLost = "owner_lost"

// MaxConnections bounds the connection intervals one record carries. It
// bounds accounting only: a call with more intervals goes on, and its
// termination record is Partial.
const MaxConnections = 256

// Connection is one participant connection's interval. A participant
// bridged back in has a separate interval; LeftAt is zero while unknown.
type Connection struct {
	VN           string
	ConnectionID string
	// BridgedBy is the participant whose invitation admitted it; empty for
	// the original parties.
	BridgedBy string
	JoinedAt  time.Time
	LeftAt    time.Time
	Reason    string // departure reason, as in PARTICIPANT_LEFT
}

// Totals are optional per-call counters: unique accepted messages and their
// application payload bytes, counted once (no retries or delivery copies),
// and attributable protocol errors. ProtocolErrors is nil while unmeasured,
// never an invented zero.
type Totals struct {
	Messages       int64
	PayloadBytes   int64
	ProtocolErrors *int64
}

// Record is one immutable, typed CDR. Zero times are unknown or not
// applicable.
type Record struct {
	ID       string
	Type     Type
	CallID   string
	SwitchID string
	// Owner is the opaque instance ID of the process that owned the call.
	Owner        string
	OccurredAt   time.Time
	RecordedAt   time.Time // assigned by the store on first append
	ReconciledAt time.Time // set only on reconciliation records
	Completeness Completeness
	Caller       string
	Callee       string
	// SetupAt, EstablishedAt and EndedAt summarize the call on a
	// termination record.
	SetupAt       time.Time
	EstablishedAt time.Time
	EndedAt       time.Time
	Outcome       string // the CALL_ENDED reason, or OwnerLost
	Connections   []Connection
	Totals        *Totals
}

// RecordID is the stable ID of a call's record of type t, so a retried
// append is recognized as the same record.
func RecordID(callID string, t Type) string { return callID + ":" + string(t) }

var (
	// ErrConflict refuses a record whose ID is already stored with different
	// facts, or a second termination for a call; nothing is overwritten.
	ErrConflict = errors.New("cdr conflict")
	// ErrInvalid refuses a malformed record.
	ErrInvalid = errors.New("invalid cdr")
	// ErrUnavailable reports that the store could not be reached; the
	// outcome of a write may be unknown.
	ErrUnavailable = errors.New("cdr store unavailable")
)

// Store keeps CDRs durably. Implementations make Append idempotent by
// record ID and never overwrite a stored record.
type Store interface {
	// Append stores r, or accepts an identical retry. RecordedAt is assigned
	// by the store and ignored when comparing a retry. A call's first record
	// fixes its owner, switch, caller and callee; a later record naming
	// others is ErrConflict.
	Append(ctx context.Context, r Record) error
	// CallRecords returns a call's records in the order they were recorded.
	CallRecords(ctx context.Context, callID string) ([]Record, error)
	// Unterminated returns, in Call ID order after after, up to limit Call
	// IDs that have records but no termination and are owned by an instance
	// other than excludeOwner.
	Unterminated(ctx context.Context, excludeOwner, after string, limit int) ([]string, error)
}

func validText(s string, max int, required bool) bool {
	if s == "" {
		return !required
	}
	return len(s) <= max && strings.IndexFunc(s, unicode.IsControl) < 0
}

// Validate checks a record's shape. It does not judge whether its facts are
// plausible.
func (r Record) Validate() error {
	switch {
	case r.Type != Attempt && r.Type != Establishment && r.Type != Termination,
		r.Completeness != Complete && r.Completeness != Partial && r.Completeness != Unknown,
		r.ID != RecordID(r.CallID, r.Type),
		len(r.CallID) != 32 || strings.Trim(r.CallID, "0123456789abcdef") != "",
		!validText(r.SwitchID, 64, true), !validText(r.Owner, 64, true),
		!validText(r.Caller, 128, true), !validText(r.Callee, 128, true),
		!validText(r.Outcome, 64, false),
		len(r.Connections) > MaxConnections:
		return ErrInvalid
	}
	for _, c := range r.Connections {
		if !validText(c.VN, 128, true) || !validText(c.ConnectionID, 64, false) || !validText(c.BridgedBy, 128, false) || !validText(c.Reason, 64, false) {
			return ErrInvalid
		}
	}
	if t := r.Totals; t != nil && (t.Messages < 0 || t.PayloadBytes < 0 || t.ProtocolErrors != nil && *t.ProtocolErrors < 0) {
		return ErrInvalid
	}
	return nil
}

// Digest identifies a record's facts, excluding RecordedAt, so a store can
// tell an identical retry from a conflicting one.
func (r Record) Digest() string {
	h := sha256.New()
	field := func(v any) { fmt.Fprintf(h, "%v\x00", v) }
	at := func(t time.Time) {
		if t.IsZero() {
			field("")
		} else {
			field(t.UTC().Format(time.RFC3339Nano))
		}
	}
	field(r.ID)
	field(r.Type)
	field(r.CallID)
	field(r.SwitchID)
	field(r.Owner)
	at(r.OccurredAt)
	at(r.ReconciledAt)
	field(r.Completeness)
	field(r.Caller)
	field(r.Callee)
	at(r.SetupAt)
	at(r.EstablishedAt)
	at(r.EndedAt)
	field(r.Outcome)
	field(len(r.Connections))
	for _, c := range r.Connections {
		field(c.VN)
		field(c.ConnectionID)
		field(c.BridgedBy)
		at(c.JoinedAt)
		at(c.LeftAt)
		field(c.Reason)
	}
	if r.Totals == nil {
		field("no-totals")
	} else {
		field(r.Totals.Messages)
		field(r.Totals.PayloadBytes)
		if r.Totals.ProtocolErrors == nil {
			field("unmeasured")
		} else {
			field(*r.Totals.ProtocolErrors)
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}
