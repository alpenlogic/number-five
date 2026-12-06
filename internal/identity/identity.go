// Package identity defines the administrative boundary: accounts, the numbers
// enrolled under them and their credentials. The embedded SQLite backend
// (internal/adminstore) implements Store; other implementer backends may.
package identity

import (
	"context"
	"time"
)

// DefaultActiveCallLimit is every number's active-call limit unless an
// account holder's service provisions more.
const DefaultActiveCallLimit = 1

// AccountDetails is an account holder's contact information. It is
// administrative data: never shown in caller ID, events, logs or tool output.
type AccountDetails struct {
	FirstName  string `json:"firstName"`
	LastName   string `json:"lastName"`
	Email      string `json:"email"`
	Country    string `json:"country"`
	PostalCode string `json:"postalCode"`
}

// Account is what creating an account returns to its holder. The credential
// authenticates account management only, never calls, notes or the inbox.
type Account struct {
	AccountNumber string    `json:"accountNumber"`
	Credential    string    `json:"credential"`
	CreatedAt     time.Time `json:"createdAt"`
}

// Registration is a number enrolled under an account, returned once to the
// account holder, who passes the VN credential to the number's consumer.
type Registration struct {
	VN         string    `json:"vn"`
	Credential string    `json:"credential"`
	Name       string    `json:"name"`
	CreatedAt  time.Time `json:"createdAt"`
}

// Store is the context-aware administrative boundary. An outage is reported
// as calls.ErrUnavailable, distinct from an unknown number or a bad
// credential.
type Store interface {
	// CreateAccount validates and records an account holder's details.
	CreateAccount(context.Context, AccountDetails) (Account, error)
	// Enroll allocates a number under the account whose credential is
	// given; an empty name gets a generated one. A wrong account
	// credential is calls.ErrForbidden.
	Enroll(ctx context.Context, accountCredential, name string) (Registration, error)
	// ResolveCredential maps a number's credential to its VN, or "" for an
	// unknown one. Account credentials never resolve here.
	ResolveCredential(context.Context, string) (string, error)
	KnownNumber(context.Context, string) (bool, error)
	// DisplayName is a number's untrusted presentation name, for caller ID.
	DisplayName(context.Context, string) (string, error)
	// ActiveCallLimit returns a positive provisioned limit. Unknown VNs return
	// ErrNotFound; an unavailable/canceled store returns ErrUnavailable.
	ActiveCallLimit(context.Context, string) (int, error)
	// SwitchID is this logical switch's persistent identity.
	SwitchID() string
	Close() error
}
