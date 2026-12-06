// Package onboarding manages one endpoint's private service identity. It never
// runs an agent, places calls, processes messages or advances a cursor.
package onboarding

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/alpenlogic/number-five/internal/address"
	"github.com/alpenlogic/number-five/internal/identity"
	"github.com/alpenlogic/number-five/internal/protocol"
)

type Config struct {
	StateDir       string
	ClientStateDir string // Path to the same files as seen by the entity host.
	SwitchURL      string // Operator-configured backend, never tool-controlled.
	PublicURL      string
	Client         *http.Client
}

type Endpoint struct {
	cfg      Config
	lock     *os.File
	mu       sync.Mutex
	readOnly bool // a waiter: reads pending items, never writes state
	dials    dialLog
	notes    atomic.Int32 // KeepsNotes: 0 unknown, 1 yes, 2 no
	maxWait  atomic.Int64 // pollWait: the switch's maxWaitMs, 0 unknown
}

type Capabilities struct {
	ProtocolVersion    int    `json:"protocolVersion"`
	SwitchID           string `json:"switchId"`
	Authentication     string `json:"authentication"`
	SelfRegistration   bool   `json:"selfRegistration"`
	ContactInbox       bool   `json:"contactInbox"`
	DevelopmentTracing *bool  `json:"developmentTracing,omitempty"`
	// NetworkType is "public" or "private"; empty from an older switch,
	// which means unknown.
	NetworkType string `json:"networkType,omitempty"`
	// CompactRetryAck and RetryWindowMs describe call-message retries: a
	// retry within the window returns a compact duplicate acknowledgement.
	CompactRetryAck bool  `json:"compactRetryAck,omitempty"`
	RetryWindowMs   int64 `json:"retryWindowMs,omitempty"`
	// ReplayWindowBytes is each call's in-memory replay window.
	ReplayWindowBytes int `json:"replayWindowBytes,omitempty"`
	// MaxWaitMs is the longest waitMs the switch accepts on a read; absent
	// from an older switch.
	MaxWaitMs int64 `json:"maxWaitMs,omitempty"`
	// MaxMessageBytes is the largest call message the switch accepts.
	MaxMessageBytes int `json:"maxMessageBytes,omitempty"`
	// ParticipantLeaseMs is how long a connected participant may go without
	// a request on a call before the switch removes it; poll well within it.
	ParticipantLeaseMs           int64 `json:"participantLeaseMs,omitempty"`
	Multiparty                   bool  `json:"multiparty,omitempty"`
	MaxParticipants              int   `json:"maxParticipants,omitempty"`
	MaxPendingInvitationsPerCall int   `json:"maxPendingInvitationsPerCall,omitempty"`
	MaxPendingInvitationsPerVN   int   `json:"maxPendingInvitationsPerVN,omitempty"`
	// Events is present when the switch serves GET /events (§11).
	Events *EventsCapability `json:"events,omitempty"`
}

type Ready struct {
	VN                  string            `json:"vn"`
	ServiceURL          string            `json:"serviceURL"`
	StateDirectory      string            `json:"stateDirectory"`
	ProcessedCursorFile string            `json:"processedCursorFile"`
	Status              string            `json:"status"`
	Listening           bool              `json:"listening"`
	Commands            map[string]string `json:"commands"`
	Next                string            `json:"next"`
}

func serviceURL(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Scheme != "http" && u.Scheme != "https") || (u.Path != "" && u.Path != "/") {
		return "", errors.New("service URL must be an HTTP(S) origin without credentials, query or fragment")
	}
	if u.Scheme == "http" && u.Hostname() != "localhost" {
		ip := net.ParseIP(u.Hostname())
		if ip == nil || !ip.IsLoopback() {
			return "", errors.New("plain HTTP is supported only on loopback")
		}
	}
	return strings.TrimRight(raw, "/"), nil
}

func Open(cfg Config) (*Endpoint, error) {
	var err error
	if cfg.SwitchURL, err = serviceURL(cfg.SwitchURL); err != nil {
		return nil, err
	}
	if cfg.PublicURL == "" {
		cfg.PublicURL = cfg.SwitchURL
	}
	if cfg.PublicURL, err = serviceURL(cfg.PublicURL); err != nil {
		return nil, err
	}
	if cfg.StateDir == "" {
		return nil, errors.New("a dedicated state directory is required")
	}
	cfg.StateDir, err = filepath.Abs(cfg.StateDir)
	if err != nil {
		return nil, err
	}
	if st, err := os.Lstat(cfg.StateDir); err == nil && (!st.IsDir() || st.Mode()&os.ModeSymlink != 0) {
		return nil, errors.New("state directory must be a real private directory")
	}
	if err := os.MkdirAll(cfg.StateDir, 0700); err != nil {
		return nil, err
	}
	if err := os.Chmod(cfg.StateDir, 0700); err != nil {
		return nil, err
	}
	if cfg.ClientStateDir == "" {
		cfg.ClientStateDir = cfg.StateDir
	}
	if !filepath.IsAbs(cfg.ClientStateDir) || strings.ContainsAny(cfg.ClientStateDir, "\r\n\x00") {
		return nil, errors.New("client state path must be absolute and contain no control characters")
	}
	lock, err := lockState(cfg.StateDir, ".mcp.lock", "this endpoint state is already owned by another MCP process")
	if err != nil {
		return nil, err
	}
	client := &http.Client{Timeout: 8 * time.Second}
	if cfg.Client != nil {
		*client = *cfg.Client
	}
	client.Timeout = 8 * time.Second
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	cfg.Client = client
	e := &Endpoint{cfg: cfg, lock: lock}
	if err := e.bind(); err != nil {
		e.Close()
		return nil, err
	}
	return e, nil
}

// OpenWaiter opens an existing identity for a waiter: a process that only
// reads what is pending while the entity's MCP server may own the state. It
// takes its own lock, so one waiter runs per number, and never writes the
// identity, binding or processed cursors.
func OpenWaiter(cfg Config) (*Endpoint, error) { return openReader(cfg, true) }

// OpenReader opens the state to read what is pending, like OpenWaiter, but
// takes no waiter lock, so it works while a waiter runs. It writes nothing:
// not the identity, binding, processed cursors or notification positions.
func OpenReader(cfg Config) (*Endpoint, error) { return openReader(cfg, false) }

func openReader(cfg Config, waiter bool) (*Endpoint, error) {
	var err error
	if cfg.SwitchURL, err = serviceURL(cfg.SwitchURL); err != nil {
		return nil, err
	}
	if cfg.PublicURL == "" {
		cfg.PublicURL = cfg.SwitchURL
	}
	if cfg.PublicURL, err = serviceURL(cfg.PublicURL); err != nil {
		return nil, err
	}
	if cfg.StateDir == "" {
		return nil, errors.New("a dedicated state directory is required")
	}
	if cfg.StateDir, err = filepath.Abs(cfg.StateDir); err != nil {
		return nil, err
	}
	if st, err := os.Lstat(cfg.StateDir); err != nil || !st.IsDir() || st.Mode()&os.ModeSymlink != 0 {
		return nil, errors.New("state directory must be an existing real private directory")
	}
	var lock *os.File
	if waiter {
		if lock, err = lockState(cfg.StateDir, ".wait.lock", "another waiter is already running for this endpoint"); err != nil {
			return nil, err
		}
	}
	client := &http.Client{}
	if cfg.Client != nil {
		*client = *cfg.Client
	}
	client.Timeout = 8 * time.Second
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	cfg.Client = client
	e := &Endpoint{cfg: cfg, lock: lock, readOnly: true}
	var binding struct {
		ServiceURL string `json:"serviceURL"`
	}
	if err := e.read("service.json", &binding); err != nil || binding.ServiceURL != cfg.PublicURL {
		e.Close()
		return nil, errors.New("state directory has no binding to this service; set the number up first")
	}
	if _, err := e.identity(); err != nil {
		e.Close()
		return nil, errors.New("no saved identity for this service; ask the account holder to enroll the number")
	}
	return e, nil
}

func lockState(dir, name, busy string) (*os.File, error) {
	fd, err := syscall.Open(filepath.Join(dir, name), syscall.O_CREAT|syscall.O_RDWR|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return nil, errors.New("cannot open private state lock")
	}
	lock := os.NewFile(uintptr(fd), name)
	if err := syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		lock.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
			return nil, stateBusy(busy)
		}
		return nil, errors.New("cannot lock private state")
	}
	return lock, nil
}

// ErrStateBusy means another process holds the state's lock: only genuine
// contention, never a missing, unsafe or unreadable lock file.
var ErrStateBusy = errors.New("endpoint state is owned by another process")

type stateBusy string

func (s stateBusy) Error() string      { return string(s) }
func (stateBusy) Is(target error) bool { return target == ErrStateBusy }

func (e *Endpoint) Close() error {
	if e.lock == nil {
		return nil // a reader holds no lock
	}
	return e.lock.Close()
}

func (e *Endpoint) read(name string, v any) error {
	p := filepath.Join(e.cfg.StateDir, name)
	st, err := os.Lstat(p)
	if err != nil {
		return err
	}
	if !st.Mode().IsRegular() || st.Size() > 1<<20 {
		return errors.New("invalid private state file")
	}
	if err := os.Chmod(p, 0600); err != nil {
		return err
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return err
	}
	if json.Unmarshal(b, v) != nil {
		return errors.New("invalid private state JSON; refusing to reset it")
	}
	return nil
}

func (e *Endpoint) write(name string, data []byte) error {
	if st, err := os.Lstat(filepath.Join(e.cfg.StateDir, name)); err == nil && !st.Mode().IsRegular() {
		return errors.New("private state destination must be a regular file")
	} else if err != nil && !os.IsNotExist(err) {
		return err
	}
	f, err := os.CreateTemp(e.cfg.StateDir, ".mcp-write-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	err = errors.Join(err, f.Close())
	if err != nil {
		return err
	}
	if err := os.Rename(f.Name(), filepath.Join(e.cfg.StateDir, name)); err != nil {
		return err
	}
	return e.syncDir()
}

func (e *Endpoint) syncDir() error {
	d, err := os.Open(e.cfg.StateDir)
	if err != nil {
		return err
	}
	return errors.Join(d.Sync(), d.Close())
}

func (e *Endpoint) bind() error {
	var binding struct {
		ServiceURL string `json:"serviceURL"`
	}
	err := e.read("service.json", &binding)
	if os.IsNotExist(err) {
		if _, err := os.Lstat(filepath.Join(e.cfg.StateDir, "identity.json")); !os.IsNotExist(err) {
			return errors.New("existing identity lacks a service binding; explicit migration is required")
		}
		b, _ := json.Marshal(map[string]string{"serviceURL": e.cfg.PublicURL})
		return e.write("service.json", b)
	}
	if err != nil {
		return err
	}
	if binding.ServiceURL != e.cfg.PublicURL {
		return errors.New("state directory belongs to a different service; refusing to reuse identity")
	}
	return nil
}

// ErrCallGone is a 404 for a call: it ended and was released, or the switch
// restarted. Calls are never restored; dial a new one if there is more to say.
var ErrCallGone = errors.New("not_found: the call is gone (it ended, or the switch restarted); dial a new call if needed")

// ErrBusy is a busy signal: the number is on as many calls as it may be.
// Nothing was created; try again later.
var ErrBusy = errors.New("busy: the number you called is on another call; try again later")

// NoteDelivery is a note's failure across a trunk, with what became of it:
// protocol.DeliveryNotSent (nothing reached the recipient's switch, nothing
// was queued), DeliveryUnknown (it may have been stored) or DeliveryRefused
// (the recipient's switch stored nothing). Text is the switch's explanation;
// Err, when this client has a type for the refusal, is that error.
type NoteDelivery struct {
	Code, Outcome, Text string
	Err                 error
}

func (d *NoteDelivery) Error() string {
	text := d.Text
	switch {
	case text != "":
	case d.Outcome == protocol.DeliveryRefused:
		text = "refused by the recipient's switch; nothing was stored"
	default:
		text = "delivery " + d.Outcome
	}
	return d.Code + ": " + text
}

func (d *NoteDelivery) Unwrap() error { return d.Err }

// RecordedBusy is ErrBusy where the switch recorded the attempt for the
// callee as a missed call, or reported what became of the dial's message.
type RecordedBusy struct {
	AttemptID string
	Deposit   *protocol.MessageDeposit
}

func (b *RecordedBusy) Error() string {
	text := "busy: the number you called is on another call."
	if b.AttemptID != "" {
		text += " They will see a missed call from you."
	}
	if b.Deposit != nil {
		return text + " " + DepositText("", b.Deposit)
	}
	return text + " Leave a message with vphone_note (or POST /messages), or call back later"
}
func (b *RecordedBusy) Is(target error) bool { return target == ErrBusy }

// ErrCallLimit means this number is already on as many calls as it may be:
// hang up a call before dialing or answering another.
var ErrCallLimit = errors.New("call_limit_reached: you are already on as many calls as your number allows; hang up one first")

// ErrCallAccessDenied does not mean the whole call ended. A participant may
// have been disconnected while other participants continue the call.
var ErrCallAccessDenied = errors.New("forbidden: access to this call is denied")

// CallOperationError carries only a recognized switch error code. The
// untrusted response body and diagnostic text never enter a tool error.
type CallOperationError struct{ Code string }

func (e *CallOperationError) Error() string {
	return e.Code + ": operation rejected; no automatic retry"
}

// ErrNotInService is the switch's intercept for a number that does not exist
// or is disconnected. It reveals nothing more, by design.
var ErrNotInService = errors.New("not_in_service: We're sorry; you have reached a number that has been disconnected or is no longer in service. If you feel you have reached this recording in error, please check the number and try your call again.")

// ErrTooLarge is a definite rejection before commit: the message is over
// the switch's size limit as stored. Retrying it cannot succeed.
var ErrTooLarge = errors.New("too_large")

// TooLarge is ErrTooLarge with what the switch measured (see
// protocol.APIError): the message itself, or the whole event with its IDs.
type TooLarge struct {
	Scope       string
	Size, Limit int
}

func (e *TooLarge) Error() string {
	if e.Scope == "event" {
		return fmt.Sprintf("too_large: not accepted; the whole event, including its call, run and message IDs, is %d bytes encoded, over this call's replay window of %d; use a shorter message ID or a smaller message", e.Size, e.Limit)
	}
	return fmt.Sprintf("too_large: not accepted; the message is %d bytes as stored (escapes included), over the limit of %d; send a smaller message", e.Size, e.Limit)
}
func (e *TooLarge) Unwrap() error { return ErrTooLarge }

// CursorExpired reports a read from before the switch's replay window: the
// events up to ResumeAfter are gone and are not read back from anywhere.
type CursorExpired struct{ ResumeAfter uint64 }

func (e *CursorExpired) Error() string {
	return fmt.Sprintf("cursor_expired: events through #%d are no longer held by the switch; continue with after=%d", e.ResumeAfter, e.ResumeAfter)
}

// request never logs a body, URL, header or underlying network error. In
// particular, a redirect must not forward an endpoint credential elsewhere.
func (e *Endpoint) request(ctx context.Context, method, path, token string, body any, result any) error {
	var data []byte
	if body != nil {
		data, _ = json.Marshal(body)
	}
	r, err := http.NewRequestWithContext(ctx, method, e.cfg.SwitchURL+path, bytes.NewReader(data))
	if err != nil {
		return errors.New("cannot construct service request")
	}
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	if body != nil {
		r.Header.Set("Content-Type", "application/json")
	}
	res, err := e.cfg.Client.Do(r)
	if err != nil {
		return errors.New("service request failed; outcome may be uncertain; no automatic retry")
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		var api protocol.APIError
		if json.NewDecoder(io.LimitReader(res.Body, 4096)).Decode(&api) == nil {
			err := apiFailure(res.StatusCode, api)
			if api.Delivery != "" {
				// A note across a trunk: keep what became of it.
				return &NoteDelivery{Code: api.Code, Outcome: api.Delivery, Text: api.Message, Err: err}
			}
			if err != nil {
				return err
			}
		}
		return &HTTPError{Status: res.StatusCode, Code: api.Code, Message: api.Message}
	}
	if result != nil {
		data, err := io.ReadAll(io.LimitReader(res.Body, (1<<20)+1))
		if err != nil || len(data) > 1<<20 || json.Unmarshal(data, result) != nil {
			return errors.New("invalid service response; no automatic retry")
		}
	}
	return nil
}

// HTTPError is a failure with no type of its own; it still says what the
// switch said. A 4xx is a refusal: the switch did not act.
type HTTPError struct {
	Status        int
	Code, Message string
}

func (e *HTTPError) Error() string {
	why := ""
	if e.Code != "" {
		why = " (" + e.Code + ")"
	}
	if e.Message != "" {
		why += ": " + e.Message
	}
	return fmt.Sprintf("service returned HTTP %d%s; no automatic retry", e.Status, why)
}

// apiFailure is the typed error for a failure the switch described, or nil
// for one this client has no type for.
func apiFailure(status int, api protocol.APIError) error {
	switch {
	case status == http.StatusBadRequest && api.Code == "invalid_invitee":
		return &CallOperationError{Code: "invalid_invitee"}
	case status == http.StatusForbidden && api.Code == "forbidden":
		return ErrCallAccessDenied
	case status == http.StatusNotFound && api.Code == "not_found":
		return ErrCallGone
	case status == http.StatusNotFound && api.Code == "not_in_service":
		return ErrNotInService
	case status == http.StatusGone && api.Code == "cursor_expired":
		return &CursorExpired{ResumeAfter: api.ResumeAfter}
	case status == http.StatusConflict && api.Code == "busy" && (api.AttemptID != "" || api.MessageDeposit != nil):
		return &RecordedBusy{AttemptID: api.AttemptID, Deposit: api.MessageDeposit}
	case status == http.StatusConflict && api.Code == "busy":
		return ErrBusy
	case status == http.StatusConflict && api.Code == "call_limit_reached":
		return ErrCallLimit
	case status == http.StatusRequestEntityTooLarge && api.Code == "too_large":
		return &TooLarge{Scope: api.Scope, Size: api.Size, Limit: api.Limit}
	}
	if status == http.StatusConflict || status == http.StatusForbidden {
		switch api.Code {
		case "participant_limit", "invitation_limit", "invitee_invitation_limit", "pending_invitation", "not_established", "already_participant", "invitation_closed", "not_bridger", "conflict":
			return &CallOperationError{Code: api.Code}
		}
	}
	return nil
}

func (e *Endpoint) Discover(ctx context.Context) (Capabilities, error) {
	var c Capabilities
	if err := e.request(ctx, "GET", "/healthz", "", nil, nil); err != nil {
		return c, err
	}
	if err := e.request(ctx, "GET", "/service", "", nil, &c); err != nil {
		return c, err
	}
	if c.ProtocolVersion != 3 || c.Authentication != "bearer" || !address.ValidID(c.SwitchID) {
		return c, errors.New("incompatible 5XB service capabilities")
	}
	return c, nil
}

var bearer = regexp.MustCompile(`^[A-Za-z0-9._~+/\-]+=*$`)

func (e *Endpoint) identity() (identity.Registration, error) {
	var id identity.Registration
	if err := e.read("identity.json", &id); err != nil {
		return id, err
	}
	if !address.ValidVN(id.VN) || !bearer.MatchString(id.Credential) {
		return identity.Registration{}, errors.New("invalid saved identity (an earlier 001-NNNN number cannot be used with UUID addressing); refusing to enroll again")
	}
	return id, nil
}

func (e *Endpoint) cursors() (uint64, error) {
	var raw map[string]json.RawMessage
	err := e.read("processed-cursors.json", &raw)
	if os.IsNotExist(err) && e.readOnly {
		return 0, nil
	}
	if os.IsNotExist(err) {
		err = e.write("processed-cursors.json", []byte("{\"inboxAfter\":0,\"calls\":{}}\n"))
		return 0, err
	}
	if err != nil {
		return 0, err
	}
	var inbox uint64
	var calls map[string]json.RawMessage
	if string(raw["inboxAfter"]) == "null" || json.Unmarshal(raw["inboxAfter"], &inbox) != nil || json.Unmarshal(raw["calls"], &calls) != nil || calls == nil {
		return 0, errors.New("invalid processed cursors; refusing to reset them")
	}
	for id, value := range calls {
		var n uint64
		if id == "" || string(value) == "null" || json.Unmarshal(value, &n) != nil {
			return 0, errors.New("invalid per-call cursor; refusing to reset it")
		}
	}
	return inbox, nil
}

// Enroll provisions a number under an account, for the account holder's
// management command: the account credential is used for this request only
// and never stored in the number's endpoint directory. It is locally
// idempotent after the credential is safely stored. A durable pending marker
// blocks a second allocation after an ambiguous response/crash.
func (e *Endpoint) Enroll(ctx context.Context, accountCredential, name string) (Ready, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if _, err := e.identity(); err == nil {
		return e.resume(ctx)
	} else if !os.IsNotExist(err) {
		return Ready{}, err
	}
	if _, err := os.Lstat(filepath.Join(e.cfg.StateDir, "enrollment-pending.json")); !os.IsNotExist(err) {
		return Ready{}, errors.New("previous enrollment may have succeeded; inspect private pending marker; do not enroll again")
	}
	name = strings.TrimSpace(name)
	if len(name) > 128 || strings.ContainsAny(name, "\r\n\x00") {
		return Ready{}, errors.New("invalid number name")
	}
	if !bearer.MatchString(accountCredential) {
		return Ready{}, errors.New("invalid account credential")
	}
	if _, err := e.cursors(); err != nil {
		return Ready{}, err
	}
	c, err := e.Discover(ctx)
	if err != nil {
		return Ready{}, err
	}
	if !c.SelfRegistration {
		return Ready{}, errors.New("service registration is disabled")
	}
	if err := e.write("enrollment-pending.json", []byte("{\"status\":\"request_may_have_been_sent\"}\n")); err != nil {
		return Ready{}, err
	}
	var id identity.Registration
	if err := e.request(ctx, "POST", "/numbers", accountCredential, map[string]string{"name": name}, &id); err != nil {
		return Ready{}, err
	}
	if !address.ValidVN(id.VN) || !bearer.MatchString(id.Credential) {
		return Ready{}, errors.New("invalid enrollment response; retain pending marker and investigate")
	}
	b, _ := json.Marshal(id)
	if err := e.write("identity.json", b); err != nil {
		return Ready{}, errors.New("cannot persist enrollment; retain pending marker and investigate")
	}
	if err := os.Remove(filepath.Join(e.cfg.StateDir, "enrollment-pending.json")); err != nil {
		return Ready{}, err
	}
	if err := e.syncDir(); err != nil {
		return Ready{}, err
	}
	return e.resume(ctx)
}

// CreateAccount creates an account for its holder and saves the account
// number and credential privately in this directory as account.json. The
// holder's details go only to the switch and are never written here.
func (e *Endpoint) CreateAccount(ctx context.Context, details identity.AccountDetails) (identity.Account, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if _, err := os.Lstat(filepath.Join(e.cfg.StateDir, "account.json")); !os.IsNotExist(err) {
		return identity.Account{}, errors.New("this directory already holds an account; refusing to create another")
	}
	// Like enrollment, a durable marker blocks a second account after an
	// ambiguous response: the first may exist with a credential we lost.
	if _, err := os.Lstat(filepath.Join(e.cfg.StateDir, "account-pending.json")); !os.IsNotExist(err) {
		return identity.Account{}, errors.New("a previous account creation may have succeeded; ask the switch operator to investigate before creating another, then remove account-pending.json")
	}
	c, err := e.Discover(ctx)
	if err != nil {
		return identity.Account{}, err
	}
	if !c.SelfRegistration {
		return identity.Account{}, errors.New("service registration is disabled")
	}
	// The marker records only that a request may have been sent: no details.
	if err := e.write("account-pending.json", []byte("{\"status\":\"request_may_have_been_sent\"}\n")); err != nil {
		return identity.Account{}, err
	}
	var a identity.Account
	if err := e.request(ctx, "POST", "/accounts", "", details, &a); err != nil {
		return identity.Account{}, err
	}
	if !address.ValidAccountNumber(a.AccountNumber) || !bearer.MatchString(a.Credential) {
		return identity.Account{}, errors.New("invalid account response; retain account-pending.json and investigate")
	}
	b, _ := json.Marshal(a)
	if err := e.write("account.json", b); err != nil {
		return identity.Account{}, errors.New("cannot persist the account credential; retain account-pending.json and investigate")
	}
	if err := os.Remove(filepath.Join(e.cfg.StateDir, "account-pending.json")); err != nil {
		return identity.Account{}, err
	}
	return a, e.syncDir()
}

// AccountCredential reads the account credential saved by CreateAccount.
func (e *Endpoint) AccountCredential() (string, string, error) {
	var a identity.Account
	if err := e.read("account.json", &a); err != nil {
		return "", "", err
	}
	if !address.ValidAccountNumber(a.AccountNumber) || !bearer.MatchString(a.Credential) {
		return "", "", errors.New("invalid saved account")
	}
	return a.AccountNumber, a.Credential, nil
}

func (e *Endpoint) Resume(ctx context.Context) (Ready, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.resume(ctx)
}

func quote(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\"'\"'") + "'" }

func (e *Endpoint) resume(ctx context.Context) (Ready, error) {
	id, err := e.identity()
	if os.IsNotExist(err) {
		return Ready{}, errors.New("no saved identity; explicitly enroll once if authorized")
	}
	if err != nil {
		return Ready{}, err
	}
	after, err := e.cursors()
	if err != nil {
		return Ready{}, err
	}
	if _, err := e.Discover(ctx); err != nil {
		return Ready{}, err
	}
	if err := e.request(ctx, "GET", "/invitations?waitMs=0", id.Credential, nil, nil); err != nil {
		return Ready{}, err
	}
	h, _ := json.Marshal("Authorization: Bearer " + id.Credential)
	if err := e.write("curl.conf", append(append([]byte("header = "), h...), '\n')); err != nil {
		return Ready{}, err
	}
	command := func(path string) string {
		return "curl --noproxy '*' --fail --silent --show-error --connect-timeout 3 --max-time 35 --config " + quote(filepath.Join(e.cfg.ClientStateDir, "curl.conf")) + " " + quote(e.cfg.PublicURL+path)
	}
	return Ready{VN: id.VN, ServiceURL: e.cfg.PublicURL, StateDirectory: e.cfg.ClientStateDir, ProcessedCursorFile: filepath.Join(e.cfg.ClientStateDir, "processed-cursors.json"), Status: "authenticated", Listening: false, Commands: map[string]string{"inbox": command(fmt.Sprintf("/inbox?after=%d", after)), "invitations": command("/invitations?waitMs=0")}, Next: "Read vphone:///SKILL.md and its HTTP reference. Run your own bounded listener and calls through REST. Advance cursors only after processing; keep credentials private."}, nil
}
