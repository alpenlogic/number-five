package vphone

import (
	"context"
	"net/url"

	"github.com/alpenlogic/number-five/internal/protocol"
)

// Invite bridges a VN into a call. Reuse invitationID and the same request
// after an uncertain send; an empty history selects the connection boundary.
func (c *Client) Invite(ctx context.Context, callID, destination, invitationID, history string) (out protocol.Status, err error) {
	if history == "" {
		history = "none"
	}
	err = c.request(ctx, "POST", path(callID)+"/invitations", protocol.Invite{DestinationVN: destination, InvitationID: invitationID, History: history}, &out)
	return
}

// AnswerInvitation answers the specified bridge invitation; an empty ID
// preserves the original callee's bodyless answer.
func (c *Client) AnswerInvitation(ctx context.Context, callID, invitationID string) (out protocol.Status, err error) {
	if invitationID == "" {
		return c.Answer(ctx, callID)
	}
	err = c.request(ctx, "POST", path(callID)+"/answer", protocol.InvitationRef{InvitationID: invitationID}, &out)
	return
}

func (c *Client) Decline(ctx context.Context, callID, invitationID string) (out protocol.Status, err error) {
	err = c.request(ctx, "POST", path(callID)+"/decline", protocol.InvitationRef{InvitationID: invitationID}, &out)
	return
}

func (c *Client) Withdraw(ctx context.Context, callID, invitationID string) (out protocol.Status, err error) {
	err = c.request(ctx, "DELETE", path(callID)+"/invitations/"+url.PathEscape(invitationID), nil, &out)
	return
}

func (c *Client) DisconnectParticipant(ctx context.Context, callID, connectionID string) (out protocol.Status, err error) {
	err = c.request(ctx, "DELETE", path(callID)+"/connections/"+url.PathEscape(connectionID), nil, &out)
	return
}
