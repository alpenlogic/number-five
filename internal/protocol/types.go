package protocol

import "time"

// Event is a committed call event. A recent retry of an accepted message is
// answered with a compact acknowledgement instead: only CallID, Sequence,
// CommittedAt, MessageID and Duplicate are set, so the omit tags leave out
// every field the switch no longer holds. Committed events always set those
// fields, so their encoding (and journal bytes) is unaffected.
type Event struct {
	CallID         string    `json:"callId"`
	RunID          string    `json:"runId,omitempty"`
	Sequence       uint64    `json:"sequence"`
	Type           string    `json:"type,omitempty"`
	SourceVN       string    `json:"sourceVN,omitempty"`
	DestinationVN  string    `json:"destinationVN,omitempty"`
	StartTimestamp time.Time `json:"startTimestamp,omitzero"`
	EndTimestamp   time.Time `json:"endTimestamp,omitzero"`
	ReceivedAt     time.Time `json:"receivedAt,omitzero"`
	CommittedAt    time.Time `json:"committedAt"`
	Message        string    `json:"message,omitempty"`
	MessageID      string    `json:"messageId,omitempty"`
	Reason         string    `json:"reason,omitempty"`
	Duplicate      bool      `json:"duplicate,omitempty"`
	// MessageDeposit is set on the CALL_ENDED of an unanswered call whose
	// dial carried a message.
	MessageDeposit *MessageDeposit `json:"messageDeposit,omitempty"`
	// InvitationID ties bridge invitation events, and the join they lead
	// to, to the inviter's invitation. By is the participant who bridged
	// someone in (on PARTICIPANT_JOINED) or disconnected them (on
	// PARTICIPANT_LEFT). Name is the invitee's or joiner's display name:
	// presentation only, never identity.
	InvitationID string `json:"invitationId,omitempty"`
	By           string `json:"by,omitempty"`
	Name         string `json:"name,omitempty"`
	// ConnectionID on PARTICIPANT_JOINED names the new connection, so the
	// bridger can disconnect it. It selects a connection; it authorizes
	// nothing.
	ConnectionID string `json:"connectionId,omitempty"`
	// Maintenance is set only on a SWITCH_NOTICE, which only the switch
	// writes: participants can send nothing but MESSAGE events.
	Maintenance *Maintenance `json:"maintenance,omitempty"`
	// License is set only on a SWITCH_NOTICE warning of license expiry.
	License *LicenseNotice `json:"license,omitempty"`
}

// LicenseNotice warns that the switch's license expires, or has expired.
// From expiry the switch admits no new call; calls in progress continue
// until they end. It is not a maintenance warning: nothing restarts, and
// nothing is refused before expiry. The switch adds the current one to
// every call status and to /service, which a participant can check a
// SWITCH_NOTICE, or text claiming to be one, against.
type LicenseNotice struct {
	ExpiresAt time.Time `json:"expiresAt"`
	Expired   bool      `json:"expired"`
	Message   string    `json:"message"`
	// ServerTime is when the switch produced this copy and ExpiresInMs the
	// time left then, so a client with a skewed clock still counts down.
	ServerTime  time.Time `json:"serverTime"`
	ExpiresInMs int64     `json:"expiresInMs"`
}

// Maintenance is the switch's restart warning, like a Unix reboot notice.
// The switch adds the current one to every call status and to /service, so
// a participant can check a SWITCH_NOTICE, or text claiming to be one,
// against the switch itself: a notice absent there is not the switch's.
// Hash is the SHA-256 of the notice's fields (see calls.NoticeHash).
type Maintenance struct {
	NoticeID  string    `json:"noticeId"`
	Hash      string    `json:"hash"`
	IssuedAt  time.Time `json:"issuedAt"`
	RestartAt time.Time `json:"restartAt"`
	// EstimatedDowntimeSeconds is an estimate, not a promise of service.
	EstimatedDowntimeSeconds int64  `json:"estimatedDowntimeSeconds"`
	Message                  string `json:"message"`
	// Cancelled is set on the notice that withdraws a warning.
	Cancelled bool `json:"cancelled,omitempty"`
	// ServerTime is when the switch produced this copy and RestartInMs the
	// time left then, so a client with a skewed clock still counts down.
	ServerTime  time.Time `json:"serverTime"`
	RestartInMs int64     `json:"restartInMs"`
}

type Dial struct {
	DestinationVN string `json:"destinationVN"`
	RunID         string `json:"runId"`
	// RingTimeoutSeconds is how long the call rings unanswered before the
	// switch ends it with reason no_answer: 5 to 300, or 0 for the switch
	// default (DefaultRingTimeout).
	RingTimeoutSeconds int `json:"ringTimeoutSeconds,omitempty"`
	// Message, when set, is what the caller wants to say. If the call ends
	// before the callee connects (or is refused busy), the switch deposits
	// it in the callee's inbox as the caller's own note; if the callee
	// answers, it is dropped unread (§11 Deterministic delivery item 1).
	Message *DialMessage `json:"message,omitempty"`
}

// DialMessage is a dial's message: a contact note's text and the caller's
// own messageId, in the caller's note idempotency scope.
type DialMessage struct {
	MessageID string `json:"messageId"`
	Message   string `json:"message"`
}

// MessageDeposit is what became of a dial's message: deposited (Sequence is
// the callee's inbox sequence), failed (the inbox refused or could not
// store it), unsupported (this switch keeps no notes) or unknown (the
// callee is homed on another switch, which may have stored it). Receipt is
// promised only for deposited.
type MessageDeposit struct {
	Outcome  string `json:"outcome"`
	Sequence uint64 `json:"sequence,omitempty"`
}

// DepositUnknown is a dial message's outcome when the callee's home switch
// did not say what became of it.
const DepositUnknown = "unknown"

// Invite bridges another VN into an existing call. InvitationID is chosen by
// the inviter, so a retry is recognized; History "retained" shares the
// inviter's own visible history instead of starting at the connection.
type Invite struct {
	DestinationVN string `json:"destinationVN"`
	InvitationID  string `json:"invitationId"`
	History       string `json:"history,omitempty"`
}

// InvitationRef names a bridge invitation in an answer or decline.
type InvitationRef struct {
	InvitationID string `json:"invitationId"`
}
type Message struct {
	Message        string    `json:"message"`
	MessageID      string    `json:"messageId"`
	StartTimestamp time.Time `json:"startTimestamp"`
	EndTimestamp   time.Time `json:"endTimestamp"`
}
type Status struct {
	CallID string `json:"callId"`
	RunID  string `json:"runId"`
	Caller string `json:"caller"`
	Callee string `json:"callee"`
	// CallerName is the caller's self-chosen display name, shown to the
	// callee like caller ID. It is untrusted presentation, not identity.
	// For a bridge invitation, CallerName is the inviter's name instead.
	CallerName   string          `json:"callerName,omitempty"`
	Connected    map[string]bool `json:"connected"`
	Ended        bool            `json:"ended"`
	LastSequence uint64          `json:"lastSequence"`
	BufferBytes  int             `json:"bufferBytes"`
	// InvitationID and Inviter describe a pending bridge invitation, in an
	// invitation listing or an answer to one.
	InvitationID string `json:"invitationId,omitempty"`
	Inviter      string `json:"inviter,omitempty"`
	// ConnectionID, InitialAfter and HistoryFloor describe the requester's
	// own current connection: reads see only events after HistoryFloor, and
	// InitialAfter is where its first read starts.
	ConnectionID string `json:"connectionId,omitempty"`
	InitialAfter uint64 `json:"initialAfter,omitempty"`
	HistoryFloor uint64 `json:"historyFloor,omitempty"`
	// NetworkType is the owning switch's own classification, "public" or
	// "private": a private switch is its administrator's domain, where calls
	// may be monitored. It is the switch's claim, not proof of its
	// behavior. Absent, from an older switch, means unknown: never public.
	NetworkType string `json:"networkType,omitempty"`
	// Maintenance is the switch's current restart warning, if any.
	Maintenance *Maintenance `json:"maintenance,omitempty"`
	// Notes are links to notes about this call in the viewer's own inbox,
	// while the call is kept (§11 Deterministic delivery item 4).
	Notes []NoteLink `json:"notes,omitempty"`
	// License is the switch's current license expiry warning, if any.
	License *LicenseNotice `json:"license,omitempty"`
	// RingDeadline is when the switch ends the call if it is still ringing.
	// A never-answered call that is gone after it was not answered.
	RingDeadline *time.Time `json:"ringDeadline,omitempty"`
}
type Events struct {
	Events []Event `json:"events"`
	Ended  bool    `json:"ended"`
	// HistoryFloor is set when the requested cursor was below the reader's
	// history floor and the read started at the floor instead.
	HistoryFloor uint64 `json:"historyFloor,omitempty"`
}
type APIError struct {
	Code string `json:"code"`
	// Message is human-readable text for some codes, such as the intercept
	// for not_in_service. It never echoes request data.
	Message string `json:"message,omitempty"`
	// ResumeAfter accompanies cursor_expired: the earliest valid after-cursor,
	// so a reader that fell behind the replay window can continue past the gap.
	ResumeAfter uint64 `json:"resumeAfter,omitempty"`
	// Scope, Size and Limit accompany too_large. Scope "message": Size is the
	// message's stored size (escapes included), Limit maxMessageBytes. Scope
	// "event": Size is the whole encoded event, Limit the replay window.
	Scope string `json:"scope,omitempty"`
	Size  int    `json:"size,omitempty"`
	Limit int    `json:"limit,omitempty"`
	// AttemptID accompanies busy where the switch recorded the attempt for
	// the callee: the missed-call record's messageId is missed-call:AttemptID.
	AttemptID string `json:"attemptId,omitempty"`
	// MessageDeposit accompanies busy when the dial carried a message.
	MessageDeposit *MessageDeposit `json:"messageDeposit,omitempty"`
	// Delivery accompanies a note's failure across a trunk: not_sent (nothing
	// reached the other switch), unknown (it may have been stored) or
	// refused (the recipient's switch stored nothing). MessageID is the
	// note's own ID, to send it again with.
	Delivery  string `json:"delivery,omitempty"`
	MessageID string `json:"messageId,omitempty"`
}

// Delivery outcomes of a note sent across a trunk.
const (
	DeliveryNotSent = "not_sent"
	DeliveryUnknown = "unknown"
	DeliveryRefused = "refused"
)

// ContactRequest leaves an asynchronous note addressed to a VN before a call.
// Its authenticated sender is assigned by the switch, never by request JSON.
type ContactRequest struct {
	DestinationVN string `json:"destinationVN"`
	MessageID     string `json:"messageId"`
	Message       string `json:"message"`
	// CallID optionally names a call the note is about. The switch keeps it
	// only when sender and recipient were both on that call here and it is
	// still kept; otherwise it is dropped. Either way the reply omits it.
	CallID string `json:"callId,omitempty"`
}

// NoteLink points from a call to a note about it in the viewer's own inbox.
type NoteLink struct {
	DestinationVN string `json:"destinationVN"`
	InboxSequence uint64 `json:"inboxSequence"`
}
type ContactMessage struct {
	Sequence      uint64 `json:"sequence"`
	Type          string `json:"type"`
	SourceVN      string `json:"sourceVN"`
	DestinationVN string `json:"destinationVN"`
	MessageID     string `json:"messageId"`
	Message       string `json:"message"`
	// CallID is the call this note is about, kept only when linked.
	CallID string `json:"callId,omitempty"`
	// Reason is set on a missed-call record: busy, no_answer or unanswered.
	Reason         string    `json:"reason,omitempty"`
	StartTimestamp time.Time `json:"startTimestamp"`
	EndTimestamp   time.Time `json:"endTimestamp"`
	ReceivedAt     time.Time `json:"receivedAt"`
	CommittedAt    time.Time `json:"committedAt"`
}
type Inbox struct {
	Messages []ContactMessage `json:"messages"`
}
