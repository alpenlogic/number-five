package federation

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/alpenlogic/number-five/internal/calls"
	"github.com/alpenlogic/number-five/internal/protocol"
)

// Handler serves peers on the trunk listener. Every request is attributed to
// the configured peer whose pinned certificate the connection presented.
func (t *Trunk) Handler() http.Handler {
	m := http.NewServeMux()
	m.HandleFunc("GET /trunk/v1/hello", t.serveHello)
	m.HandleFunc("POST /trunk/v1/offers", t.serveOffer)
	m.HandleFunc("DELETE /trunk/v1/offers/{id}", t.serveCancel)
	m.HandleFunc("POST /trunk/v1/departures", t.serveDeparture)
	m.HandleFunc("POST /trunk/v1/messages", t.serveNote)
	m.HandleFunc("GET /trunk/v1/calls/{id}/probe", t.serveProbe)
	m.HandleFunc("POST /trunk/v1/calls/{id}/answer", t.serveAnswer)
	m.HandleFunc("POST /trunk/v1/calls/{id}/unanswered", t.serveUnanswered)
	m.HandleFunc("DELETE /trunk/v1/calls/{id}/participants/{vn}", t.serveHangup)
	m.HandleFunc("POST /trunk/v1/calls/{id}/messages", t.serveMessage)
	m.HandleFunc("GET /trunk/v1/calls/{id}/events", t.serveEvents)
	m.HandleFunc("GET /trunk/v1/calls/{id}", t.serveStatus)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.TLS == nil || len(r.TLS.PeerCertificates) == 0 || t.byPin[Pin(r.TLS.PeerCertificates[0])] == "" {
			http.NotFound(w, r)
			return
		}
		p := t.peers[t.from(r)]
		select {
		case p.inbound <- struct{}{}:
			defer func() { <-p.inbound }()
		default:
			t.logf("peer %s at its inbound request bound", p.cfg.SwitchID)
			t.congested(w)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		m.ServeHTTP(w, r)
	})
}

// from is the authenticated peer's switch ID.
func (t *Trunk) from(r *http.Request) string {
	return t.byPin[Pin(r.TLS.PeerCertificates[0])]
}

func (t *Trunk) reply(w http.ResponseWriter, status int, r Result) {
	r.OwnerInstanceID = t.opt.InstanceID
	if d := t.disclose.Load(); r.Status != nil && d != nil {
		// The owner's own classification and notices travel with its status,
		// so a remote subscriber can check a SWITCH_NOTICE against them.
		if st, ok := (*d)(*r.Status).(protocol.Status); ok {
			r.Status = &st
		}
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(r)
}

func (t *Trunk) fail(w http.ResponseWriter, generation uint64, err error) {
	status, body := t.opt.ErrorFor(err)
	if errors.Is(err, calls.ErrForbidden) {
		// A peer learns nothing about calls that are not its business.
		status, body = http.StatusNotFound, protocol.APIError{Code: calls.ErrNotFound.Error()}
	}
	t.reply(w, status, Result{Generation: generation, Error: &body})
}

func (t *Trunk) hidden(w http.ResponseWriter) {
	t.reply(w, http.StatusNotFound, Result{Error: &protocol.APIError{Code: calls.ErrNotFound.Error()}})
}

func (t *Trunk) decode(w http.ResponseWriter, r *http.Request, v any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, int64(t.opt.Profile.MaxMessageBytes*6+envelopeBytes))
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	if d.Decode(v) != nil || d.Decode(new(any)) != io.EOF {
		t.reply(w, http.StatusBadRequest, Result{Error: &protocol.APIError{Code: "invalid_json"}})
		return false
	}
	return true
}

func (t *Trunk) serveHello(w http.ResponseWriter, r *http.Request) {
	h := Hello{SwitchID: t.opt.SwitchID, InstanceID: t.opt.InstanceID, TrunkVersion: TrunkVersion, ProtocolVersion: 3, Capabilities: []string{CapMessages}, Now: t.opt.now().UTC(), Profile: t.opt.Profile}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(h)
}

// act reads a home-to-owner request's correlation from the query string and
// applies the origin rule: the acting VN belongs to the authenticated peer,
// and the request is for this owner instance.
func (t *Trunk) act(w http.ResponseWriter, r *http.Request, a Act) (Act, bool) {
	if prefix(a.VN) != t.from(r) {
		t.hidden(w)
		return a, false
	}
	if a.OwnerInstanceID != t.opt.InstanceID {
		t.reply(w, http.StatusNotFound, Result{Generation: a.Generation, Error: &protocol.APIError{Code: calls.ErrNotFound.Error()}})
		return a, false
	}
	return a, true
}

func queryAct(r *http.Request) Act {
	g, _ := strconv.ParseUint(r.URL.Query().Get("generation"), 10, 64)
	return Act{VN: r.URL.Query().Get("vn"), Generation: g, OwnerInstanceID: r.URL.Query().Get("ownerInstanceId")}
}

func (t *Trunk) serveProbe(w http.ResponseWriter, r *http.Request) {
	a := queryAct(r)
	a.OwnerInstanceID = t.opt.InstanceID // a probe is valid against any instance
	if _, ok := t.act(w, r, a); !ok {
		return
	}
	t.reply(w, http.StatusOK, Result{Generation: a.Generation, Membership: t.opt.Engine.Probe(r.PathValue("id"), a.VN)})
}

func (t *Trunk) serveAnswer(w http.ResponseWriter, r *http.Request) {
	var a Act
	if !t.decode(w, r, &a) {
		return
	}
	if _, ok := t.act(w, r, a); !ok {
		return
	}
	st, err := t.opt.Engine.AnswerRemote(r.PathValue("id"), a.VN, a.Generation)
	if errors.Is(err, calls.ErrCallEnding) {
		// Ending unanswered: the callee never connects, and the home learns
		// the end from the departure.
		t.reply(w, http.StatusGone, Result{Generation: a.Generation, Error: &protocol.APIError{Code: CodeCallEnded}})
		return
	}
	if err != nil {
		t.fail(w, a.Generation, err)
		return
	}
	t.reply(w, http.StatusOK, Result{Generation: a.Generation, Status: &st})
}

// serveUnanswered ends a call whose remote callee's home settled the ring
// unanswered at its deadline, with the home's deposit.
func (t *Trunk) serveUnanswered(w http.ResponseWriter, r *http.Request) {
	var u Unanswered
	if !t.decode(w, r, &u) {
		return
	}
	if _, ok := t.act(w, r, u.Act); !ok {
		return
	}
	id, p := r.PathValue("id"), t.peers[t.from(r)]
	if t.offerPending(p, id) {
		t.reply(w, http.StatusConflict, Result{Generation: u.Generation, Error: &protocol.APIError{Code: CodeOfferPending}})
		return
	}
	st, ended, err := t.opt.Engine.UnansweredRemote(id, u.VN, u.Generation, u.MessageDeposit)
	if err != nil {
		t.fail(w, u.Generation, err)
		return
	}
	if ended {
		t.mu.Lock()
		delete(p.owned, id)
		t.mu.Unlock()
	}
	t.reply(w, http.StatusOK, Result{Generation: u.Generation, Terminal: ended, Status: &st})
}

func (t *Trunk) serveHangup(w http.ResponseWriter, r *http.Request) {
	a := queryAct(r)
	a.VN = r.PathValue("vn")
	if _, ok := t.act(w, r, a); !ok {
		return
	}
	st, err := t.opt.Engine.EndRemote(r.PathValue("id"), a.VN, a.Generation)
	if err != nil {
		t.fail(w, a.Generation, err)
		return
	}
	t.reply(w, http.StatusOK, Result{Generation: a.Generation, Terminal: true, Status: &st})
}

func (t *Trunk) serveMessage(w http.ResponseWriter, r *http.Request) {
	var s Said
	if !t.decode(w, r, &s) {
		return
	}
	if _, ok := t.act(w, r, s.Act); !ok {
		return
	}
	id := r.PathValue("id")
	if err := t.opt.Engine.CheckRemote(id, s.VN, s.Generation); err != nil {
		t.fail(w, s.Generation, err)
		return
	}
	e, err := t.opt.Engine.Speak(id, s.VN, s.Message)
	if err != nil {
		t.fail(w, s.Generation, err)
		return
	}
	t.reply(w, http.StatusOK, Result{Generation: s.Generation, Event: &e})
}

func (t *Trunk) serveEvents(w http.ResponseWriter, r *http.Request) {
	a := queryAct(r)
	if _, ok := t.act(w, r, a); !ok {
		return
	}
	after, err1 := strconv.ParseUint(r.URL.Query().Get("after"), 10, 64)
	ms, err2 := strconv.ParseInt(r.URL.Query().Get("waitMs"), 10, 64)
	if err1 != nil || err2 != nil || ms < 0 || ms > t.opt.Profile.MaxWaitMs {
		t.reply(w, http.StatusBadRequest, Result{Error: &protocol.APIError{Code: "invalid_request"}})
		return
	}
	id := r.PathValue("id")
	if err := t.opt.Engine.CheckRemote(id, a.VN, a.Generation); err != nil {
		t.fail(w, a.Generation, err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), time.Duration(ms)*time.Millisecond+controlDeadline)
	defer cancel()
	out, err := t.opt.Engine.Events(ctx, id, a.VN, after, time.Duration(ms)*time.Millisecond)
	if err != nil {
		t.fail(w, a.Generation, err)
		return
	}
	t.reply(w, http.StatusOK, Result{Generation: a.Generation, Events: &out})
}

func (t *Trunk) serveStatus(w http.ResponseWriter, r *http.Request) {
	a := queryAct(r)
	if _, ok := t.act(w, r, a); !ok {
		return
	}
	id := r.PathValue("id")
	if err := t.opt.Engine.CheckRemote(id, a.VN, a.Generation); err != nil {
		t.fail(w, a.Generation, err)
		return
	}
	st, err := t.opt.Engine.Status(id, a.VN)
	if err != nil {
		t.fail(w, a.Generation, err)
		return
	}
	t.reply(w, http.StatusOK, Result{Generation: a.Generation, Status: &st})
}
