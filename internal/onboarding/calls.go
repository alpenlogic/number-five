package onboarding

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"sync"
	"time"

	"github.com/alpenlogic/number-five/internal/protocol"
)

// Calls and notes over the same REST contract an entity can drive with curl.
// These are conveniences for MCP hosts: they never return credentials, and
// cursors move only when the entity acknowledges what it has processed.

func (e *Endpoint) credential() (string, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	id, err := e.identity()
	return id.Credential, err
}

func (e *Endpoint) call(ctx context.Context, method, path string, body, result any) error {
	token, err := e.credential()
	if err != nil {
		return err
	}
	return e.request(ctx, method, path, token, body, result)
}

func callPath(callID, suffix string) (string, error) {
	if callID == "" || len(callID) > 128 {
		return "", errors.New("invalid call ID")
	}
	return "/calls/" + url.PathEscape(callID) + suffix, nil
}

// NewMessageID is a fresh random message ID, for a note or a dial's message.
func NewMessageID() string { return newMessageID() }

func newMessageID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = (b[6] & 15) | 64
	b[8] = (b[8] & 63) | 128
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:])
}

// Dial places a call that rings for ringTimeoutSeconds, or for this vPhone's
// setting (settings.json) when that is 0, or for the switch default when
// both are. Call creation is not idempotent: on an uncertain failure, check
// invitations or status before dialing again.
// A message travels with the dial: if the call goes unanswered, the switch
// leaves it for the callee as this endpoint's note, keyed by its messageId.
func (e *Endpoint) Dial(ctx context.Context, destination, runID string, ringTimeoutSeconds int, message *protocol.DialMessage) (protocol.Status, error) {
	if ringTimeoutSeconds == 0 {
		set, err := e.Settings()
		if err != nil {
			return protocol.Status{}, err
		}
		ringTimeoutSeconds = set.RingTimeoutSeconds
	}
	var s protocol.Status
	d := protocol.Dial{DestinationVN: destination, RunID: runID, RingTimeoutSeconds: ringTimeoutSeconds, Message: message}
	err := e.call(ctx, http.MethodPost, "/calls", d, &s)
	if err == nil && s.RingDeadline != nil {
		e.dials.add(s.CallID, destination, *s.RingDeadline)
	}
	return s, err
}

// Settings are this vPhone's own preferences, kept in settings.json in its
// state directory; a missing file means the defaults.
type Settings struct {
	// RingTimeoutSeconds is how long this vPhone's calls ring before the
	// switch ends them as no_answer: 5 to 300, or 0 for the switch default.
	RingTimeoutSeconds int `json:"ringTimeoutSeconds,omitempty"`
}

// Settings reads this vPhone's settings.json.
func (e *Endpoint) Settings() (Settings, error) {
	var set Settings
	if err := e.read("settings.json", &set); err != nil && !errors.Is(err, os.ErrNotExist) {
		return Settings{}, err
	}
	if set.RingTimeoutSeconds != 0 && (set.RingTimeoutSeconds < 5 || set.RingTimeoutSeconds > 300) {
		return Settings{}, fmt.Errorf("settings.json: ringTimeoutSeconds must be 5 to 300, or 0 for the switch default")
	}
	return set, nil
}

// SaveSettings validates and writes this vPhone's settings.json.
func (e *Endpoint) SaveSettings(set Settings) error {
	b, err := set.encode()
	if err != nil {
		return err
	}
	return e.write("settings.json", b)
}

// WriteSettings validates and writes settings.json into a number's existing
// private state directory without opening the endpoint, for the account
// holder's setup commands. It uses the endpoint's own durable write (private
// temp file, sync, rename, directory sync). The MCP server reads it at each
// dial.
func WriteSettings(stateDir string, set Settings) error {
	b, err := set.encode()
	if err != nil {
		return err
	}
	if st, err := os.Lstat(stateDir); err != nil || !st.IsDir() || st.Mode()&os.ModeSymlink != 0 {
		return errors.New("state directory must be an existing real private directory")
	}
	return (&Endpoint{cfg: Config{StateDir: stateDir}}).write("settings.json", b)
}

func (set Settings) encode() ([]byte, error) {
	if set.RingTimeoutSeconds != 0 && (set.RingTimeoutSeconds < 5 || set.RingTimeoutSeconds > 300) {
		return nil, fmt.Errorf("ringTimeoutSeconds must be 5 to 300, or 0 for the switch default")
	}
	b, err := json.Marshal(set)
	return append(b, '\n'), err
}

// ProbablyUnanswered is ErrCallGone for a call this endpoint dialed and
// never saw answered, found gone after its ring deadline. A 404 never states
// its cause, so this is an inference: only a no_answer end confirms it.
type ProbablyUnanswered struct {
	CallID, Destination string
	// Notes reports that the switch keeps notes, so a message can be left.
	Notes bool
}

func (p *ProbablyUnanswered) Error() string {
	text := fmt.Sprintf("not_found: call %s is gone and was probably not answered (inferred: its ring deadline passed with no answer seen). Call again later", p.CallID)
	if p.Notes {
		text += fmt.Sprintf(", or leave a message with vphone_note to %s", p.Destination)
	}
	return text
}
func (p *ProbablyUnanswered) Is(target error) bool { return target == ErrCallGone }

// NoAnswerText is what a caller is told when the switch ended its call as
// no_answer; notes reports that the switch keeps notes.
func NoAnswerText(destination string, notes bool, deposit *protocol.MessageDeposit) string {
	if destination == "" {
		destination = "the number you called"
	}
	if deposit != nil {
		return "No answer before the ring deadline; the switch ended the call. " + DepositText(destination, deposit)
	}
	if !notes {
		return "No answer before the ring deadline; the switch ended the call. Call again later."
	}
	return fmt.Sprintf("No answer before the ring deadline; the switch ended the call. Call again later, or leave a message with vphone_note to %s.", destination)
}

// DepositText says what became of a dial's message. Only deposited promises
// that the callee will get it.
func DepositText(destination string, deposit *protocol.MessageDeposit) string {
	if destination == "" {
		destination = "the number you called"
	}
	switch deposit.Outcome {
	case "deposited":
		return fmt.Sprintf("Your message was left for %s as a note; they will get it.", destination)
	case "unsupported":
		return fmt.Sprintf("Your message could not be left here (this switch keeps no notes); call %s again later.", destination)
	case protocol.DepositUnknown:
		return fmt.Sprintf("It is not known whether your message was left. Send it with vphone_note to %s and the same messageId; it cannot arrive twice.", destination)
	default:
		return fmt.Sprintf("Your message could not be left; send it with vphone_note to %s, or call again later.", destination)
	}
}

// KeepsNotes reports whether the switch keeps contact notes (its
// contactInbox capability), asking it once per process. Unknown, after a
// failed discovery, counts as no, so no advice depends on a guess.
func (e *Endpoint) KeepsNotes(ctx context.Context) bool {
	if known := e.notes.Load(); known != 0 {
		return known == 1
	}
	c, err := e.Discover(ctx)
	if err != nil {
		return false
	}
	if c.ContactInbox {
		e.notes.Store(1)
	} else {
		e.notes.Store(2)
	}
	return c.ContactInbox
}

// DialedTo is the number this endpoint dialed on callID, if it remembers.
func (e *Endpoint) DialedTo(callID string) string { return e.dials.destination(callID) }

// dialLog remembers this process's own dials until their outcome is known,
// so a later 404 can be read against the ring deadline. Bounded and memory only.
type dialLog struct {
	mu    sync.Mutex
	calls map[string]dialed
}

type dialed struct {
	destination string
	deadline    time.Time
	answered    bool
}

const maxDialLog = 256

func (d *dialLog) add(id, destination string, deadline time.Time) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.calls == nil {
		d.calls = map[string]dialed{}
	}
	// Full: drop any one entry (map order); at worst that call's 404 is
	// reported plainly as gone.
	for k := range d.calls {
		if len(d.calls) < maxDialLog {
			break
		}
		delete(d.calls, k)
	}
	d.calls[id] = dialed{destination: destination, deadline: deadline}
}

func (d *dialLog) destination(id string) string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.calls[id].destination
}

// saw notes events read on id: the callee's join means it was answered.
func (d *dialLog) saw(id string, evs []protocol.Event) {
	d.mu.Lock()
	defer d.mu.Unlock()
	c, ok := d.calls[id]
	if !ok {
		return
	}
	for _, ev := range evs {
		if ev.Type == "PARTICIPANT_JOINED" && ev.SourceVN == c.destination {
			c.answered = true
		}
	}
	d.calls[id] = c
}

// sawStatus notes a status read of id: a callee that has ever been connected
// answered, even if it has left since.
func (d *dialLog) sawStatus(id string, s protocol.Status) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if c, ok := d.calls[id]; ok {
		if _, joined := s.Connected[c.destination]; joined {
			c.answered = true
			d.calls[id] = c
		}
	}
}

// gone turns a 404 on a dialed, never-answered call past its deadline into
// ProbablyUnanswered, and forgets the call either way.
func (d *dialLog) gone(id string, err error) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	c, ok := d.calls[id]
	if !ok || !errors.Is(err, ErrCallGone) {
		return err
	}
	delete(d.calls, id)
	if !c.answered && time.Now().After(c.deadline) {
		return &ProbablyUnanswered{CallID: id, Destination: c.destination}
	}
	return err
}

// Answer joins an invitation. It is idempotent.
func (e *Endpoint) Answer(ctx context.Context, callID string) (protocol.Status, error) {
	p, err := callPath(callID, "/answer")
	if err != nil {
		return protocol.Status{}, err
	}
	var s protocol.Status
	err = e.call(ctx, http.MethodPost, p, nil, &s)
	return s, err
}

// Say posts a call message. Retrying with the same messageID is safe; an
// empty messageID gets a fresh one, which the result reports for retries.
func (e *Endpoint) Say(ctx context.Context, callID, message, messageID string) (protocol.Event, error) {
	p, err := callPath(callID, "/messages")
	if err != nil {
		return protocol.Event{}, err
	}
	if messageID == "" {
		messageID = newMessageID()
	}
	var ev protocol.Event
	err = e.call(ctx, http.MethodPost, p, protocol.Message{Message: message, MessageID: messageID}, &ev)
	if ev.MessageID == "" {
		ev.MessageID = messageID
	}
	return ev, err
}

// MaxListenWait bounds one Listen. It outlasts the default 30 s ring, so a
// caller's single wait sees the answer or the end, and stays inside an MCP
// client's usual 60 s tool timeout.
const MaxListenWait = 40 * time.Second

// Listen returns call events after a sequence, waiting up to wait (at most
// MaxListenWait) for any. Each request long-polls at most maxPendingWait, so
// it stays inside the client's request timeout; Listen repeats them until
// events arrive, the call ends or the wait is spent.
func (e *Endpoint) Listen(ctx context.Context, callID string, after uint64, wait time.Duration) (protocol.Events, error) {
	deadline := time.Now().Add(min(max(wait, 0), MaxListenWait))
	for {
		start, chunk := time.Now(), min(max(time.Until(deadline), 0), e.pollWait(ctx))
		evs, err := e.listenOnce(ctx, callID, after, chunk)
		if err != nil || len(evs.Events) > 0 || evs.Ended || time.Until(deadline) <= 0 {
			return evs, err
		}
		// An empty read that came back early was not held, so pause
		// rather than spin until the deadline.
		if early := chunk/2 - time.Since(start); early > 0 {
			select {
			case <-ctx.Done():
				return evs, ctx.Err()
			case <-time.After(min(early, time.Until(deadline))):
			}
		}
	}
}

// pollWait is the longest single long-poll: maxPendingWait, or less where
// the switch accepts less.
func (e *Endpoint) pollWait(ctx context.Context) time.Duration {
	ms := e.maxWait.Load()
	if ms == 0 {
		// The limit holds even when Discover finds other capabilities
		// unsuitable, so use any the switch reported.
		if c, _ := e.Discover(ctx); c.MaxWaitMs > 0 {
			ms = c.MaxWaitMs
			e.maxWait.Store(ms)
		}
	}
	if ms > 0 {
		return min(maxPendingWait, time.Duration(ms)*time.Millisecond)
	}
	return maxPendingWait
}

func (e *Endpoint) listenOnce(ctx context.Context, callID string, after uint64, wait time.Duration) (protocol.Events, error) {
	p, err := callPath(callID, fmt.Sprintf("/events?after=%d&waitMs=%d", after, wait.Milliseconds()))
	if err != nil {
		return protocol.Events{}, err
	}
	var evs protocol.Events
	if err = e.call(ctx, http.MethodGet, p, nil, &evs); err != nil {
		return evs, e.goneError(ctx, callID, err)
	}
	e.dials.saw(callID, evs.Events)
	return evs, nil
}

// goneError adds what is known about a call this endpoint dialed to the
// error of reading one that no longer exists.
func (e *Endpoint) goneError(ctx context.Context, callID string, err error) error {
	err = e.dials.gone(callID, err)
	if unanswered := (*ProbablyUnanswered)(nil); errors.As(err, &unanswered) {
		unanswered.Notes = e.KeepsNotes(ctx)
	}
	return err
}

// CallStatus reads a call's state and who is connected, but none of its text.
func (e *Endpoint) CallStatus(ctx context.Context, callID string) (protocol.Status, error) {
	p, err := callPath(callID, "")
	if err != nil {
		return protocol.Status{}, err
	}
	var s protocol.Status
	if err = e.call(ctx, http.MethodGet, p, nil, &s); err != nil {
		return s, e.goneError(ctx, callID, err)
	}
	e.dials.sawStatus(callID, s)
	return s, nil
}

// Hangup disconnects this endpoint. An answered call ends when fewer than
// two participants remain; other multiparty participants may keep talking.
func (e *Endpoint) Hangup(ctx context.Context, callID string) (protocol.Status, error) {
	p, err := callPath(callID, "/participants/me")
	if err != nil {
		return protocol.Status{}, err
	}
	var s protocol.Status
	err = e.call(ctx, http.MethodDelete, p, nil, &s)
	return s, err
}

// Note leaves a contact note without a call. Like Say, an empty messageID
// gets a fresh one, reported in the result for retries.
// A non-empty callID names a call the note is about (see ContactRequest).
func (e *Endpoint) Note(ctx context.Context, destination, message, messageID, callID string) (protocol.ContactMessage, error) {
	if messageID == "" {
		messageID = newMessageID()
	}
	var m protocol.ContactMessage
	body := protocol.ContactRequest{DestinationVN: destination, MessageID: messageID, Message: message, CallID: callID}
	err := e.call(ctx, http.MethodPost, "/messages", body, &m)
	if m.MessageID == "" {
		m.MessageID = messageID
	}
	return m, err
}

// Inbox lists contact notes after the processed cursor.
func (e *Endpoint) Inbox(ctx context.Context) (protocol.Inbox, uint64, error) {
	e.mu.Lock()
	after, err := e.cursors()
	e.mu.Unlock()
	if err != nil {
		return protocol.Inbox{}, 0, err
	}
	var in protocol.Inbox
	err = e.call(ctx, http.MethodGet, fmt.Sprintf("/inbox?after=%d", after), nil, &in)
	return in, after, err
}

// Ack records processed positions. Cursors only move forward, so a stale
// or repeated acknowledgement never replays or skips anything.
func (e *Endpoint) Ack(inboxAfter uint64, callID string, callAfter uint64) (uint64, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if _, err := e.cursors(); err != nil {
		return 0, err
	}
	// Preserve keys other tools keep in the same file (the Python helper does).
	var raw map[string]json.RawMessage
	var inbox uint64
	calls := map[string]uint64{}
	if err := e.read("processed-cursors.json", &raw); err != nil {
		return 0, err
	}
	if json.Unmarshal(raw["inboxAfter"], &inbox) != nil || json.Unmarshal(raw["calls"], &calls) != nil {
		return 0, errors.New("invalid processed cursors; refusing to reset them")
	}
	inbox = max(inbox, inboxAfter)
	if callID != "" {
		calls[callID] = max(calls[callID], callAfter)
	}
	raw["inboxAfter"], _ = json.Marshal(inbox)
	raw["calls"], _ = json.Marshal(calls)
	b, _ := json.Marshal(raw)
	return inbox, e.write("processed-cursors.json", append(b, '\n'))
}

// VN reports this endpoint's saved number, never its credential.
func (e *Endpoint) VN() (string, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	id, err := e.identity()
	return id.VN, err
}
