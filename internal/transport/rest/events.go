package rest

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/alpenlogic/number-five/internal/events"
)

// streamEvents holds GET /events open, writing best-effort activity hints
// and a dial tone (§11). A hint carries only identifiers the number may
// already read; the receiver reads state through the ordinary requests. The
// credential is rechecked at every dial tone, and between hints once a tone
// is due, so a revoked or disconnected number loses its stream within about
// one interval however busy the stream is.
func (s *Server) streamEvents(w http.ResponseWriter, r *http.Request) {
	if s.Events == nil {
		failure(w, http.StatusNotFound, "not_found")
		return
	}
	me := vn(r)
	stream, err := s.Events.Open(me)
	if errors.Is(err, events.ErrLimit) {
		failure(w, http.StatusTooManyRequests, events.ErrLimit.Error())
		return
	}
	if err != nil {
		failure(w, http.StatusServiceUnavailable, "unavailable")
		return
	}
	defer stream.Close()
	rc := http.NewResponseController(w)
	tone := s.dialTone()
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)
	var id uint64
	send := func(kind string, data any) bool {
		body, err := json.Marshal(data)
		if err != nil {
			return false
		}
		id++
		// A receiver that stops reading for a whole interval is dropped.
		_ = rc.SetWriteDeadline(time.Now().Add(tone))
		if _, err := fmt.Fprintf(w, "id: %d\nevent: %s\ndata: %s\n\n", id, kind, body); err != nil {
			return false
		}
		return rc.Flush() == nil
	}
	dialTone := func() bool {
		return send("dialtone", map[string]string{"at": time.Now().UTC().Format(time.RFC3339)})
	}
	if !dialTone() {
		return
	}
	token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	ticker := time.NewTicker(tone)
	defer ticker.Stop()
	check := func() bool {
		now, err := s.authenticate(r, token)
		return err == nil && now == me && dialTone()
	}
	for {
		select {
		case <-r.Context().Done():
			return
		case <-s.Events.Done():
			return
		case <-ticker.C:
			if !check() {
				return
			}
		case <-stream.Ready():
			for _, h := range stream.Take() {
				// A batch of slow writes must not postpone a due recheck.
				select {
				case <-ticker.C:
					if !check() {
						return
					}
				default:
				}
				if !send(h.Kind, hintData(h)) {
					return
				}
			}
		}
	}
}

// hintData is a hint's wire data: identifiers only, omitted when empty.
func hintData(h events.Hint) map[string]any {
	d := map[string]any{}
	if h.CallID != "" {
		d["callId"] = h.CallID
	}
	if h.InvitationID != "" {
		d["invitationId"] = h.InvitationID
	}
	if h.Kind == events.Note || h.Kind == events.Call {
		d["sequence"] = h.Sequence
	}
	return d
}

// dialTone is the configured interval, 30 seconds by default.
func (s *Server) dialTone() time.Duration {
	if s.DialTone > 0 {
		return s.DialTone
	}
	return 30 * time.Second
}
