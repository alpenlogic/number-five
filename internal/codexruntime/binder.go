// Package codexruntime is the experimental Codex runtime (§11, private-process
// path): one 5xb-mcp process, private to one Codex chat, binds to the
// exact host thread its requests name and wakes that thread by queueing a
// hint with `codex queue`. It is built into 5xb-mcp only on purpose; an
// ordinary build keeps the configuration-only refusal.
package codexruntime

import (
	"errors"
	"fmt"
	"os"
	"regexp"
	"sync"

	"github.com/alpenlogic/number-five/internal/agentsession"
	"github.com/alpenlogic/number-five/internal/mcpserver"
	"github.com/alpenlogic/number-five/internal/vnbind"
)

// BindTool is the one tool that may bind a chat: the first successful
// vphone_resume arms delivery (§11, initial handshake).
const BindTool = "vphone_resume"

var uuidPattern = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

// ErrNotBound refuses every tool but BindTool, and every ring, until this
// chat has bound and resumed.
var ErrNotBound = errors.New("call vphone_resume first: it binds this chat to the number")

// ErrOtherThread refuses a request naming a different thread than the one
// this process bound.
var ErrOtherThread = errors.New("the request names a different Codex thread than the one this server is bound to")

// Thread returns the exact host thread a request names, from the top-level
// _meta.threadId the qualified host supplies, after the lineage check. A
// shared session ID, a tool argument or the environment never stands in.
func Thread(meta map[string]any) (string, error) {
	raw, ok := meta["threadId"]
	if !ok {
		return "", errors.New("the host did not name this chat's thread (_meta.threadId is missing)")
	}
	id, ok := raw.(string)
	if !ok || !uuidPattern.MatchString(id) {
		return "", errors.New("the host's _meta.threadId is malformed")
	}
	if err := lineage(meta); err != nil {
		return "", err
	}
	return id, nil
}

// Binder admits tool calls from one Codex thread. The first BindTool call
// registers that thread and takes the exclusive number; after it succeeds,
// MarkResumed arms delivery. A refusal to take the number is final for this
// process, so retrying cannot acquire it later.
type Binder struct {
	b    *vnbind.Binding
	cwd  string
	host string

	mu      sync.Mutex
	thread  string
	reg     *vnbind.Registration
	resumed bool
	refused error
}

func NewBinder(b *vnbind.Binding, cwd string) *Binder {
	return &Binder{b: b, cwd: cwd, host: fmt.Sprintf("5xb-mcp:%d", os.Getpid())}
}

// Admit decides whether tool may run for the request carrying meta.
func (x *Binder) Admit(tool string, meta map[string]any) error {
	thread, err := Thread(meta)
	if err != nil {
		return err
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.refused != nil {
		return x.refused
	}
	if x.reg == nil {
		if tool != BindTool {
			return ErrNotBound
		}
		return x.bind(thread)
	}
	if thread != x.thread {
		return ErrOtherThread
	}
	// Bound but not yet resumed (the first resume failed): only another
	// resume may run.
	if !x.resumed && tool != BindTool {
		return ErrNotBound
	}
	return x.guardLocked()
}

func (x *Binder) bind(thread string) error {
	b := x.b
	if err := b.Assignments.InScope(b.Record.ID, x.cwd); err != nil {
		return err
	}
	var reg vnbind.Registration
	err := b.Locked(thread, func() error {
		prev, err := b.Load(thread)
		if err != nil && !errors.Is(err, vnbind.ErrNotRegistered) {
			return fmt.Errorf("this chat's earlier registration is unreadable: %v", err)
		}
		h, err := b.Sessions.Attach(thread)
		if err != nil {
			return fmt.Errorf("this chat could not be registered for the number: %v", err)
		}
		reg = vnbind.Registration{Root: b.Assignments.Root(), Handle: h}
		reg.CountStart(prev, x.host)
		if b.Exclusive() {
			l, err := b.Sessions.AcquireLease(h, 0)
			if errors.Is(err, agentsession.ErrInUse) {
				x.refused = vnbind.ErrNotHolder
				return b.Save(reg)
			}
			if err != nil {
				return fmt.Errorf("this chat could not take the number: %v", err)
			}
			reg.Lease = l.Generation
		}
		return b.Save(reg)
	})
	if err != nil {
		return err
	}
	if x.refused != nil {
		return x.refused
	}
	x.thread, x.reg = thread, &reg
	return x.guardLocked()
}

func (x *Binder) guardLocked() error {
	if err := x.b.GuardBoundThread(*x.reg, x.cwd); err != nil {
		return fmt.Errorf("%w: %w", mcpserver.ErrFenced, err)
	}
	return nil
}

// MarkResumed arms delivery after BindTool succeeded for the bound thread.
func (x *Binder) MarkResumed() {
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.reg != nil && x.refused == nil {
		x.resumed = true
	}
}

// BoundThread is the thread rings are queued to, or "" before delivery is
// armed.
func (x *Binder) BoundThread() string {
	x.mu.Lock()
	defer x.mu.Unlock()
	if !x.resumed {
		return ""
	}
	return x.thread
}

// RingGuard is the ringer's guard: nothing is polled or queued before the
// bound chat has resumed; after that the bound registration must still hold
// the number.
func (x *Binder) RingGuard() error {
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.refused != nil {
		return fmt.Errorf("%w: %w", mcpserver.ErrFenced, x.refused)
	}
	if !x.resumed {
		return ErrNotBound
	}
	return x.guardLocked()
}

// Close retires the bound registration when this process, the chat's
// private server, exits, so the number is free for the next chat.
func (x *Binder) Close() error {
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.reg == nil {
		return nil
	}
	err := x.b.Sessions.Retire(x.reg.Handle)
	if errors.Is(err, agentsession.ErrStale) {
		return nil
	}
	return err
}
