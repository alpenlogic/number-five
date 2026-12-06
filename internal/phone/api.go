package phone

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/alpenlogic/number-five/internal/address"
	"github.com/alpenlogic/number-five/internal/assignment"
)

const (
	maxBody  = 2 << 20
	maxText  = 1 << 20
	pageSize = 100
	maxPage  = 500
)

// keepAlive is how often an idle event stream sends a comment and rechecks
// its client's token.
var keepAlive = 15 * time.Second

type clientKey struct{}

type apiError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func reply(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func refuse(w http.ResponseWriter, status int, code, message string) {
	reply(w, status, apiError{code, message})
}

func failed(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ErrUnknown):
		refuse(w, http.StatusNotFound, "not_found", "no such contact")
	case errors.Is(err, ErrConflict):
		refuse(w, http.StatusConflict, "message_id_conflict", err.Error())
	case errors.Is(err, ErrCursor):
		refuse(w, http.StatusBadRequest, "invalid_cursor", err.Error())
	default:
		refuse(w, http.StatusInternalServerError, "internal", "the phone could not complete the request")
	}
}

// Handler serves the phone API (specs/5xb.md §11, "Phone service").
func (s *Service) Handler() http.Handler {
	m := http.NewServeMux()
	m.HandleFunc("GET /v1/status", s.getStatus)
	m.HandleFunc("GET /v1/contacts", s.getContacts)
	m.HandleFunc("GET /v1/contacts/{vn}", s.getContact)
	m.HandleFunc("PUT /v1/contacts/{vn}", s.putContact)
	m.HandleFunc("GET /v1/contacts/{vn}/messages", s.getMessages)
	m.HandleFunc("POST /v1/contacts/{vn}/read", s.postRead)
	m.HandleFunc("POST /v1/messages", s.postMessage)
	m.HandleFunc("GET /v1/changes", s.getChanges)
	m.HandleFunc("GET /v1/events", s.getEvents)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name, err := s.authenticate(r)
		if errors.Is(err, ErrUnknown) {
			refuse(w, http.StatusUnauthorized, "unauthorized", "a client token is required")
			return
		}
		if err != nil {
			failed(w, err)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, maxBody)
		m.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), clientKey{}, name)))
	})
}

func (s *Service) authenticate(r *http.Request) (string, error) {
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || token == "" {
		return "", ErrUnknown
	}
	return s.Store.ClientFor(r.Context(), token)
}

func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	if d.Decode(v) != nil || d.Decode(&struct{}{}) != io.EOF {
		refuse(w, http.StatusBadRequest, "invalid_request", "the body must be one JSON object with only the documented fields")
		return false
	}
	return true
}

// number reads a path's VN.
func number(w http.ResponseWriter, r *http.Request) (string, bool) {
	vn := r.PathValue("vn")
	if !address.ValidVN(vn) {
		refuse(w, http.StatusBadRequest, "invalid_number", "not a canonical number")
		return "", false
	}
	return vn, true
}

// query reads a non-negative integer parameter.
func query(w http.ResponseWriter, r *http.Request, name string, def int64) (int64, bool) {
	raw := r.URL.Query().Get(name)
	if raw == "" {
		return def, true
	}
	n, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || n < 0 {
		refuse(w, http.StatusBadRequest, "invalid_request", name+" must be a non-negative integer")
		return 0, false
	}
	return n, true
}

func limit(w http.ResponseWriter, r *http.Request) (int, bool) {
	n, ok := query(w, r, "limit", pageSize)
	if ok && n == 0 {
		refuse(w, http.StatusBadRequest, "invalid_request", "limit must be at least 1")
		return 0, false
	}
	return int(min(n, maxPage)), ok
}

func (s *Service) getStatus(w http.ResponseWriter, r *http.Request) {
	st, err := s.Status(r.Context())
	if err != nil {
		failed(w, err)
		return
	}
	reply(w, http.StatusOK, st)
}

func (s *Service) getContacts(w http.ResponseWriter, r *http.Request) {
	c, err := s.Store.Contacts(r.Context())
	if err != nil {
		failed(w, err)
		return
	}
	reply(w, http.StatusOK, map[string]any{"contacts": c})
}

func (s *Service) contact(w http.ResponseWriter, r *http.Request, vn string) {
	c, err := s.Store.Contact(r.Context(), vn)
	if err != nil {
		failed(w, err)
		return
	}
	reply(w, http.StatusOK, c)
}

func (s *Service) getContact(w http.ResponseWriter, r *http.Request) {
	if vn, ok := number(w, r); ok {
		s.contact(w, r, vn)
	}
}

func (s *Service) putContact(w http.ResponseWriter, r *http.Request) {
	vn, ok := number(w, r)
	if !ok {
		return
	}
	var in struct {
		Label *string `json:"label"`
	}
	if !decode(w, r, &in) {
		return
	}
	if in.Label == nil || (*in.Label != "" && !assignment.ValidName(*in.Label)) {
		refuse(w, http.StatusBadRequest, "invalid_label", `a label is up to 64 printable characters, without < > " or &, and no leading or trailing spaces; empty clears it`)
		return
	}
	if vn == s.Number {
		refuse(w, http.StatusBadRequest, "invalid_number", "that is this phone's own number")
		return
	}
	if err := s.Store.SetLabel(r.Context(), vn, *in.Label); err != nil {
		failed(w, err)
		return
	}
	s.notify()
	s.contact(w, r, vn)
}

func (s *Service) getMessages(w http.ResponseWriter, r *http.Request) {
	vn, ok := number(w, r)
	if !ok {
		return
	}
	before, ok := query(w, r, "before", 0)
	if !ok {
		return
	}
	n, ok := limit(w, r)
	if !ok {
		return
	}
	m, err := s.Store.Messages(r.Context(), vn, before, n)
	if err != nil {
		failed(w, err)
		return
	}
	reply(w, http.StatusOK, map[string]any{"messages": m})
}

func (s *Service) postRead(w http.ResponseWriter, r *http.Request) {
	vn, ok := number(w, r)
	if !ok {
		return
	}
	var in struct {
		Through int64 `json:"through"`
	}
	if !decode(w, r, &in) {
		return
	}
	if err := s.Store.MarkRead(r.Context(), vn, in.Through); err != nil {
		failed(w, err)
		return
	}
	s.notify()
	s.contact(w, r, vn)
}

func (s *Service) postMessage(w http.ResponseWriter, r *http.Request) {
	var in struct {
		To        string `json:"to"`
		MessageID string `json:"messageId"`
		Text      string `json:"text"`
	}
	if !decode(w, r, &in) {
		return
	}
	switch {
	case !address.ValidVN(in.To) || in.To == s.Number:
		refuse(w, http.StatusBadRequest, "invalid_number", "to must be another canonical number")
	case in.MessageID == "" || len(in.MessageID) > 128 || !utf8.ValidString(in.MessageID):
		refuse(w, http.StatusBadRequest, "invalid_message_id", "messageId is required, up to 128 bytes, and new for each message")
	case strings.TrimSpace(in.Text) == "" || len(in.Text) > maxText:
		refuse(w, http.StatusBadRequest, "invalid_text", "text must not be blank or over 1 MiB")
	default:
		name, _ := r.Context().Value(clientKey{}).(string)
		m, err := s.Send(r.Context(), name, in.To, in.MessageID, in.Text)
		if err != nil {
			failed(w, err)
			return
		}
		reply(w, http.StatusOK, m)
	}
}

func (s *Service) getChanges(w http.ResponseWriter, r *http.Request) {
	after, ok := query(w, r, "after", 0)
	if !ok {
		return
	}
	n, ok := limit(w, r)
	if !ok {
		return
	}
	c, err := s.Store.Changes(r.Context(), after, n)
	if err != nil {
		failed(w, err)
		return
	}
	next := after
	if len(c) > 0 {
		next = c[len(c)-1].Rev
	}
	reply(w, http.StatusOK, map[string]any{"changes": c, "next": next, "more": len(c) == n})
}

// getEvents streams revision hints. Each says only that something changed;
// the client reads /v1/changes from its own cursor. A fresh stream always
// starts with one, so nothing is missed between streams.
func (s *Service) getEvents(w http.ResponseWriter, r *http.Request) {
	rc := http.NewResponseController(w)
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	t := time.NewTicker(keepAlive)
	defer t.Stop()
	write := func(format string, args ...any) bool {
		// A client that stops reading is dropped.
		_ = rc.SetWriteDeadline(time.Now().Add(keepAlive))
		_, err := fmt.Fprintf(w, format, args...)
		return err == nil && rc.Flush() == nil
	}
	for {
		changed := s.Changed() // taken before reading, so no change is missed
		st, err := s.Status(r.Context())
		if err != nil || !write("id: %d\nevent: change\ndata: {\"rev\":%d,\"connected\":%t}\n\n", st.Rev, st.Rev, st.Connected) {
			return
		}
		for waiting := true; waiting; {
			select {
			case <-r.Context().Done():
				return
			case <-s.done():
				return
			case <-changed:
				waiting = false
			case <-t.C:
				if _, err := s.authenticate(r); err != nil || !write(": keep-alive\n\n") {
					return
				}
			}
		}
	}
}
