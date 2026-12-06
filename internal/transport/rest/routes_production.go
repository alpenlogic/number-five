//go:build production

package rest

import (
	"net/http"

	"github.com/alpenlogic/number-five/internal/protocol"
)

// Plaintext contact notes are not the planned bounded encrypted voicemail.
// No legacy note or transcript handlers are compiled into this profile.
func (*Server) registerDevelopmentRoutes(*http.ServeMux) {}
func developmentInboxAvailable(*Server) bool             { return false }

// NoteStore is nil: this profile keeps no notes, so a trunk refuses them.
func (*Server) NoteStore() func(string, protocol.ContactRequest) (protocol.ContactMessage, error) {
	return nil
}
