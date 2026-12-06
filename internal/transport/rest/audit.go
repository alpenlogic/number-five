package rest

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/alpenlogic/number-five/internal/identity"
	"github.com/alpenlogic/number-five/internal/protocol"
)

// RequestRecord contains only explicitly selected protocol metadata. Never add
// raw bodies, URLs/queries, labels, headers, credentials, or error strings here.
type RequestRecord struct {
	SchemaVersion       int       `json:"schemaVersion"`
	RequestID           string    `json:"requestId"`
	ExperimentID        string    `json:"experimentId,omitempty"`
	Action              string    `json:"action"`
	ReceivedAt          time.Time `json:"receivedAt"`
	CompletedAt         time.Time `json:"completedAt"`
	DurationMs          float64   `json:"durationMs"`
	Method              string    `json:"method"`
	Route               string    `json:"route"`
	VN                  string    `json:"vn"`
	PeerVN              string    `json:"peerVN,omitempty"`
	AssignedVN          string    `json:"assignedVN,omitempty"`
	AccountNumber       string    `json:"accountNumber,omitempty"`
	CallID              string    `json:"callId,omitempty"`
	Sequence            uint64    `json:"sequence,omitempty"`
	ResultCount         *int      `json:"resultCount,omitempty"`
	Status              int       `json:"status"`
	Outcome             string    `json:"outcome"`
	ErrorCode           string    `json:"errorCode,omitempty"`
	ResponseWriteFailed bool      `json:"responseWriteFailed,omitempty"`
}

type auditKey struct{}

// Experiment IDs are operator-chosen measurement labels, not authentication.
// Ignore invalid/oversized labels rather than recording arbitrary header data.
func experimentID(value string) string {
	if len(value) > 64 {
		return ""
	}
	for _, c := range value {
		if !strings.ContainsRune("abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789._-", c) {
			return ""
		}
	}
	return value
}

func actionFor(route string) string {
	switch route {
	case "GET /healthz":
		return "service.health"
	case "GET /service":
		return "service.discover"
	case "POST /accounts":
		return "account.create"
	case "POST /numbers":
		return "number.enroll"
	case "POST /calls":
		return "call.dial"
	case "POST /calls/{id}/answer":
		return "call.answer"
	case "DELETE /calls/{id}/participants/me":
		return "call.disconnect"
	case "POST /calls/{id}/invitations":
		return "call.invite"
	case "DELETE /calls/{id}/invitations/{invitation}":
		return "call.withdraw"
	case "POST /calls/{id}/decline":
		return "call.decline"
	case "DELETE /calls/{id}/connections/{connection}":
		return "call.drop"
	case "POST /calls/{id}/messages":
		return "call.speak"
	case "GET /calls/{id}/events":
		return "call.listen"
	case "GET /calls/{id}/transcript":
		return "call.transcript"
	case "GET /calls/{id}":
		return "call.status"
	case "GET /invitations":
		return "call.invitations"
	case "POST /messages":
		return "contact.submit"
	case "GET /inbox":
		return "contact.listen"
	default:
		return "http.request"
	}
}

func recordFor(r *http.Request) *RequestRecord {
	record, _ := r.Context().Value(auditKey{}).(*RequestRecord)
	return record
}

func withRecord(r *http.Request, record *RequestRecord) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), auditKey{}, record))
}

// Only inspect typed, successful results; never capture the response bytes.
func auditResult(w http.ResponseWriter, value any) {
	response, ok := w.(*statusWriter)
	if !ok || response.record == nil {
		return
	}
	a := response.record
	switch result := value.(type) {
	case identity.Registration:
		a.AssignedVN = result.VN
	case accountCreated:
		a.AccountNumber = result.AccountNumber // never the holder's details
	case protocol.Status:
		a.CallID, a.Sequence = result.CallID, result.LastSequence
		if a.VN == result.Caller {
			a.PeerVN = result.Callee
		} else {
			a.PeerVN = result.Caller
		}
	case protocol.Event:
		a.CallID, a.Sequence = result.CallID, result.Sequence
	case protocol.ContactMessage:
		a.PeerVN, a.Sequence = result.DestinationVN, result.Sequence
	case protocol.Events:
		n := len(result.Events)
		a.ResultCount = &n
		if n > 0 {
			a.CallID, a.Sequence = result.Events[n-1].CallID, result.Events[n-1].Sequence
		}
	case protocol.Inbox:
		n := len(result.Messages)
		a.ResultCount = &n
		if n > 0 {
			a.Sequence = result.Messages[n-1].Sequence
		}
	case []protocol.Status:
		n := len(result)
		a.ResultCount = &n
	}
}
