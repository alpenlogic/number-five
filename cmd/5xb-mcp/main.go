// 5xb-mcp serves one entity's onboarding session over MCP stdio.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/alpenlogic/number-five/internal/agentsession"
	"github.com/alpenlogic/number-five/internal/assignment"
	"github.com/alpenlogic/number-five/internal/claudeadapter"
	"github.com/alpenlogic/number-five/internal/codexadapter"
	"github.com/alpenlogic/number-five/internal/mcpserver"
	"github.com/alpenlogic/number-five/internal/onboarding"
	"github.com/alpenlogic/number-five/internal/vnbind"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func run() error {
	state := flag.String("state-dir", "", "dedicated private identity/cursor directory (required)")
	clientState := flag.String("client-state-dir", "", "same directory's absolute path on entity host (for Docker bind mounts)")
	backend := flag.String("switch-url", "http://127.0.0.1:8087", "operator-configured switch backend")
	public := flag.String("public-switch-url", "", "entity-facing switch origin; defaults to backend")
	channel := flag.Bool("channel", false, "ring a Claude Code session (channels research preview) on new invitations and notes")
	trust := flag.String("channel-trust", "", "comma-separated VNs whose note text the channel forwards; others ring without text")
	transport := flag.String("ring-transport", "", "how the channel learns of activity: poll (default), stream (switch event stream only, never polls) or auto (stream when the switch offers a complete one, else poll)")
	root := flag.String("assignment-root", "", "assigned mode: the holder's assignment directory (default ~/.5xb)")
	ref := flag.String("assignment", "", "assigned mode: ID:generation installed by 5xb-vn-assign; every tool call and ring is checked against it")
	codexRemote := flag.String("codex-remote", "", "experimental, only in a build with the codexruntime tag: the Codex host's app-server Unix socket, for waking an assigned Codex chat")
	flag.Parse()
	switch *transport {
	case "", mcpserver.RingPoll, mcpserver.RingStream, mcpserver.RingAuto:
	default:
		return fmt.Errorf("-ring-transport must be poll, stream or auto, not %q", *transport)
	}
	if *transport != "" && !*channel {
		return errors.New("-ring-transport needs -channel")
	}
	if flag.NArg() != 0 {
		return fmt.Errorf("unexpected arguments")
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if *ref != "" {
		text, codex, err := codexRefusal(*root, *ref)
		if err != nil {
			return err
		}
		if codex {
			if codexRuntimeBuilt && *codexRemote != "" {
				return runCodex(ctx, *state, *clientState, *backend, *public, *root, *ref, *codexRemote)
			}
			if *codexRemote != "" {
				fmt.Fprintln(os.Stderr, "5xb-mcp: -codex-remote is ignored: this build has no Codex runtime")
			}
			return refusalServer(text).Run(ctx, &mcp.StdioTransport{})
		}
	}
	e, err := onboarding.Open(onboarding.Config{StateDir: *state, ClientStateDir: *clientState, SwitchURL: *backend, PublicURL: *public})
	if err != nil {
		if *ref == "" || !errors.Is(err, onboarding.ErrStateBusy) {
			return err
		}
		text, rerr := busyRefusal(*root, *ref, binDir())
		if rerr != nil {
			return err
		}
		return refusalServer(text).Run(ctx, &mcp.StdioTransport{})
	}
	defer e.Close()
	var guard func() error
	if *ref != "" {
		if guard, err = assignedGuard(*root, *ref); err != nil {
			return err
		}
		go pinEarly(ctx, guard, 2*time.Second)
	}
	if !*channel {
		s, err := plainServer(e, *root, *ref)
		if err != nil {
			return err
		}
		guardTools(s, guard)
		return s.Run(ctx, &mcp.StdioTransport{})
	}
	trusted := map[string]bool{}
	for _, vn := range strings.Split(*trust, ",") {
		if vn = strings.TrimSpace(vn); vn != "" {
			trusted[vn] = true
		}
	}
	ringer := mcpserver.NewRinger(&mcp.StdioTransport{})
	ringer.Guard = guard
	ringer.Transport = *transport
	ringer.Report = func(line string) { fmt.Fprintln(os.Stderr, "5xb-mcp:", line) }
	if *ref != "" {
		// Assigned: the holder's live trust list decides, not -channel-trust.
		if ringer.Trust, err = assignedTrust(*root, *ref); err != nil {
			return err
		}
		if *trust != "" {
			ringer.Report("-channel-trust is ignored for an assigned number; use 5xb-vn-trust")
		}
	} else {
		// Unassigned: -channel-trust is the trust list, for rings and answers.
		ringer.Trust = func() (map[string]bool, map[string]string, error) { return trusted, nil, nil }
	}
	go mcpserver.RunRinger(ctx, e, ringer, trusted)
	s := mcpserver.NewChannel(e, ringer)
	guardTools(s, guard)
	return s.Run(ctx, ringer)
}

// plainServer is the server without a channel. An assigned number's tool
// results carry the holder's names, read live; no ringer or stream starts.
func plainServer(e *onboarding.Endpoint, root, ref string) (*mcp.Server, error) {
	if ref == "" {
		return mcpserver.New(e), nil
	}
	trust, err := assignedTrust(root, ref)
	if err != nil {
		return nil, err
	}
	return mcpserver.NewTrusted(e, trust), nil
}

// assignedTrust reads the assignment's trust list live (§11 Names and trust).
func assignedTrust(root, ref string) (func() (map[string]bool, map[string]string, error), error) {
	id, _, err := claudeadapter.ParseRef(ref)
	if err != nil {
		return nil, err
	}
	st, err := assignment.Open(root)
	if err != nil {
		return nil, err
	}
	return func() (map[string]bool, map[string]string, error) { return st.TrustedSet(id) }, nil
}

// Detect Codex assignments before opening endpoint state. No inherited
// environment variable proves the caller of a shared MCP connection.
func codexRefusal(root, ref string) (string, bool, error) {
	id, _, err := claudeadapter.ParseRef(ref)
	if err != nil {
		return "", false, err
	}
	st, err := assignment.Open(root)
	if err != nil {
		return "", false, err
	}
	a, err := st.Get(id)
	if err != nil || a.App != "codex" {
		return "", false, err
	}
	cwd, err := os.Getwd()
	if err != nil {
		return "", true, err
	}
	if _, err := codexadapter.Check(root, ref, cwd); err != nil {
		return "", true, err
	}
	return "5XB: " + codexadapter.CapabilityText, true, nil
}

// assignedGuard checks, before each tool call or ring, that the assignment is
// still active at its generation, that this chat is registered and inside the
// project, and that it holds an exclusive number. The chat is the one Claude
// Code names in CLAUDE_CODE_SESSION_ID; its registration comes from the
// project's start hook, which may run after this server starts. The first
// registration the guard admits is pinned: once it is retired or released,
// this server stays fenced even if the same chat ID registers again.
func assignedGuard(root, ref string) (func() error, error) {
	id, gen, err := claudeadapter.ParseRef(ref)
	if err != nil {
		return nil, err
	}
	b, err := vnbind.Open(root, id, gen)
	if err != nil {
		return nil, err
	}
	if b.Record.App != "claude" {
		return nil, errors.New("this assignment has no verified MCP caller attribution")
	}
	cwd := os.Getenv("CLAUDE_PROJECT_DIR")
	if cwd == "" {
		if cwd, err = os.Getwd(); err != nil {
			return nil, err
		}
	}
	var mu sync.Mutex
	var pinned *vnbind.Registration
	return func() error {
		mu.Lock()
		defer mu.Unlock()
		if pinned != nil {
			if err := b.Guard(*pinned, cwd); err != nil {
				return fmt.Errorf("%w: %w", mcpserver.ErrFenced, err)
			}
			return nil
		}
		sessionID := os.Getenv("CLAUDE_CODE_SESSION_ID")
		if sessionID == "" {
			return errors.New("the host did not identify this chat (CLAUDE_CODE_SESSION_ID is unset)")
		}
		reg, err := b.Load(sessionID)
		if err != nil {
			return err
		}
		if err := b.Guard(reg, cwd); err != nil {
			if errors.Is(err, assignment.ErrRevoked) || errors.Is(err, assignment.ErrGeneration) || errors.Is(err, assignment.ErrNotFound) {
				return fmt.Errorf("%w: %w", mcpserver.ErrFenced, err)
			}
			return err
		}
		if b.Exclusive() {
			// Admit only once this server owns the chat's mcp lock, and
			// check again after taking it: a reclaim that won between the
			// guard and the lock has moved the lease on, and this server
			// must not act for the chat it took the number from.
			l, err := b.Sessions.AcquireComponent(reg.Handle, "mcp")
			if err != nil {
				return fmt.Errorf("this server could not take the chat's mcp lock: %w", err)
			}
			if err := b.Guard(reg, cwd); err != nil {
				l.Close()
				return err
			}
			mcpLock = l
		}
		pinned = &reg
		return nil
	}, nil
}

// mcpLock is this server's mcp component lock for the chat it pinned, held for
// the life of the process: while it is held no other chat can take the number
// from this one (agentsession.ReclaimLease), and its file existing marks the
// chat as activated. A package variable keeps it reachable, so it is never
// closed by a finalizer.
var mcpLock *agentsession.ComponentLock

// pinEarly runs the guard until it admits this chat, so the server takes its
// mcp component lock as soon as the start hook has registered the chat rather
// than at the first tool call: without a channel, a chat may go a long time
// between tool calls while only 5xb-wait runs.
func pinEarly(ctx context.Context, guard func() error, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		if err := guard(); err == nil || errors.Is(err, mcpserver.ErrFenced) {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// busyRefusal explains, for an assigned exclusive number whose state another
// MCP process already owns, why this chat cannot use it. It reads only the
// assignments manifest, never the number's state or the switch, and fails
// unless the assignment is active at this generation, exclusive, and covers
// this folder; the caller then reports the lock error as before.
func busyRefusal(root, ref, bin string) (string, error) {
	id, gen, err := claudeadapter.ParseRef(ref)
	if err != nil {
		return "", err
	}
	st, err := assignment.Open(root)
	if err != nil {
		return "", err
	}
	a, err := st.Get(id)
	if err != nil {
		return "", err
	}
	if err := st.Authorize(id, gen, a.VN, a.ServiceURL, a.App, a.Project); err != nil {
		return "", err
	}
	if a.SessionMode != "exclusive" {
		return "", errors.New("the assignment is not exclusive")
	}
	cwd := os.Getenv("CLAUDE_PROJECT_DIR")
	if cwd == "" {
		if cwd, err = os.Getwd(); err != nil {
			return "", err
		}
	}
	if err := st.InScope(id, cwd); err != nil {
		return "", err
	}
	return fmt.Sprintf("5XB: number %s (%q), assigned to this project, is not available in this chat. "+
		"Its endpoint state is owned by another 5xb MCP process, usually another open chat in this project, "+
		"so this server offers no 5XB tools and will not ring; do not work around it. "+
		"To use the number here, end the chat that holds it; if that chat closed without ending cleanly, the account holder runs `%s`. "+
		"Releasing does not stop the other MCP process: it must exit (close that chat, or disable its 5xb server in /mcp) "+
		"before a new chat here, or reconnecting 5xb in /mcp, can take the number.", a.VN, a.Label, claudeadapter.ReleaseCommand(bin, st.Root(), a)), nil
}

// refusalServer is a tool-less MCP server whose instructions carry text, so a
// refused chat sees the reason instead of a failed server.
func refusalServer(text string) *mcp.Server {
	return mcp.NewServer(&mcp.Implementation{Name: "5xb-onboarding", Version: mcpserver.Version}, &mcp.ServerOptions{Instructions: text})
}

// binDir is where this command was installed when run by absolute path, as
// 5xb-vn-assign configures it, so the other commands sit beside it.
func binDir() string {
	if filepath.IsAbs(os.Args[0]) {
		return filepath.Dir(os.Args[0])
	}
	return ""
}

// guardTools refuses every tool call while guard fails, as a tool error the
// agent can read, without reaching the switch.
func guardTools(s *mcp.Server, guard func() error) {
	if guard == nil {
		return
	}
	s.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			if method == "tools/call" {
				if err := guard(); err != nil {
					return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: "5XB: this chat cannot use the number now: " + err.Error()}}}, nil
				}
			}
			return next(ctx, method, req)
		}
	})
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "5xb-mcp:", err)
		os.Exit(1)
	}
}
