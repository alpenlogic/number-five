package rest

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/alpenlogic/number-five/internal/address"
	"github.com/alpenlogic/number-five/internal/calls"
	"github.com/alpenlogic/number-five/internal/events"
	"github.com/alpenlogic/number-five/internal/identity"
	"github.com/alpenlogic/number-five/internal/protocol"
)

type Server struct {
	Store             CallStore
	Inbox             ContactInbox
	Registry          NumberRegistry
	AllowRegistration bool
	RequestLog        io.Writer
	OnLogError        func(error)
	auditMu           sync.Mutex
	auditFailed       bool
	// Credentials are fixed numbers outside the registry, for tests only: no
	// configuration sets them.
	Credentials map[string]string
	MaxWait     time.Duration
	MaxBody     int64
	// NetworkType, "public" or "private", is disclosed on every call status
	// a participant receives and in discovery.
	NetworkType string
	// Trunk, when set, carries calls to and from configured peer switches
	// (§12); nil keeps every call local.
	Trunk Trunk
	// Events, when set, serves GET /events (§11) with a dial tone every
	// DialTone (default 30 seconds).
	Events   *events.Hub
	DialTone time.Duration
}

// Trunk is the switch's vtrunks as the subscriber REST layer uses them.
type Trunk interface {
	// Routes reports whether a configured peer is vn's home switch.
	Routes(vn string) bool
	// Offer rings a remote callee for a call just created here, for ring,
	// carrying the dial's message; a non-nil error body is the refusal to
	// give the caller.
	Offer(ctx context.Context, st protocol.Status, callerName string, ring time.Duration, m *protocol.DialMessage) (int, *protocol.APIError)
	// Forwards reports whether vn's request about the call goes to its
	// owner over a trunk, and Serve forwards it.
	Forwards(callID, vn string) bool
	Serve(w http.ResponseWriter, r *http.Request, callID, vn, op string, disclose func(any) any)
	// SendNote forwards a note to its recipient's home switch; a non-nil
	// error body is the failure to give the sender, with its delivery.
	SendNote(ctx context.Context, source string, r protocol.ContactRequest) (protocol.ContactMessage, int, *protocol.APIError)
	// Invitations lists vn's ringing trunk calls; Changed wakes listings.
	Invitations(vn string) []protocol.Status
	Changed() <-chan struct{}
}

// forwarded serves a call request over the trunk when the call is owned by
// another switch, reporting whether it did. Bridging is not carried.
func (s *Server) forwarded(w http.ResponseWriter, r *http.Request, op string) bool {
	if s.Trunk == nil || !s.Trunk.Forwards(r.PathValue("id"), vn(r)) {
		return false
	}
	if op == "" {
		failure(w, http.StatusForbidden, calls.ErrFederationUnsupported.Error())
		return true
	}
	s.Trunk.Serve(w, r, r.PathValue("id"), vn(r), op, s.disclose)
	return true
}

// maintenance is the switch's current restart warning, or nil.
func (s *Server) maintenance() *protocol.Maintenance {
	if m, ok := s.Store.(interface {
		CurrentMaintenance() *protocol.Maintenance
	}); ok {
		return m.CurrentMaintenance()
	}
	return nil
}

// license is the switch's current license expiry warning, or nil.
func (s *Server) license() *protocol.LicenseNotice {
	if l, ok := s.Store.(interface {
		CurrentLicense() *protocol.LicenseNotice
	}); ok {
		return l.CurrentLicense()
	}
	return nil
}

// disclose adds the switch's classification and any restart or license
// warning to call statuses, so every caller, callee and invitee learns them
// before and when connecting, from the switch itself.
func (s *Server) disclose(v any) any {
	notice, license := s.maintenance(), s.license()
	switch t := v.(type) {
	case protocol.Status:
		t.NetworkType, t.Maintenance, t.License = s.NetworkType, notice, license
		return t
	case []protocol.Status:
		for i := range t {
			t[i].NetworkType, t[i].Maintenance, t[i].License = s.NetworkType, notice, license
		}
		return t
	}
	return v
}

// refuseForMaintenance answers a dial or invitation refused during an
// announced restart: 503 switch_maintenance, retry after the estimated end
// of the downtime.
func (s *Server) refuseForMaintenance(w http.ResponseWriter) {
	retry := int64(60)
	if m := s.maintenance(); m != nil {
		retry = max(1, (m.RestartInMs+999)/1000+m.EstimatedDowntimeSeconds)
	}
	w.Header().Set("Retry-After", strconv.FormatInt(retry, 10))
	failure(w, http.StatusServiceUnavailable, calls.ErrMaintenance.Error())
}

// refuseForAudit answers a dial or invitation refused while a private
// switch's enabled audit cannot write: 503 audit_unavailable. Retry-After is
// a hint; admission reopens once audit writes succeed again.
func (s *Server) refuseForAudit(w http.ResponseWriter) {
	w.Header().Set("Retry-After", "5")
	failure(w, http.StatusServiceUnavailable, calls.ErrAuditUnavailable.Error())
}

func (s *Server) Handler() http.Handler {
	if d, ok := s.Trunk.(interface{ SetDisclose(func(any) any) }); ok {
		// Statuses this switch owns carry its own notices to remote callees.
		d.SetDisclose(s.disclose)
	}
	m := http.NewServeMux()
	m.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) })
	m.HandleFunc("GET /service", func(w http.ResponseWriter, r *http.Request) {
		svc := map[string]any{"protocolVersion": 3, "selfRegistration": s.AllowRegistration && s.Registry != nil, "contactInbox": developmentInboxAvailable(s), "developmentTracing": calls.DevelopmentTracing, "authentication": "bearer", "idlePollMs": 2000}
		if s.Registry != nil {
			svc["switchId"] = s.Registry.SwitchID()
		}
		if s.NetworkType != "" {
			svc["networkType"] = s.NetworkType
		}
		if s.MaxWait > 0 {
			svc["maxWaitMs"] = s.MaxWait.Milliseconds()
		}
		if m := s.maintenance(); m != nil {
			svc["maintenance"] = m
		}
		if l := s.license(); l != nil {
			svc["license"] = l
		}
		if rw, ok := s.Store.(interface{ RetryWindow() time.Duration }); ok {
			svc["compactRetryAck"] = true
			svc["retryWindowMs"] = rw.RetryWindow().Milliseconds()
		}
		if rw, ok := s.Store.(interface{ ReplayWindowBytes() int }); ok {
			svc["replayWindowBytes"] = rw.ReplayWindowBytes()
		}
		if l, ok := s.Store.(interface{ ParticipantLease() time.Duration }); ok {
			svc["participantLeaseMs"] = l.ParticipantLease().Milliseconds()
		}
		if m, ok := s.Store.(interface{ MaxMessageBytes() int }); ok {
			svc["maxMessageBytes"] = m.MaxMessageBytes()
		}
		if s.Events != nil {
			// Trunk calls are not hinted yet: with a trunk, the stream does
			// not cover every notification, and stream-only clients refuse it.
			svc["events"] = map[string]any{"dialToneMs": s.dialTone().Milliseconds(), "maxEventStreamsPerNumber": s.Events.PerNumber(), "complete": s.Trunk == nil}
		}
		if m, ok := s.Store.(interface{ MaxParticipants() int }); ok {
			svc["multiparty"] = true
			svc["maxParticipants"] = m.MaxParticipants()
			svc["maxPendingInvitationsPerCall"] = calls.MaxPendingInvitationsPerCall
			svc["maxPendingInvitationsPerVN"] = calls.MaxPendingInvitationsPerVN
		}
		respond(w, svc, nil)
	})
	m.HandleFunc("POST /accounts", s.createAccount)
	m.HandleFunc("POST /numbers", s.register)
	m.HandleFunc("POST /calls", s.dial)
	m.HandleFunc("GET /invitations", s.invitations)
	m.HandleFunc("GET /calls/{id}", s.status)
	m.HandleFunc("POST /calls/{id}/answer", s.answer)
	m.HandleFunc("POST /calls/{id}/invitations", s.invite)
	m.HandleFunc("DELETE /calls/{id}/invitations/{invitation}", s.withdraw)
	m.HandleFunc("POST /calls/{id}/decline", s.decline)
	m.HandleFunc("DELETE /calls/{id}/connections/{connection}", s.disconnect)
	m.HandleFunc("POST /calls/{id}/messages", s.message)
	m.HandleFunc("GET /calls/{id}/events", s.events)
	m.HandleFunc("DELETE /calls/{id}/participants/me", s.leave)
	m.HandleFunc("GET /events", s.streamEvents)
	s.registerDevelopmentRoutes(m)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		started := time.Now()
		_, route := m.Handler(r)
		record := &RequestRecord{SchemaVersion: 1, RequestID: calls.ID(), ExperimentID: experimentID(r.Header.Get("X-VPhone-Experiment-ID")), Action: actionFor(route), ReceivedAt: started.UTC(), Method: r.Method, Route: route}
		r = withRecord(r, record)
		w.Header().Set("X-Request-ID", record.RequestID)
		if s.RequestLog != nil {
			status := &statusWriter{ResponseWriter: w, record: record}
			w = status
			defer s.writeAudit(record, started, status)
		}
		w.Header().Set("Cache-Control", "no-store")
		if r.URL.Path == "/healthz" || r.URL.Path == "/service" && r.Method == "GET" || r.URL.Path == "/numbers" && r.Method == "POST" || r.URL.Path == "/accounts" && r.Method == "POST" {
			m.ServeHTTP(w, r)
			return
		}
		vn := ""
		if strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") {
			var err error
			vn, err = s.authenticate(r, strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
			if err != nil {
				failure(w, http.StatusServiceUnavailable, "unavailable")
				return
			}
		}
		if vn == "" {
			failure(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		// Never use a caller-supplied identity header.
		record.VN = vn
		r.Header.Set("X-Authenticated-VN", vn)
		m.ServeHTTP(w, r)
	})
}

// authenticate resolves a bearer credential to its VN, or "" when it names
// none; an error means the registry could not answer.
func (s *Server) authenticate(r *http.Request, token string) (string, error) {
	vn := ""
	for candidate, secret := range s.Credentials {
		if secret != "" && subtle.ConstantTimeCompare([]byte(secret), []byte(token)) == 1 {
			vn = candidate
		}
	}
	if vn == "" && s.Registry != nil {
		return s.Registry.ResolveCredential(r.Context(), token)
	}
	return vn, nil
}

type statusWriter struct {
	http.ResponseWriter
	status int
	record *RequestRecord
}

func (w *statusWriter) WriteHeader(status int) {
	if w.status != 0 {
		return
	}
	w.status = status
	w.ResponseWriter.WriteHeader(status)
}
func (w *statusWriter) Write(data []byte) (int, error) {
	if w.status == 0 {
		w.WriteHeader(200)
	}
	n, err := w.ResponseWriter.Write(data)
	if (err != nil || n != len(data)) && w.record != nil {
		w.record.ResponseWriteFailed = true
	}
	return n, err
}
func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// Intercept is the reply for a number that is not in service: unknown,
// never assigned or disconnected. It is the same for all of them, so a dial
// never reveals whether a number exists.
const Intercept = "We're sorry; you have reached a number that has been disconnected or is no longer in service. If you feel you have reached this recording in error, please check the number and try your call again."

func (s *Server) known(w http.ResponseWriter, r *http.Request, vn string) bool {
	if !address.ValidVN(vn) {
		writeFailure(w, http.StatusNotFound, protocol.APIError{Code: "not_in_service", Message: Intercept})
		return false
	}
	if _, static := s.Credentials[vn]; static {
		return true
	}
	if s.Registry != nil {
		known, err := s.Registry.KnownNumber(r.Context(), vn)
		if err != nil {
			failure(w, http.StatusServiceUnavailable, "unavailable")
			return false
		}
		if known {
			return true
		}
	}
	writeFailure(w, http.StatusNotFound, protocol.APIError{Code: "not_in_service", Message: Intercept})
	return false
}

// management allows account management only on loopback with registration
// enabled: a local development convenience, never a hosted trust rule.
func (s *Server) management(w http.ResponseWriter, r *http.Request) bool {
	if !s.AllowRegistration || s.Registry == nil {
		failure(w, 403, "registration_disabled")
		return false
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil || !net.ParseIP(host).IsLoopback() {
		failure(w, 403, "local_registration_only")
		return false
	}
	return true
}

// accountCreated is the public projection returned on account creation: the
// account number and credential, never the holder's details.
type accountCreated struct {
	AccountNumber string    `json:"accountNumber"`
	Credential    string    `json:"credential"`
	CreatedAt     time.Time `json:"createdAt"`
}

func (s *Server) createAccount(w http.ResponseWriter, r *http.Request) {
	if !s.management(w, r) {
		return
	}
	var details identity.AccountDetails
	if !s.decode(w, r, &details) {
		return
	}
	a, err := s.Registry.CreateAccount(r.Context(), details)
	if err != nil {
		respond(w, nil, err)
		return
	}
	respond(w, accountCreated{AccountNumber: a.AccountNumber, Credential: a.Credential, CreatedAt: a.CreatedAt}, nil)
}

// register enrolls a number under the account whose credential is presented.
func (s *Server) register(w http.ResponseWriter, r *http.Request) {
	if !s.management(w, r) {
		return
	}
	credential, bearer := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !bearer || credential == "" {
		failure(w, http.StatusUnauthorized, "account_credential_required")
		return
	}
	var request struct {
		Name string `json:"name"`
	}
	if !s.decode(w, r, &request) {
		return
	}
	registration, err := s.Registry.Enroll(r.Context(), credential, request.Name)
	if errors.Is(err, calls.ErrForbidden) {
		failure(w, http.StatusUnauthorized, "invalid_account_credential")
		return
	}
	respond(w, registration, err)
}
func vn(r *http.Request) string { return r.Header.Get("X-Authenticated-VN") }
func respond(w http.ResponseWriter, v any, err error) {
	if err != nil {
		status, body := ErrorFor(err)
		writeFailure(w, status, body)
		return
	}
	auditResult(w, v)
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

// ErrorFor is an engine error's HTTP status and machine-readable body, the
// same for a local request and one forwarded over a trunk.
func ErrorFor(err error) (int, protocol.APIError) {
	if expired := (*calls.CursorExpired)(nil); errors.As(err, &expired) {
		return http.StatusGone, protocol.APIError{Code: calls.ErrCursorExpired.Error(), ResumeAfter: expired.ResumeAfter}
	}
	if busy := (*calls.BusyError)(nil); errors.As(err, &busy) {
		// The switch recorded the attempt for the callee, so the caller can
		// leave a message too; a switch without notes says neither.
		text := "The number you called is on another call."
		if busy.AttemptID != "" {
			text += " They will see a missed call from you"
		}
		switch {
		case busy.Deposit == nil:
			text += "; leave a message with POST /messages, or call back later."
		case busy.Deposit.Outcome == "deposited":
			text += ". Your message was left for them as a note; call back later if you need to talk."
		case busy.Deposit.Outcome == protocol.DepositUnknown:
			text += ". It is not known whether your message was left; send it with POST /messages and the same messageId, which cannot arrive twice."
		default:
			text += ". Your message could not be left; send it with POST /messages, or call back later."
		}
		return http.StatusConflict, protocol.APIError{Code: calls.ErrBusy.Error(), AttemptID: busy.AttemptID, MessageDeposit: busy.Deposit, Message: text}
	}
	if large := (*calls.TooLarge)(nil); errors.As(err, &large) {
		return http.StatusRequestEntityTooLarge, protocol.APIError{Code: calls.ErrTooLarge.Error(), Scope: large.Scope, Size: large.Size, Limit: large.Limit}
	}
	for e, c := range map[error]int{calls.ErrForbidden: 403, calls.ErrNotFound: 404, calls.ErrConflict: 409, calls.ErrInvalid: 400, calls.ErrUnavailable: 503, calls.ErrOverloaded: 503, calls.ErrBusy: 409, calls.ErrCallLimit: 409, calls.ErrCursorExpired: 410, calls.ErrTooLarge: 413,
		calls.ErrInvalidInvitee: 400, calls.ErrNotEstablished: 409, calls.ErrAlreadyParticipant: 409, calls.ErrPendingInvitation: 409, calls.ErrInvitationLimit: 409, calls.ErrInviteeInvitationLimit: 409, calls.ErrParticipantLimit: 409, calls.ErrInvitationClosed: 409, calls.ErrNotBridger: 403, calls.ErrLicenseExpired: 503, calls.ErrNumberLimit: 403,
		calls.ErrFederationUnsupported: 403, calls.ErrMaintenance: 503, calls.ErrAuditUnavailable: 503} {
		if errors.Is(err, e) {
			return c, protocol.APIError{Code: e.Error()}
		}
	}
	return http.StatusInternalServerError, protocol.APIError{Code: "internal_error"}
}
func failure(w http.ResponseWriter, status int, code string) {
	writeFailure(w, status, protocol.APIError{Code: code})
}
func writeFailure(w http.ResponseWriter, status int, body protocol.APIError) {
	if response, ok := w.(*statusWriter); ok && response.record != nil {
		response.record.ErrorCode = body.Code
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}
func (s *Server) decode(w http.ResponseWriter, r *http.Request, v any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, s.MaxBody)
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil {
		failure(w, 400, "invalid_json")
		return false
	}
	var extra any
	if d.Decode(&extra) != io.EOF {
		failure(w, 400, "invalid_json")
		return false
	}
	return true
}
func (s *Server) wait(w http.ResponseWriter, r *http.Request) (time.Duration, bool) {
	v := r.URL.Query().Get("waitMs")
	if v == "" {
		return 0, true
	}
	ms, err := strconv.ParseInt(v, 10, 64)
	if err != nil || ms < 0 || ms > int64(s.MaxWait/time.Millisecond) {
		failure(w, 400, "invalid_wait")
		return 0, false
	}
	return time.Duration(ms) * time.Millisecond, true
}
func (s *Server) dial(w http.ResponseWriter, r *http.Request) {
	var d protocol.Dial
	if !s.decode(w, r, &d) {
		return
	}
	remote := s.Trunk != nil && s.Trunk.Routes(d.DestinationVN)
	if !remote && !s.known(w, r, d.DestinationVN) {
		return
	}
	v, e := s.Store.Create(vn(r), d)
	if remote && e == nil {
		name := ""
		if s.Registry != nil {
			name, _ = s.Registry.DisplayName(r.Context(), vn(r))
		}
		ring := calls.DefaultRingTimeout
		if d.RingTimeoutSeconds != 0 {
			ring = time.Duration(d.RingTimeoutSeconds) * time.Second
		}
		if status, refusal := s.Trunk.Offer(r.Context(), v, name, ring, d.Message); refusal != nil {
			// The caller never learns this Call ID: end it first.
			if a, ok := s.Store.(interface {
				Abandon(id, caller, cause string)
			}); ok {
				a.Abandon(v.CallID, vn(r), refusal.Code)
			}
			writeFailure(w, status, *refusal)
			return
		}
	}
	if errors.Is(e, calls.ErrMaintenance) {
		s.refuseForMaintenance(w)
		return
	}
	if errors.Is(e, calls.ErrAuditUnavailable) {
		s.refuseForAudit(w)
		return
	}
	respond(w, s.disclose(v), e)
}
func (s *Server) invitations(w http.ResponseWriter, r *http.Request) {
	wait, ok := s.wait(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	if s.Trunk != nil {
		// A trunk call ringing, now or during the wait, ends the wait too.
		if len(s.Trunk.Invitations(vn(r))) > 0 {
			wait = 0
		}
		var cancel context.CancelFunc
		ctx, cancel = context.WithCancel(ctx)
		defer cancel()
		changed := s.Trunk.Changed()
		go func() {
			select {
			case <-changed:
				cancel()
			case <-ctx.Done():
			}
		}()
	}
	v, e := s.Store.Invitations(ctx, vn(r), wait)
	if e != nil && ctx.Err() != nil && r.Context().Err() == nil {
		v, e = []protocol.Status{}, nil
	}
	if e == nil && s.Registry != nil {
		for i := range v {
			// Caller ID: a missing or unavailable name is simply not shown.
			// A bridge invitation shows who is bridging you in.
			from := v[i].Caller
			if v[i].Inviter != "" {
				from = v[i].Inviter
			}
			v[i].CallerName, _ = s.Registry.DisplayName(r.Context(), from)
		}
	}
	if e == nil && s.Trunk != nil {
		// Trunk callers' names come from their home switch: untrusted
		// presentation, like every caller name.
		v = append(v, s.Trunk.Invitations(vn(r))...)
	}
	respond(w, s.disclose(v), e)
}
func (s *Server) status(w http.ResponseWriter, r *http.Request) {
	if s.forwarded(w, r, "status") {
		return
	}
	v, e := s.Store.Status(r.PathValue("id"), vn(r))
	respond(w, s.disclose(v), e)
}

// answer connects the dialed party, which sends no body, or a bridge
// invitee, which names its invitation.
func (s *Server) answer(w http.ResponseWriter, r *http.Request) {
	if s.forwarded(w, r, "answer") {
		return
	}
	var ref protocol.InvitationRef
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, s.MaxBody))
	if err != nil {
		failure(w, 400, "invalid_json")
		return
	}
	if len(bytes.TrimSpace(body)) > 0 {
		r.Body = io.NopCloser(bytes.NewReader(body))
		if !s.decode(w, r, &ref) {
			return
		}
	}
	if ref.InvitationID != "" {
		v, e := s.Store.AnswerInvitation(r.PathValue("id"), vn(r), ref.InvitationID)
		respond(w, s.disclose(v), e)
		return
	}
	v, e := s.Store.Answer(r.PathValue("id"), vn(r))
	respond(w, s.disclose(v), e)
}

// invite bridges a VN into the call. The invitee must be in service; its
// display name is recorded for the call's participants.
func (s *Server) invite(w http.ResponseWriter, r *http.Request) {
	if s.forwarded(w, r, "") {
		return
	}
	var in protocol.Invite
	if !s.decode(w, r, &in) {
		return
	}
	if in.DestinationVN == "" || in.DestinationVN == vn(r) {
		failure(w, 400, calls.ErrInvalidInvitee.Error())
		return
	}
	if !s.known(w, r, in.DestinationVN) {
		return
	}
	name := ""
	if s.Registry != nil {
		name, _ = s.Registry.DisplayName(r.Context(), in.DestinationVN)
	}
	v, e := s.Store.Invite(r.PathValue("id"), vn(r), in, name)
	if errors.Is(e, calls.ErrMaintenance) {
		s.refuseForMaintenance(w)
		return
	}
	if errors.Is(e, calls.ErrAuditUnavailable) {
		s.refuseForAudit(w)
		return
	}
	respond(w, s.disclose(v), e)
}
func (s *Server) decline(w http.ResponseWriter, r *http.Request) {
	if s.forwarded(w, r, "") {
		return
	}
	var ref protocol.InvitationRef
	if !s.decode(w, r, &ref) {
		return
	}
	if ref.InvitationID == "" {
		failure(w, 400, calls.ErrInvalid.Error())
		return
	}
	v, e := s.Store.Decline(r.PathValue("id"), vn(r), ref.InvitationID)
	respond(w, s.disclose(v), e)
}
func (s *Server) withdraw(w http.ResponseWriter, r *http.Request) {
	if s.forwarded(w, r, "") {
		return
	}
	v, e := s.Store.Withdraw(r.PathValue("id"), vn(r), r.PathValue("invitation"))
	respond(w, s.disclose(v), e)
}
func (s *Server) disconnect(w http.ResponseWriter, r *http.Request) {
	if s.forwarded(w, r, "") {
		return
	}
	v, e := s.Store.Disconnect(r.PathValue("id"), vn(r), r.PathValue("connection"))
	respond(w, s.disclose(v), e)
}
func (s *Server) message(w http.ResponseWriter, r *http.Request) {
	if s.forwarded(w, r, "message") {
		return
	}
	var m protocol.Message
	if !s.decode(w, r, &m) {
		return
	}
	v, e := s.Store.Speak(r.PathValue("id"), vn(r), m)
	respond(w, v, e)
}
func (s *Server) leave(w http.ResponseWriter, r *http.Request) {
	if s.forwarded(w, r, "hangup") {
		return
	}
	v, e := s.Store.Leave(r.PathValue("id"), vn(r))
	respond(w, s.disclose(v), e)
}
func (s *Server) events(w http.ResponseWriter, r *http.Request) {
	if s.forwarded(w, r, "events") {
		return
	}
	wait, ok := s.wait(w, r)
	if !ok {
		return
	}
	v := r.URL.Query().Get("after")
	if v == "" {
		v = "0"
	}
	after, err := strconv.ParseUint(v, 10, 64)
	if err != nil {
		failure(w, 400, "invalid_cursor")
		return
	}
	out, err := s.Store.Events(r.Context(), r.PathValue("id"), vn(r), after, wait)
	if err == nil {
		if record := recordFor(r); record != nil {
			record.CallID = r.PathValue("id")
		}
	}
	respond(w, out, err)
}

// PostNote stores a note a trunk peer forwarded for a local VN, as a local
// sender's note is stored, with the recipient's hint.
func (s *Server) PostNote(source string, request protocol.ContactRequest) (protocol.ContactMessage, error) {
	if s.Inbox == nil {
		return protocol.ContactMessage{}, calls.ErrUnavailable
	}
	message, err := s.Inbox.Post(source, request)
	if err == nil && s.Events != nil {
		s.Events.Publish(message.DestinationVN, events.Hint{Kind: events.Note, Sequence: message.Sequence})
	}
	return message, err
}
