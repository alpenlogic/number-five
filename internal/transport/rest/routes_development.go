//go:build !production

package rest

import (
	"github.com/alpenlogic/number-five/internal/events"
	"github.com/alpenlogic/number-five/internal/protocol"
	"io"
	"net/http"
	"strconv"
)

func (s *Server) registerDevelopmentRoutes(m *http.ServeMux) {
	m.HandleFunc("POST /messages", s.contact)
	m.HandleFunc("GET /inbox", s.inbox)
	m.HandleFunc("GET /calls/{id}/transcript", s.transcript)
}
func developmentInboxAvailable(s *Server) bool { return s.Inbox != nil }

// noteLinker is a call store that can link notes to the calls they are about.
type noteLinker interface {
	NoteLinkable(id, from, to string) bool
	LinkNote(id, from, to string, seq uint64)
}

func (s *Server) contact(w http.ResponseWriter, r *http.Request) {
	if s.Inbox == nil {
		failure(w, 503, "inbox_unavailable")
		return
	}
	var request protocol.ContactRequest
	if !s.decode(w, r, &request) {
		return
	}
	if s.Trunk != nil && s.Trunk.Routes(request.DestinationVN) {
		// The note lives on the recipient's home switch; nothing is kept
		// or queued here. It names no call: calls are not linked across.
		request.CallID = ""
		message, status, refusal := s.Trunk.SendNote(r.Context(), vn(r), request)
		if refusal != nil {
			writeFailure(w, status, *refusal)
			return
		}
		respond(w, message, nil)
		return
	}
	if !s.known(w, r, request.DestinationVN) {
		return
	}
	// A note names its call only when both parties were on it here; the
	// reply is the same either way, so it never reveals whether a call exists.
	linker, _ := s.Store.(noteLinker)
	if request.CallID != "" && (linker == nil || !linker.NoteLinkable(request.CallID, vn(r), request.DestinationVN)) {
		request.CallID = ""
	}
	message, err := s.Inbox.Post(vn(r), request)
	if err == nil && message.CallID != "" && linker != nil {
		linker.LinkNote(message.CallID, vn(r), message.DestinationVN, message.Sequence)
	}
	if err == nil && s.Events != nil {
		s.Events.Publish(message.DestinationVN, events.Hint{Kind: events.Note, Sequence: message.Sequence})
	}
	message.CallID = ""
	respond(w, message, err)
}

func (s *Server) inbox(w http.ResponseWriter, r *http.Request) {
	if s.Inbox == nil {
		failure(w, 503, "inbox_unavailable")
		return
	}
	query := r.URL.Query().Get("after")
	if query == "" {
		query = "0"
	}
	after, err := strconv.ParseUint(query, 10, 64)
	if err != nil {
		failure(w, 400, "invalid_cursor")
		return
	}
	messages, err := s.Inbox.List(vn(r), after)
	respond(w, messages, err)
}
func (s *Server) transcript(w http.ResponseWriter, r *http.Request) {
	f, err := s.Store.Transcript(r.PathValue("id"), vn(r))
	if err != nil {
		respond(w, nil, err)
		return
	}
	defer f.Close()
	if record := recordFor(r); record != nil {
		record.CallID = r.PathValue("id")
	}
	w.Header().Set("Content-Type", "application/x-ndjson")
	_, _ = io.Copy(w, f)
}

// NoteStore is how a trunk stores notes its peers forward here.
func (s *Server) NoteStore() func(string, protocol.ContactRequest) (protocol.ContactMessage, error) {
	if s.Inbox == nil {
		return nil
	}
	return s.PostNote
}
