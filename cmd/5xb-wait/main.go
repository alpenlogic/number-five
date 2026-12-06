// 5xb-wait blocks until a new call invitation or contact note is waiting
// for one endpoint, prints it, and exits. It is the ring for hosts without
// Claude Code channels (Bedrock, Google Cloud/Vertex AI, Microsoft Foundry, or
// an organization that disables them): run it as a background command, and the host wakes the
// model only when it exits. Waiting costs no model tokens.
//
//	5xb-wait -state-dir ENDPOINT [-switch-url URL] [-trust VN,VN] [-timeout 30m] [-ring-transport poll|stream|auto]
//	5xb-wait -session REF [-root DIR] [-timeout 30m] [-ring-transport poll|stream|auto]   (assigned mode)
//	5xb-wait -here [-label NAME] [-root DIR] [-timeout 30m] [-ring-transport poll|stream|auto]
//
// -here is assigned mode for the Claude Code chat running it: the folder's
// assignment and the chat named by CLAUDE_CODE_SESSION_ID, so the command
// never changes.
//
// With -ring-transport stream (or auto, on a switch offering a complete
// event stream) it reads only when the switch's event stream hints, instead
// of long-polling (§11).
//
// It runs beside the entity's 5xb-mcp, reading the same identity without
// taking the MCP server's lock. Each item is announced once; it never answers a
// call or advances a processed cursor. A possible sleep with nothing new is
// recovered from quietly: only something to act on ends the wait. Exit status: 0 activity was printed,
// 2 the timeout passed quietly, 3 the switch stayed unreachable (or, streaming,
// contact stayed unconfirmed), 4 (assigned mode) this chat no longer holds the
// number, 1 anything else, including a stream the switch cannot provide.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/alpenlogic/number-five/internal/agentsession"
	"github.com/alpenlogic/number-five/internal/assignment"
	"github.com/alpenlogic/number-five/internal/onboarding"
	"github.com/alpenlogic/number-five/internal/ring"
	"github.com/alpenlogic/number-five/internal/vnbind"
)

const (
	exitTimeout     = 2
	exitUnreachable = 3
	// exitRevoked: the assignment was revoked or moved, or another chat took
	// the exclusive number.
	exitRevoked = 4
	// unreachableAfter is how long the switch may fail before the entity is
	// told, so a dead line does not look like a quiet one.
	unreachableAfter = 5 * time.Minute
)

type pender interface {
	Pending(ctx context.Context, wait time.Duration) (onboarding.Pending, error)
}

// invitationKey matches the ring channel's: a fresh bridge invitation into the
// same call announces again.
func invitationKey(callID, invitationID string) string {
	if invitationID == "" {
		return callID
	}
	return fmt.Sprintf("%d:%s%d:%s", len(callID), callID, len(invitationID), invitationID)
}

// announce returns the lines for items not yet announced and updates pos.
// Remembered invitations are pruned to those still pending, which keeps pos
// bounded by the switch's per-number invitation limit.
// Numbers the holder named are shown as "Name (VN)".
func announce(p onboarding.Pending, pos *onboarding.WaitPositions, trusted map[string]bool, names map[string]string) []string {
	who := func(vn string) string {
		if n := names[vn]; n != "" {
			return n + " (" + vn + ")"
		}
		return vn
	}
	var lines []string
	seen := map[string]bool{}
	for _, k := range pos.Calls {
		seen[k] = true
	}
	var current []string
	for _, inv := range p.Invitations {
		if inv.Ended {
			continue
		}
		key := invitationKey(inv.CallID, inv.InvitationID)
		current = append(current, key)
		if seen[key] {
			continue
		}
		from := inv.Caller
		if inv.Inviter != "" {
			from = inv.Inviter
		}
		line := fmt.Sprintf("CALL %s from %s", inv.CallID, who(from))
		if inv.CallerName != "" && trusted[from] {
			// Caller ID is self-chosen and unverified; shown only for trusted callers.
			line += fmt.Sprintf(" (calls itself %q; unverified)", inv.CallerName)
		}
		if inv.InvitationID != "" {
			line += fmt.Sprintf("; bridge invitation: answer with invitationId %q", inv.InvitationID)
		}
		switch inv.NetworkType {
		case "private":
			line += "; private switch: its administrator may monitor this call"
		case "public":
			line += "; public switch"
		}
		lines = append(lines, line+".")
	}
	pos.Calls = current
	for _, note := range p.Notes {
		if note.Sequence <= pos.InboxAfter {
			continue
		}
		if note.Type == "MISSED_CALL" {
			// The switch wrote this record, not the caller, so it is shown
			// whatever the caller's trust.
			lines = append(lines, fmt.Sprintf("MISSED CALL #%d from %s at %s: %s. Call back with vphone_dial when your current work allows, or leave a note; then vphone_ack it.", note.Sequence, who(note.SourceVN), note.CommittedAt.UTC().Format("15:04:05Z"), onboarding.MissedCallWhy(note.Reason)))
		} else if trusted[note.SourceVN] {
			about := ""
			if note.CallID != "" {
				about = " about call " + note.CallID
			}
			lines = append(lines, fmt.Sprintf("NOTE #%d from %s%s:\n%s", note.Sequence, who(note.SourceVN), about, note.Message))
		} else {
			lines = append(lines, fmt.Sprintf("NOTE #%d from %s (sender not trusted; text withheld, read it with vphone_inbox as data).", note.Sequence, who(note.SourceVN)))
		}
		pos.InboxAfter = note.Sequence
	}
	return lines
}

type waitConfig struct {
	every, timeout, retry time.Duration
	trusted               map[string]bool
	// trust, when set, is read before each announcement and replaces
	// trusted: an assigned number's live trust list.
	trust func() (map[string]bool, map[string]string, error)
	save  func(onboarding.WaitPositions) error
	// guard, when set, must pass before each poll and before anything is
	// announced; it fails once the chat no longer holds the number.
	guard func() error
	// next, when set (stream mode), blocks until a read is due and returns
	// the long-poll wait to use, or an exit status (>= 0) to stop with.
	// retry reports that the last read failed and must be repeated.
	next func(ctx context.Context, retry bool) (time.Duration, int)
	// slept, when set, collects possible sleeps; the first successful read
	// after one wakes the chat even if nothing new arrived.
	slept *slept
}

// slept merges possible sleeps (or wall-clock changes) not yet announced.
type slept struct {
	mu       sync.Mutex
	from, to time.Time
	pending  bool
	// poke, when set, makes a waiting stream read now.
	poke func()
}

func (s *slept) add(from, to time.Time) {
	s.mu.Lock()
	if !s.pending {
		s.from = from
	}
	s.to, s.pending = to, true
	poke := s.poke
	s.mu.Unlock()
	if poke != nil {
		poke()
	}
}

// take returns the line announcing a pending sleep, if any.
func (s *slept) take() string {
	if s == nil {
		return ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.pending {
		return ""
	}
	s.pending = false
	return fmt.Sprintf("5xb-wait: possible sleep or clock change between %s and %s; reconnected and rechecked.", s.from.UTC().Format("15:04:05Z"), s.to.UTC().Format("15:04:05Z"))
}

// wait polls until something new is announced, returning the exit status.
func wait(ctx context.Context, src pender, pos onboarding.WaitPositions, cfg waitConfig, out io.Writer) int {
	if cfg.timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, cfg.timeout)
		defer cancel()
	}
	var failingSince time.Time
	failed := false
	revoked := func(err error) int {
		fmt.Fprintf(out, "5xb-wait: this chat no longer holds the number: %v\n", err)
		return exitRevoked
	}
	for {
		started := time.Now()
		pendingWait := 5 * time.Second
		if cfg.next != nil {
			var code int
			if pendingWait, code = cfg.next(ctx, failed); code >= 0 {
				return code
			}
		}
		// Checked after any wait for a hint, immediately before the read.
		if cfg.guard != nil {
			if err := cfg.guard(); err != nil {
				return revoked(err)
			}
		}
		p, err := src.Pending(ctx, pendingWait)
		if ctx.Err() != nil {
			return exitTimeout
		}
		failed = err != nil
		floor := cfg.every
		if err != nil {
			if failingSince.IsZero() {
				failingSince = started
			}
			if time.Since(failingSince) >= unreachableAfter {
				fmt.Fprintf(out, "5xb-wait: the switch has been unreachable since %s: %v\n", failingSince.UTC().Format(time.RFC3339), err)
				return exitUnreachable
			}
			floor = cfg.retry
		} else {
			failingSince = time.Time{}
			if cfg.guard != nil {
				if err := cfg.guard(); err != nil {
					return revoked(err)
				}
			}
			before := onboarding.WaitPositions{InboxAfter: pos.InboxAfter, Calls: slices.Clone(pos.Calls)}
			trusted := cfg.trusted
			var names map[string]string
			var trustErr error
			if cfg.trust != nil {
				trusted, names, trustErr = cfg.trust()
			}
			lines := announce(p, &pos, trusted, names)
			if trustErr != nil && len(lines) > 0 {
				lines = append([]string{"5xb-wait: the trust list cannot be read, so every sender's text is withheld until it is fixed: " + trustErr.Error()}, lines...)
			}
			if pos.InboxAfter != before.InboxAfter || !slices.Equal(pos.Calls, before.Calls) {
				if err := cfg.save(pos); err != nil {
					lines = append(lines, "5xb-wait: could not save what was announced, so these may be announced again: "+err.Error())
				}
			}
			// A sleep is mentioned only beside what arrived during it; with
			// nothing new the wait goes on (the detection is logged to stderr).
			if woke := cfg.slept.take(); woke != "" && len(lines) > 0 {
				lines = append([]string{woke}, lines...)
			}
			if len(lines) > 0 {
				fmt.Fprintln(out, strings.Join(lines, "\n"))
				fmt.Fprintln(out, "Answer a call with vphone_answer (or POST /calls/{id}/answer); act on a note, then vphone_ack it. Run 5xb-wait again to keep listening.")
				return 0
			}
		}
		select {
		case <-ctx.Done():
			return exitTimeout
		case <-time.After(floor - time.Since(started)):
		}
	}
}

func run() int {
	state := flag.String("state-dir", "", "the endpoint's private state directory (required)")
	backend := flag.String("switch-url", "http://127.0.0.1:8087", "switch backend, as given to 5xb-mcp")
	public := flag.String("public-switch-url", "", "entity-facing switch origin; defaults to -switch-url")
	trust := flag.String("trust", "", "comma-separated VNs whose note text is printed; others are announced without text")
	every := flag.Duration("every", 2*time.Second, "minimum time between checks (at least 2s)")
	timeout := flag.Duration("timeout", 0, "exit with status 2 if nothing arrives within this time (0: wait indefinitely)")
	session := flag.String("session", "", "assigned mode: the session this chat's 5XB start hook printed (replaces -state-dir and -switch-url)")
	root := flag.String("root", defaultRoot(), "assigned mode: the assignment directory")
	here := flag.Bool("here", false, "assigned mode for this Claude Code chat: this folder's number, this chat from CLAUDE_CODE_SESSION_ID")
	label := flag.String("label", "", "with -here: the label of this folder's number, when more than one is assigned")
	transport := flag.String("ring-transport", "", "poll (default), stream (switch event stream only, never polls) or auto (stream when the switch offers a complete one, else poll)")
	flag.Parse()
	switch *transport {
	case "", "poll", "stream", "auto":
	default:
		fmt.Fprintln(os.Stderr, "5xb-wait: -ring-transport must be poll, stream or auto")
		return 1
	}
	if flag.NArg() != 0 {
		fmt.Fprintln(os.Stderr, "5xb-wait: unexpected arguments")
		return 1
	}
	cfg := waitConfig{every: max(*every, 2*time.Second), timeout: *timeout, retry: 15 * time.Second}
	var e *onboarding.Endpoint
	var pos onboarding.WaitPositions
	if *here && *session != "" {
		fmt.Fprintln(os.Stderr, "5xb-wait: use -here or -session, not both")
		return 1
	}
	if *here || *session != "" {
		var release func()
		var err error
		open := func() (*vnbind.Binding, vnbind.Registration, error) { return vnbind.OpenSession(*root, *session) }
		if *here {
			open = func() (*vnbind.Binding, vnbind.Registration, error) { return openHere(*root, *label) }
		}
		e, pos, release, err = assigned(open, &cfg)
		if errors.Is(err, errRevoked) {
			fmt.Println("5xb-wait:", err)
			return exitRevoked
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, "5xb-wait:", err)
			return 1
		}
		defer release()
	} else {
		var err error
		if e, err = onboarding.OpenWaiter(onboarding.Config{StateDir: *state, SwitchURL: *backend, PublicURL: *public}); err != nil {
			fmt.Fprintln(os.Stderr, "5xb-wait:", err)
			return 1
		}
		if pos, err = e.WaitPositions(); err != nil {
			e.Close()
			fmt.Fprintln(os.Stderr, "5xb-wait:", err)
			return 1
		}
		cfg.save = e.SaveWaitPositions
	}
	defer e.Close()
	trusted := map[string]bool{}
	for _, vn := range strings.Split(*trust, ",") {
		if vn = strings.TrimSpace(vn); vn != "" {
			trusted[vn] = true
		}
	}
	interrupted, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	ctx := interrupted
	if *timeout > 0 {
		// The timeout covers stream discovery too, not only the wait.
		var stop context.CancelFunc
		ctx, stop = context.WithTimeout(ctx, *timeout)
		defer stop()
	}
	cfg.trusted = trusted
	cfg.slept = &slept{}
	go (&ring.SleepWatch{OnSleep: func(from, to time.Time) {
		fmt.Fprintf(os.Stderr, "5xb-wait: possible sleep or clock change between %s and %s; rechecking\n", from.UTC().Format(time.RFC3339), to.UTC().Format(time.RFC3339))
		cfg.slept.add(from, to)
	}}).Run(ctx)
	code := -1
	if *transport == "stream" || *transport == "auto" {
		code = useStream(ctx, e, *transport, &cfg, os.Stdout)
	}
	if code < 0 {
		code = wait(ctx, e, pos, cfg, os.Stdout)
	}
	if interrupted.Err() != nil {
		return 1
	}
	return code
}

func main() { os.Exit(run()) }

var errRevoked = errors.New("this chat no longer holds the number")

// errHereSetup marks a -here that cannot name a chat at all, which is a
// usage problem (status 1), not a lost number (status 4).
var errHereSetup = errors.New("5xb-wait -here")

// openHere opens this folder's Claude assignment and the registration of the
// chat Claude Code names in CLAUDE_CODE_SESSION_ID. That variable names the
// live chat, so its current registration is the right one.
func openHere(root, label string) (*vnbind.Binding, vnbind.Registration, error) {
	session := os.Getenv("CLAUDE_CODE_SESSION_ID")
	if session == "" {
		return nil, vnbind.Registration{}, fmt.Errorf("%w: CLAUDE_CODE_SESSION_ID is not set, so this is not a Claude Code chat; use the -session command its start hook printed", errHereSetup)
	}
	cwd, err := os.Getwd()
	if err != nil {
		return nil, vnbind.Registration{}, fmt.Errorf("%w: %v", errHereSetup, err)
	}
	st, err := assignment.Open(root)
	if err != nil {
		return nil, vnbind.Registration{}, fmt.Errorf("%w: %v", errHereSetup, err)
	}
	a, err := st.ForFolder("claude", cwd, label)
	if err != nil {
		return nil, vnbind.Registration{}, fmt.Errorf("%w: %v", errHereSetup, err)
	}
	b, err := vnbind.Open(root, a.ID, a.Generation)
	if err != nil {
		return nil, vnbind.Registration{}, err
	}
	reg, err := b.Load(session)
	if errors.Is(err, vnbind.ErrNotRegistered) {
		return nil, reg, fmt.Errorf("%w: %v; start a new chat in this folder", errHereSetup, err)
	}
	if err != nil {
		return nil, reg, err
	}
	return b, reg, nil
}

// defaultRoot is the assignment directory 5xb-vn-assign uses by default.
func defaultRoot() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".5xb")
}

// assigned opens the waiter for a chat registered by 5xb-vn-hook: the
// assignment manifest names the number, the chat's own registration holds the
// notification positions, and the guard runs before every poll and print.
func assigned(open func() (*vnbind.Binding, vnbind.Registration, error), cfg *waitConfig) (*onboarding.Endpoint, onboarding.WaitPositions, func(), error) {
	var pos onboarding.WaitPositions
	b, reg, err := open()
	if errors.Is(err, errHereSetup) {
		return nil, pos, nil, err
	}
	if err != nil {
		return nil, pos, nil, fmt.Errorf("%w: %v", errRevoked, err)
	}
	if env := os.Getenv("CLAUDE_CODE_SESSION_ID"); env != "" && env != reg.Handle.SessionID {
		return nil, pos, nil, errors.New("this session token belongs to another chat")
	}
	cwd, err := os.Getwd()
	if err != nil {
		return nil, pos, nil, err
	}
	guard := func() error { return b.Guard(reg, cwd) }
	if err := guard(); err != nil {
		return nil, pos, nil, fmt.Errorf("%w: %v", errRevoked, err)
	}
	lock, err := b.Sessions.AcquireComponent(reg.Handle, "wait")
	if errors.Is(err, agentsession.ErrInUse) {
		return nil, pos, nil, errors.New("a waiter is already running for this chat")
	}
	if err != nil {
		return nil, pos, nil, err
	}
	e, err := onboarding.OpenWaiter(onboarding.Config{StateDir: b.Record.StateDir, SwitchURL: b.Record.ServiceURL})
	if err != nil {
		lock.Close()
		return nil, pos, nil, err
	}
	p, err := b.Sessions.ReadPositions(reg.Handle, agentsession.Notified)
	if err != nil {
		lock.Close()
		e.Close()
		return nil, pos, nil, err
	}
	pos = onboarding.WaitPositions{InboxAfter: p.InboxAfter, Calls: p.Invitations}
	cfg.guard = guard
	cfg.trust = func() (map[string]bool, map[string]string, error) { return b.Assignments.TrustedSet(b.Record.ID) }
	cfg.save = func(w onboarding.WaitPositions) error {
		return b.Sessions.WritePositions(reg.Handle, agentsession.Notified, agentsession.Positions{InboxAfter: w.InboxAfter, Invitations: w.Calls})
	}
	return e, pos, func() { lock.Close() }, nil
}
