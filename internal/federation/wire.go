package federation

import (
	"time"

	"github.com/alpenlogic/number-five/internal/protocol"
)

// TrunkVersion is the only trunk protocol this increment speaks.
const TrunkVersion = 1

// Profile is the delivery and tracing profile both switches must share, so
// each switch's /service and statuses stay true for remote subscribers.
type Profile struct {
	NetworkType        string `json:"networkType"`
	DevelopmentTracing bool   `json:"developmentTracing"`
	ParticipantLeaseMs int64  `json:"participantLeaseMs"`
	MaxWaitMs          int64  `json:"maxWaitMs"`
	MaxMessageBytes    int    `json:"maxMessageBytes"`
	ReplayWindowBytes  int    `json:"replayWindowBytes"`
	RetryWindowMs      int64  `json:"retryWindowMs"`
}

// Hello is GET /trunk/v1/hello.
type Hello struct {
	SwitchID        string    `json:"switchId"`
	InstanceID      string    `json:"instanceId"`
	TrunkVersion    int       `json:"trunkVersion"`
	ProtocolVersion int       `json:"protocolVersion"`
	Capabilities    []string  `json:"capabilities"`
	Now             time.Time `json:"now"`
	Profile
}

// Offer is POST /trunk/v1/offers, owner to home.
type Offer struct {
	CallID          string    `json:"callId"`
	OwnerInstanceID string    `json:"ownerInstanceId"`
	CallerVN        string    `json:"callerVN"`
	CallerName      string    `json:"callerName,omitempty"`
	CalleeVN        string    `json:"calleeVN"`
	NotAfter        time.Time `json:"notAfter"`
	// RingMs is how long the callee rings; its home times it from
	// acceptance (§11). Message is the dial's, deposited if it rings out.
	RingMs  int64                 `json:"ringMs"`
	Message *protocol.DialMessage `json:"message,omitempty"`
}

// same reports whether o is an identical retry of x.
func (o Offer) same(x Offer) bool {
	a, b := o, x
	a.Message, b.Message = nil, nil
	if a != b || (o.Message == nil) != (x.Message == nil) {
		return false
	}
	return o.Message == nil || *o.Message == *x.Message
}

// Note is POST /trunk/v1/messages, a sender's switch to the recipient's
// home, which stores it.
type Note struct {
	SourceVN      string `json:"sourceVN"`
	DestinationVN string `json:"destinationVN"`
	MessageID     string `json:"messageId"`
	Message       string `json:"message"`
}

// Departure is POST /trunk/v1/departures, owner to home.
type Departure struct {
	CallID          string `json:"callId"`
	OwnerInstanceID string `json:"ownerInstanceId"`
	VN              string `json:"vn"`
	Generation      uint64 `json:"generation"`
	Reason          string `json:"reason,omitempty"`
	// Unanswered says the owner never connected the callee: the home may
	// settle the ring unanswered and deposit, whatever its entry's state.
	Unanswered bool `json:"unanswered,omitempty"`
}

// Unanswered is POST /trunk/v1/calls/{id}/unanswered, home to owner: the
// home's ring deadline passed and it settled the ring with this deposit.
type Unanswered struct {
	Act
	MessageDeposit *protocol.MessageDeposit `json:"messageDeposit,omitempty"`
}

// Act names the acting VN and correlation for a home-to-owner request.
type Act struct {
	VN              string `json:"vn"`
	Generation      uint64 `json:"generation"`
	OwnerInstanceID string `json:"ownerInstanceId"`
}

// Said is a forwarded message.
type Said struct {
	Act
	Message protocol.Message `json:"message"`
}

// Result wraps every owner reply to a home: the owner instance and
// generation it applies to, terminal for a hangup that confirmed departure,
// and the call status or events the subscriber receives unchanged.
type Result struct {
	OwnerInstanceID string             `json:"ownerInstanceId"`
	Generation      uint64             `json:"generation"`
	Terminal        bool               `json:"terminal,omitempty"`
	Membership      string             `json:"membership,omitempty"`
	Status          *protocol.Status   `json:"status,omitempty"`
	Event           *protocol.Event    `json:"event,omitempty"`
	Events          *protocol.Events   `json:"events,omitempty"`
	Error           *protocol.APIError `json:"error,omitempty"`
	HTTPStatus      int                `json:"httpStatus,omitempty"`
	// Note is the stored note; Delivery labels a note's refusal refused or
	// unknown (the home's write may have stored it).
	Note     *protocol.ContactMessage `json:"note,omitempty"`
	Delivery string                   `json:"delivery,omitempty"`
	// Disposition answers a cancel or departure: unanswered (the home
	// settled the ring unanswered, with MessageDeposit when the dial carried
	// a message), or none (the home holds no such evidence).
	Disposition    string                   `json:"disposition,omitempty"`
	MessageDeposit *protocol.MessageDeposit `json:"messageDeposit,omitempty"`
}

// Dispositions.
const (
	DispositionUnanswered = "unanswered"
	DispositionNone       = "none"
)

// Trunk refusal codes, distinct from a busy VN.
const (
	CodeUnavailable     = "trunk_unavailable"
	CodeCongestion      = "trunk_congestion"
	CodeDeliveryUnknown = "trunk_delivery_unknown"
	// CodeOfferPending refuses a ring report while the owner still awaits
	// the offer's reply; CodeCallEnded refuses an answer to an ending call.
	CodeOfferPending = "offer_pending"
	CodeCallEnded    = "call_ended"
)

// CapMessages is the hello capability for notes over the trunk. Both
// switches must list it: a peer without it is unusable.
const CapMessages = "messages"
