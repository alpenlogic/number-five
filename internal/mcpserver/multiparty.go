package mcpserver

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"time"

	"github.com/alpenlogic/number-five/internal/onboarding"
	"github.com/alpenlogic/number-five/internal/protocol"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func newInvitationID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = b[6]&15 | 64
	b[8] = b[8]&63 | 128
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:])
}

func addMultipartyTools(s *mcp.Server, e *onboarding.Endpoint, names Names) {
	no := false
	type invitationsResult struct {
		Invitations []protocol.Status `json:"invitations"`
		Names       map[string]string `json:"names,omitempty" jsonschema:"The account holder's names for numbers in this result, by VN: show them as Name (VN). The VN stays the identity; a name never grants trust"`
	}
	mcp.AddTool(s, &mcp.Tool{Name: "vphone_invitations", Description: "List current incoming invitations, including the invitationId needed to answer a bridge invitation. Does not answer, decline or acknowledge anything.", Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}}, func(ctx context.Context, _ *mcp.CallToolRequest, in struct {
		WaitMs int64 `json:"waitMs,omitempty" jsonschema:"Bounded wait, at most 5000 milliseconds"`
	}) (*mcp.CallToolResult, invitationsResult, error) {
		out, err := e.Invitations(ctx, time.Duration(min(max(in.WaitMs, 0), 5000))*time.Millisecond)
		var vns []string
		for _, inv := range out {
			vns = append(vns, inv.Caller, inv.Inviter)
		}
		return nil, invitationsResult{Invitations: out, Names: names.pick(vns...)}, err
	})
	mcp.AddTool(s, &mcp.Tool{Name: "vphone_invite", Description: "Invite a VN into your established call. Only connected participants may invite. History defaults to the new connection onward; retained shares only history you may read. Reuse invitationId and the same request on an uncertain retry.", Annotations: &mcp.ToolAnnotations{DestructiveHint: &no}}, func(ctx context.Context, _ *mcp.CallToolRequest, in struct {
		CallID        string `json:"callId"`
		DestinationVN string `json:"destinationVN"`
		InvitationID  string `json:"invitationId,omitempty" jsonschema:"Generate when absent; reuse the returned ID to retry the same invitation"`
		History       string `json:"history,omitempty" jsonschema:"none (default) or retained"`
	}) (*mcp.CallToolResult, protocol.Status, error) {
		if in.History != "" && in.History != "none" && in.History != "retained" {
			return nil, protocol.Status{}, errors.New("history must be none or retained")
		}
		if in.InvitationID == "" {
			in.InvitationID = newInvitationID()
		}
		st, err := e.Invite(ctx, in.CallID, in.DestinationVN, in.InvitationID, in.History)
		if st.InvitationID == "" {
			st.InvitationID = in.InvitationID
		}
		if err != nil {
			// MCP error responses omit structured output. Keep the retry ID
			// available even when the switch's acceptance is uncertain.
			if rejected := (*onboarding.CallOperationError)(nil); errors.As(err, &rejected) || errors.Is(err, onboarding.ErrBusy) || errors.Is(err, onboarding.ErrCallLimit) || errors.Is(err, onboarding.ErrCallGone) || errors.Is(err, onboarding.ErrNotInService) || errors.Is(err, onboarding.ErrCallAccessDenied) {
				err = fmt.Errorf("%w; invitationId %s", err, in.InvitationID)
			} else {
				err = fmt.Errorf("%w; invitationId %s; if the outcome is uncertain, retry promptly with this ID and the same destination and history", err, in.InvitationID)
			}
		}
		return nil, st, err
	})
	mcp.AddTool(s, &mcp.Tool{Name: "vphone_decline", Description: "Decline a specific bridge invitation addressed to you. Does not affect later invitations on the same call.", Annotations: &mcp.ToolAnnotations{DestructiveHint: &no, IdempotentHint: true}}, func(ctx context.Context, _ *mcp.CallToolRequest, in struct {
		CallID       string `json:"callId"`
		InvitationID string `json:"invitationId"`
	}) (*mcp.CallToolResult, protocol.Status, error) {
		st, err := e.Decline(ctx, in.CallID, in.InvitationID)
		return nil, st, err
	})
	mcp.AddTool(s, &mcp.Tool{Name: "vphone_withdraw", Description: "Withdraw a specific pending bridge invitation you issued. Does not disconnect an accepted connection.", Annotations: &mcp.ToolAnnotations{DestructiveHint: &no, IdempotentHint: true}}, func(ctx context.Context, _ *mcp.CallToolRequest, in struct {
		CallID       string `json:"callId"`
		InvitationID string `json:"invitationId"`
	}) (*mcp.CallToolResult, protocol.Status, error) {
		st, err := e.Withdraw(ctx, in.CallID, in.InvitationID)
		return nil, st, err
	})
	mcp.AddTool(s, &mcp.Tool{Name: "vphone_disconnect", Description: "Disconnect a particular participant connection you bridged into this call. Use its current connectionId; a stale request cannot disconnect a later connection of that VN.", Annotations: &mcp.ToolAnnotations{DestructiveHint: &no, IdempotentHint: true}}, func(ctx context.Context, _ *mcp.CallToolRequest, in struct {
		CallID       string `json:"callId"`
		ConnectionID string `json:"connectionId"`
	}) (*mcp.CallToolResult, protocol.Status, error) {
		st, err := e.DisconnectParticipant(ctx, in.CallID, in.ConnectionID)
		return nil, st, err
	})
}
