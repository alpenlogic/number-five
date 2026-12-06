package rest

import (
	"context"
	"io"
	"time"

	"github.com/alpenlogic/number-five/internal/identity"
	"github.com/alpenlogic/number-five/internal/protocol"
)

// These are the operations consumed by the HTTP layer, not a generic database
// interface. Alternate persistence/owner-routing implementations can preserve
// the wire protocol. These interfaces alone do not provide multi-instance HA.
type CallStore interface {
	Create(string, protocol.Dial) (protocol.Status, error)
	Status(string, string) (protocol.Status, error)
	Answer(string, string) (protocol.Status, error)
	// Multiparty: bridge invitations and their outcomes.
	Invite(string, string, protocol.Invite, string) (protocol.Status, error)
	AnswerInvitation(string, string, string) (protocol.Status, error)
	Decline(string, string, string) (protocol.Status, error)
	Withdraw(string, string, string) (protocol.Status, error)
	Disconnect(string, string, string) (protocol.Status, error)
	Speak(string, string, protocol.Message) (protocol.Event, error)
	Leave(string, string) (protocol.Status, error)
	Invitations(context.Context, string, time.Duration) ([]protocol.Status, error)
	Events(context.Context, string, string, uint64, time.Duration) (protocol.Events, error)
	Transcript(string, string) (io.ReadCloser, error)
}

type NumberRegistry interface {
	CreateAccount(context.Context, identity.AccountDetails) (identity.Account, error)
	Enroll(ctx context.Context, accountCredential, name string) (identity.Registration, error)
	ResolveCredential(context.Context, string) (string, error)
	KnownNumber(context.Context, string) (bool, error)
	DisplayName(context.Context, string) (string, error)
	SwitchID() string
}

type ContactInbox interface {
	Post(string, protocol.ContactRequest) (protocol.ContactMessage, error)
	List(string, uint64) (protocol.Inbox, error)
}
