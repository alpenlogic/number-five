package onboarding

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"time"

	"github.com/alpenlogic/number-five/internal/protocol"
)

// Invitations lists current invitations without changing their state or any
// processed cursor. It works without a notification adapter.
func (e *Endpoint) Invitations(ctx context.Context, wait time.Duration) ([]protocol.Status, error) {
	wait = min(max(wait, 0), maxPendingWait)
	var out []protocol.Status
	err := e.call(ctx, http.MethodGet, fmt.Sprintf("/invitations?waitMs=%d", wait.Milliseconds()), nil, &out)
	return out, err
}

// Invite bridges a number into an established call. The caller supplies an
// invitation ID and reuses it, with the same history choice, on an uncertain
// retry. Inviting never joins the recipient or creates another call.
func (e *Endpoint) Invite(ctx context.Context, callID, destination, invitationID, history string) (protocol.Status, error) {
	p, err := callPath(callID, "/invitations")
	if err != nil {
		return protocol.Status{}, err
	}
	if invitationID == "" || len(invitationID) > 128 {
		return protocol.Status{}, errors.New("invitationId must contain 1-128 bytes")
	}
	if history == "" {
		history = "none"
	}
	if history != "none" && history != "retained" {
		return protocol.Status{}, errors.New("history must be none or retained")
	}
	var out protocol.Status
	err = e.call(ctx, http.MethodPost, p, protocol.Invite{DestinationVN: destination, InvitationID: invitationID, History: history}, &out)
	return out, err
}

// AnswerInvitation answers a particular bridge invitation. An empty ID keeps
// the original callee's bodyless answer; it cannot select a bridge invitation.
func (e *Endpoint) AnswerInvitation(ctx context.Context, callID, invitationID string) (protocol.Status, error) {
	if invitationID == "" {
		return e.Answer(ctx, callID)
	}
	p, err := callPath(callID, "/answer")
	if err != nil {
		return protocol.Status{}, err
	}
	if len(invitationID) > 128 {
		return protocol.Status{}, errors.New("invalid invitation ID")
	}
	var out protocol.Status
	err = e.call(ctx, http.MethodPost, p, protocol.InvitationRef{InvitationID: invitationID}, &out)
	return out, err
}

// Decline addresses one invitation, so an old retry cannot decline a newer
// invitation into the same call.
func (e *Endpoint) Decline(ctx context.Context, callID, invitationID string) (protocol.Status, error) {
	p, err := callPath(callID, "/decline")
	if err != nil {
		return protocol.Status{}, err
	}
	if invitationID == "" || len(invitationID) > 128 {
		return protocol.Status{}, errors.New("invalid invitation ID")
	}
	var out protocol.Status
	err = e.call(ctx, http.MethodPost, p, protocol.InvitationRef{InvitationID: invitationID}, &out)
	return out, err
}

// Withdraw cancels an invitation issued by this endpoint. It does not
// disconnect a participant that has already answered.
func (e *Endpoint) Withdraw(ctx context.Context, callID, invitationID string) (protocol.Status, error) {
	return e.removeCallResource(ctx, callID, "/invitations/", invitationID)
}

// DisconnectParticipant removes the particular connection this endpoint
// bridged in. A connection ID is required rather than a VN so a delayed
// request cannot disconnect that VN's later connection.
func (e *Endpoint) DisconnectParticipant(ctx context.Context, callID, connectionID string) (protocol.Status, error) {
	return e.removeCallResource(ctx, callID, "/connections/", connectionID)
}

func (e *Endpoint) removeCallResource(ctx context.Context, callID, prefix, resourceID string) (protocol.Status, error) {
	if resourceID == "" || len(resourceID) > 128 {
		return protocol.Status{}, errors.New("invalid invitation or connection ID")
	}
	p, err := callPath(callID, prefix+url.PathEscape(resourceID))
	if err != nil {
		return protocol.Status{}, err
	}
	var out protocol.Status
	err = e.call(ctx, http.MethodDelete, p, nil, &out)
	return out, err
}
