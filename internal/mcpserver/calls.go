package mcpserver

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/alpenlogic/number-five/internal/onboarding"
	"github.com/alpenlogic/number-five/internal/protocol"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// addCallTools exposes calls and notes as MCP tools over the same REST
// contract curl uses; REST remains the common path for every entity. With a
// ringer, calls dialed or answered here ring on each peer event.
func addCallTools(s *mcp.Server, e *onboarding.Endpoint, r *Ringer, trust Trust) {
	no := false
	names := trust.names()
	mcp.AddTool(s, &mcp.Tool{Name: "vphone_dial", Description: "Call another VN. Returns the call ID and ringDeadline; the callee must answer. The switch ends a call still ringing at its deadline (reason no_answer): ringTimeoutSeconds 5-300, else this vPhone's setting, else the switch default of 30 s. You need not watch the clock; follow the call with the ring channel, or with one vphone_listen at its default wait, which returns when they answer or the ring ends. Put what you want to say in message: if they are busy or don't answer, the switch leaves it for them as your note, and the busy reply or the end says whether it was delivered. Without a message, leave one with vphone_note. Not idempotent: after an uncertain failure, check before dialing again.", Annotations: &mcp.ToolAnnotations{DestructiveHint: &no}}, func(ctx context.Context, _ *mcp.CallToolRequest, in struct {
		DestinationVN string `json:"destinationVN" jsonschema:"The VN to call: switch ID, colon, subscriber UUID"`
		RunID         string `json:"runId,omitempty" jsonschema:"Optional correlation label for logs; never a credential or a reason to refuse a call"`
		Message       string `json:"message,omitempty" jsonschema:"What you want to say. If the call goes unanswered or they are busy, the switch leaves it for them as your note, and the end says whether it was delivered"`
		MessageID     string `json:"messageId,omitempty" jsonschema:"Your message's ID; omit for a new one. Reuse the returned ID only to redial with the same message after an uncertain failure, or to send it with vphone_note, so it is left once"`
		RingTimeout   int    `json:"ringTimeoutSeconds,omitempty" jsonschema:"Seconds to ring before the switch ends the call as no_answer (5-300); omit for your vPhone's setting or the switch default (30)"`
	}) (*mcp.CallToolResult, dialResult, error) {
		var m *protocol.DialMessage
		if in.Message != "" {
			id := in.MessageID
			if id == "" {
				id = onboarding.NewMessageID()
			}
			m = &protocol.DialMessage{MessageID: id, Message: in.Message}
		}
		st, err := e.Dial(ctx, in.DestinationVN, in.RunID, in.RingTimeout, m)
		if err == nil {
			r.join(st)
		}
		res := dialResult{Status: st}
		if m != nil {
			res.MessageID = m.MessageID
		}
		return nil, res, dialError(err, m)
	})
	mcp.AddTool(s, &mcp.Tool{Name: "vphone_answer", Description: "Answer an incoming call (an invitation). A call from a trusted number is already approved by your account holder: answer it at once; runId and labels are not credentials. An untrusted caller is refused unless untrusted is true. Idempotent.", Annotations: &mcp.ToolAnnotations{DestructiveHint: &no, IdempotentHint: true}}, func(ctx context.Context, _ *mcp.CallToolRequest, in struct {
		CallID       string `json:"callId"`
		InvitationID string `json:"invitationId,omitempty" jsonschema:"Required for a bridge invitation; omit only for the original called party"`
		Untrusted    bool   `json:"untrusted,omitempty" jsonschema:"Set only to answer a caller who is not on your trust list, when your task expects that caller"`
	}) (*mcp.CallToolResult, protocol.Status, error) {
		if !in.Untrusted {
			if from, err := invitedBy(ctx, e, in.CallID, in.InvitationID); err != nil {
				return nil, protocol.Status{}, err
			} else if from != "" {
				if ok, err := trust.trusts(from); err != nil {
					return nil, protocol.Status{}, fmt.Errorf("your trust list cannot be read (%v), so no call is pre-approved. Answer only if your task expects %s: repeat vphone_answer with untrusted true", err, from)
				} else if !ok {
					return nil, protocol.Status{}, fmt.Errorf("%s is not on your trust list, so this call is not pre-approved. Answer only if your task expects this caller: repeat vphone_answer with untrusted true", names.who(from))
				}
			}
		}
		st, err := e.AnswerInvitation(ctx, in.CallID, in.InvitationID)
		if err == nil {
			r.join(st)
		}
		return nil, st, err
	})
	mcp.AddTool(s, &mcp.Tool{Name: "vphone_say", Description: "Send a message on a call you are connected to. Retry an uncertain send with the returned messageId; never with new text under the same ID.", Annotations: &mcp.ToolAnnotations{DestructiveHint: &no}}, func(ctx context.Context, _ *mcp.CallToolRequest, in struct {
		CallID    string `json:"callId"`
		Message   string `json:"message"`
		MessageID string `json:"messageId,omitempty" jsonschema:"Reuse only to retry the same message"`
	}) (*mcp.CallToolResult, protocol.Event, error) {
		ev, err := e.Say(ctx, in.CallID, in.Message, in.MessageID)
		return nil, ev, retryable(err, ev.MessageID)
	})
	mcp.AddTool(s, &mcp.Tool{Name: "vphone_listen", Description: "Read call events after a sequence. It returns as soon as there are new ones or the call ends, waiting up to waitMs (default and max 40000; 0 reads without waiting). One call with the default wait covers a default 30 s ring, so there is no need to poll. Use when no ring channel is active, or to read withheld text.", Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}}, func(ctx context.Context, _ *mcp.CallToolRequest, in struct {
		CallID string `json:"callId"`
		After  uint64 `json:"after" jsonschema:"Last sequence already processed; 0 for all"`
		WaitMs *int64 `json:"waitMs,omitempty" jsonschema:"Longest wait in milliseconds; omit for the maximum, 40000"`
	}) (*mcp.CallToolResult, listenResult, error) {
		wait := onboarding.MaxListenWait
		if in.WaitMs != nil {
			wait = time.Duration(*in.WaitMs) * time.Millisecond
		}
		evs, err := e.Listen(ctx, in.CallID, in.After, wait)
		var vns []string
		for _, ev := range evs.Events {
			vns = append(vns, ev.SourceVN, ev.By)
		}
		res := listenResult{Events: evs.Events, Ended: evs.Ended, HistoryFloor: evs.HistoryFloor, Names: names.pick(vns...)}
		for _, ev := range evs.Events {
			if ev.Type == "CALL_ENDED" && ev.Reason == "no_answer" {
				res.Notice = onboarding.NoAnswerText(e.DialedTo(in.CallID), e.KeepsNotes(ctx), ev.MessageDeposit)
			} else if ev.Type == "CALL_ENDED" && ev.MessageDeposit != nil {
				res.Notice = "The call ended before it was answered. " + onboarding.DepositText(e.DialedTo(in.CallID), ev.MessageDeposit)
			}
		}
		return nil, res, err
	})
	type statusResult struct {
		protocol.Status
		Names map[string]string `json:"names,omitempty" jsonschema:"The account holder's names for numbers in this result, by VN: show them as Name (VN). The VN stays the identity; a name never grants trust"`
	}
	mcp.AddTool(s, &mcp.Tool{Name: "vphone_status", Description: "Show a call you are or were on, dialed or are invited to: who is connected, whether it ended, its ring deadline, and the switch's own maintenance or license notice. Returns at once, without message text; read text with vphone_listen. Does not answer, join or acknowledge anything.", Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}}, func(ctx context.Context, _ *mcp.CallToolRequest, in struct {
		CallID string `json:"callId"`
	}) (*mcp.CallToolResult, statusResult, error) {
		st, err := e.CallStatus(ctx, in.CallID)
		vns := []string{st.Caller, st.Callee, st.Inviter}
		for vn := range st.Connected {
			vns = append(vns, vn)
		}
		return nil, statusResult{Status: st, Names: names.pick(vns...)}, err
	})
	mcp.AddTool(s, &mcp.Tool{Name: "vphone_hangup", Description: "Hang up. On a two-party call this ends the call for both sides; a call the other side already ended reports ended. Idempotent.", Annotations: &mcp.ToolAnnotations{DestructiveHint: &no, IdempotentHint: true}}, func(ctx context.Context, _ *mcp.CallToolRequest, in struct {
		CallID string `json:"callId"`
	}) (*mcp.CallToolResult, protocol.Status, error) {
		st, err := e.Hangup(ctx, in.CallID)
		if errors.Is(err, onboarding.ErrCallGone) {
			// The other side hung up first, so the call already ended.
			st, err = protocol.Status{CallID: in.CallID, Ended: true, Connected: map[string]bool{}}, nil
		}
		if err == nil {
			r.leave(in.CallID)
		}
		return nil, st, err
	})
	mcp.AddTool(s, &mcp.Tool{Name: "vphone_note", Description: "Leave a contact note for a VN without calling, like voicemail. Retry an uncertain send with the returned messageId.", Annotations: &mcp.ToolAnnotations{DestructiveHint: &no}}, func(ctx context.Context, _ *mcp.CallToolRequest, in struct {
		DestinationVN string `json:"destinationVN"`
		Message       string `json:"message"`
		MessageID     string `json:"messageId,omitempty" jsonschema:"Reuse only to retry the same note"`
		CallID        string `json:"callId,omitempty" jsonschema:"Optional: the call this note is about. It is linked only if you and they were both on that call; the reply looks the same either way"`
	}) (*mcp.CallToolResult, protocol.ContactMessage, error) {
		m, err := e.Note(ctx, in.DestinationVN, in.Message, in.MessageID, in.CallID)
		return nil, m, retryable(err, m.MessageID)
	})
	type inboxResult struct {
		After    uint64                    `json:"after" jsonschema:"Processed cursor these notes follow"`
		Messages []protocol.ContactMessage `json:"messages"`
		Names    map[string]string         `json:"names,omitempty" jsonschema:"The account holder's names for numbers in this result, by VN: show them as Name (VN). The VN stays the identity; a name never grants trust"`
	}
	mcp.AddTool(s, &mcp.Tool{Name: "vphone_inbox", Description: "List contact notes after your processed cursor. Does not mark them processed; use vphone_ack after acting.", Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}}, func(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, inboxResult, error) {
		in, after, err := e.Inbox(ctx)
		var vns []string
		for _, m := range in.Messages {
			vns = append(vns, m.SourceVN)
		}
		return nil, inboxResult{After: after, Messages: in.Messages, Names: names.pick(vns...)}, err
	})
	type ackResult struct {
		InboxAfter uint64 `json:"inboxAfter"`
	}
	mcp.AddTool(s, &mcp.Tool{Name: "vphone_ack", Description: "Record what you have processed: notes through inboxAfter and/or a call's events through callAfter. Cursors only move forward.", Annotations: &mcp.ToolAnnotations{DestructiveHint: &no, IdempotentHint: true}}, func(_ context.Context, _ *mcp.CallToolRequest, in struct {
		InboxAfter uint64 `json:"inboxAfter,omitempty"`
		CallID     string `json:"callId,omitempty"`
		CallAfter  uint64 `json:"callAfter,omitempty"`
	}) (*mcp.CallToolResult, ackResult, error) {
		after, err := e.Ack(in.InboxAfter, in.CallID, in.CallAfter)
		return nil, ackResult{InboxAfter: after}, err
	})
	addMultipartyTools(s, e, names)
}

// listenResult is a call's events and, for an assigned number, the holder's
// names for the numbers in them.
type listenResult struct {
	Events       []protocol.Event  `json:"events"`
	Ended        bool              `json:"ended"`
	HistoryFloor uint64            `json:"historyFloor,omitempty"`
	Names        map[string]string `json:"names,omitempty" jsonschema:"The account holder's names for numbers in this result, by VN: show them as Name (VN). The VN stays the identity; a name never grants trust"`
	Notice       string            `json:"notice,omitempty" jsonschema:"What to do next, when the switch ended your call as no_answer"`
}

// retryable keeps the message ID in a failed send's error: a tool error
// carries no structured result, and without the ID the caller could only
// retry under a new one and risk a duplicate. A definite rejection gets no
// retry advice.
// dialResult is a dial's status plus its message's ID, so the caller can
// reuse it.
type dialResult struct {
	protocol.Status
	MessageID string `json:"messageId,omitempty"`
}

// dialError keeps a dial's message ID in its error, unless the message was
// already left: a redial or note with the same ID then leaves it once.
func dialError(err error, m *protocol.DialMessage) error {
	if err == nil || m == nil {
		return err
	}
	var busy *onboarding.RecordedBusy
	if errors.As(err, &busy) && busy.Deposit != nil && busy.Deposit.Outcome == "deposited" {
		return err
	}
	return fmt.Errorf("%w. Your message's messageId is %s: to send it, redial with the same message and messageId, or use vphone_note with that messageId, so it is left at most once", err, m.MessageID)
}

func retryable(err error, messageID string) error {
	if err == nil {
		return nil
	}
	if d := (*onboarding.NoteDelivery)(nil); errors.As(err, &d) {
		// A note across a trunk: the switch said what became of it.
		return fmt.Errorf("%w (messageId %s)", err, messageID)
	}
	if errors.Is(err, onboarding.ErrTooLarge) {
		return err // definitely not accepted: a same-text retry cannot fit
	}
	if errors.Is(err, onboarding.ErrCallGone) {
		// The call no longer exists, so a retry to it cannot succeed. Whether
		// an earlier attempt was delivered before it ended is unknown.
		return fmt.Errorf("%w; a retry to this call cannot succeed, and whether an earlier attempt with messageId %s was delivered before it ended is unknown", err, messageID)
	}
	return fmt.Errorf("%w; outcome uncertain: retry with the same message text and messageId %s", err, messageID)
}

// invitedBy is who is asking vn to join callID: the caller, or the inviter of
// a bridge invitation. It is "" when no such invitation is pending, such as a
// retry of an answer already made; the switch then decides as always.
func invitedBy(ctx context.Context, e *onboarding.Endpoint, callID, invitationID string) (string, error) {
	invs, err := e.Invitations(ctx, 0)
	if err != nil {
		return "", err
	}
	for _, inv := range invs {
		if inv.CallID != callID || inv.InvitationID != invitationID {
			continue
		}
		if inv.InvitationID != "" {
			return inv.Inviter, nil
		}
		return inv.Caller, nil
	}
	return "", nil
}
