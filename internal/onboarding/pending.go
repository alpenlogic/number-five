package onboarding

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"time"

	"github.com/alpenlogic/number-five/internal/protocol"
)

// maxPendingWait keeps an invitation long-poll inside the request timeout.
const maxPendingWait = 5 * time.Second

// Pending is what is waiting for this endpoint: contact notes after its
// processed inbox cursor, and current call invitations.
type Pending struct {
	Notes       []protocol.ContactMessage
	Invitations []protocol.Status
}

// Pending long-polls invitations for up to wait, then reads notes after the
// saved processed cursor. It never answers a call or advances a cursor; the
// entity does both after it has acted.
func (e *Endpoint) Pending(ctx context.Context, wait time.Duration) (Pending, error) {
	e.mu.Lock()
	id, err := e.identity()
	var after uint64
	if err == nil {
		after, err = e.cursors()
	}
	e.mu.Unlock()
	if err != nil {
		return Pending{}, err
	}
	wait = min(max(wait, 0), maxPendingWait)
	var p Pending
	if err := e.request(ctx, http.MethodGet, fmt.Sprintf("/invitations?waitMs=%d", wait.Milliseconds()), id.Credential, nil, &p.Invitations); err != nil {
		return Pending{}, err
	}
	var inbox protocol.Inbox
	if err := e.request(ctx, http.MethodGet, fmt.Sprintf("/inbox?after=%d", after), id.Credential, nil, &inbox); err != nil {
		return Pending{}, err
	}
	p.Notes = inbox.Messages
	return p, nil
}

// WaitPositions record what a waiter has already announced, so each item
// wakes the entity once. They are notification positions, kept apart from
// the processed cursors that only the entity advances.
type WaitPositions struct {
	InboxAfter uint64   `json:"inboxAfter"`
	Calls      []string `json:"calls"`
}

const waitPositionsFile = "wait-notified.json"

func (e *Endpoint) WaitPositions() (WaitPositions, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	var p WaitPositions
	if err := e.read(waitPositionsFile, &p); err != nil && !os.IsNotExist(err) {
		return WaitPositions{}, err
	}
	return p, nil
}

func (e *Endpoint) SaveWaitPositions(p WaitPositions) error {
	b, err := json.Marshal(p)
	if err != nil {
		return err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.write(waitPositionsFile, append(b, '\n'))
}

// MissedCallWhy says why a missed-call record's call went unanswered, from
// the record's reason: busy only when the callee was on another call.
func MissedCallWhy(reason string) string {
	switch reason {
	case "busy":
		return "they called while you were on another call"
	case "no_answer":
		return "it rang until the caller's ring timeout and wasn't answered"
	default:
		return "the call ended before it was answered"
	}
}
