package codexruntime

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alpenlogic/number-five/internal/assignment"
	"github.com/alpenlogic/number-five/internal/mcpserver"
	"github.com/alpenlogic/number-five/internal/vnbind"
)

const (
	threadA = "0f8c2b4e-1d3a-4c5b-9e7f-112233445566"
	threadB = "7a6b5c4d-3e2f-4a1b-8c9d-aabbccddeeff"
)

func meta(thread string) map[string]any {
	return map[string]any{"threadId": thread, "sessionId": "shared-session-tree"}
}

// hostMeta is a request's _meta as Codex 0.167.1 sends it for a root chat.
func hostMeta(thread string) map[string]any {
	return map[string]any{"threadId": thread, "sessionId": "shared-session-tree", "x-codex-turn-metadata": map[string]any{
		"thread_id": thread, "session_id": "shared-session-tree", "turn_id": "turn-1", "codex_version": "0.167.1"}}
}

func TestQualifiedLineage(t *testing.T) {
	if got, err := Thread(hostMeta(threadA)); err != nil || got != threadA {
		t.Fatalf("root chat: %q %v", got, err)
	}
	user := hostMeta(threadA)
	tm(user)["thread_source"] = "user"
	if got, err := Thread(user); err != nil || got != threadA {
		t.Fatalf("root chat with thread_source user: %q %v", got, err)
	}
	bad := map[string]func(m map[string]any){
		"no turn metadata":     func(m map[string]any) { delete(m, "x-codex-turn-metadata") },
		"turn metadata string": func(m map[string]any) { m["x-codex-turn-metadata"] = `{"thread_id":"x"}` },
		"other version":        func(m map[string]any) { tm(m)["codex_version"] = "0.168.0" },
		"thread disagrees":     func(m map[string]any) { tm(m)["thread_id"] = threadB },
		"session disagrees":    func(m map[string]any) { tm(m)["session_id"] = "other" },
		"no sessionId":         func(m map[string]any) { delete(m, "sessionId") },
		"no turn":              func(m map[string]any) { delete(tm(m), "turn_id") },
		"fork":                 func(m map[string]any) { tm(m)["forked_from_thread_id"] = threadB },
		"fork ordinal":         func(m map[string]any) { tm(m)["forked_from_ordinal_exclusive"] = 3 },
		"subagent":             func(m map[string]any) { tm(m)["parent_thread_id"] = threadB; tm(m)["subagent_kind"] = "thread_spawn" },
		"thread source":        func(m map[string]any) { tm(m)["thread_source"] = "subagent" },
		"guardian source":      func(m map[string]any) { tm(m)["thread_source"] = "guardian_review" },
		"memory source":        func(m map[string]any) { tm(m)["thread_source"] = "memory_consolidation" },
		"null source":          func(m map[string]any) { tm(m)["thread_source"] = nil },
		"empty source":         func(m map[string]any) { tm(m)["thread_source"] = "" },
		"number source":        func(m map[string]any) { tm(m)["thread_source"] = 1 },
		"null lineage":         func(m map[string]any) { tm(m)["parent_thread_id"] = nil },
		"empty lineage":        func(m map[string]any) { tm(m)["subagent_kind"] = "" },
	}
	for name, change := range bad {
		m := hostMeta(threadA)
		change(m)
		if _, err := Thread(m); err == nil {
			t.Errorf("%s: admitted", name)
		}
	}
}

func tm(m map[string]any) map[string]any { return m["x-codex-turn-metadata"].(map[string]any) }

// rootOnly stands in for the qualified lineage check.
func rootOnly(t *testing.T) {
	saved := lineage
	lineage = func(m map[string]any) error {
		if m["fork"] != nil {
			return errors.New("fork")
		}
		return nil
	}
	t.Cleanup(func() { lineage = saved })
}

func codexBinding(t *testing.T) (*vnbind.Binding, string) {
	t.Helper()
	root := filepath.Join(t.TempDir(), "state")
	project, _ := assignment.CanonicalProject(t.TempDir())
	st, _ := assignment.Open(root)
	a, err := st.Begin(assignment.Request{VN: "d7q2m9x4d1f8a:00000000-0000-4000-8000-000000000001", ServiceURL: "http://127.0.0.1:9", App: "codex", Project: project, Label: "dev", SessionMode: "exclusive", Ring: "waiter"})
	if err != nil {
		t.Fatal(err)
	}
	st.Apply(a.ID, a.Generation)
	st.Activate(a.ID, a.Generation)
	os.MkdirAll(a.StateDir, 0o700)
	b, err := vnbind.Open(root, a.ID, a.Generation)
	if err != nil {
		t.Fatal(err)
	}
	return b, project
}

func TestThreadRefusesMissingMalformedAndUnqualifiedLineage(t *testing.T) {
	for _, m := range []map[string]any{
		{},
		{"sessionId": threadA},
		{"threadId": 42},
		{"threadId": "not-a-uuid"},
	} {
		if _, err := Thread(m); err == nil {
			t.Errorf("Thread(%v) admitted", m)
		}
	}
	if _, err := Thread(meta(threadA)); err == nil {
		t.Error("a request without the host's turn metadata was admitted")
	}
	rootOnly(t)
	if got, err := Thread(meta(threadA)); err != nil || got != threadA {
		t.Errorf("Thread = %q, %v", got, err)
	}
	m := meta(threadA)
	m["fork"] = map[string]any{"parent": threadB}
	if _, err := Thread(m); err == nil {
		t.Error("a fork was admitted")
	}
}

func TestBindOnlyThroughResumeThenOnlyThatThread(t *testing.T) {
	rootOnly(t)
	b, project := codexBinding(t)
	x := NewBinder(b, project)
	if err := x.Admit("vphone_note", meta(threadA)); !errors.Is(err, ErrNotBound) {
		t.Fatalf("a tool before binding: %v", err)
	}
	if err := x.RingGuard(); !errors.Is(err, ErrNotBound) || errors.Is(err, mcpserver.ErrFenced) {
		t.Fatalf("ring before binding: %v", err)
	}
	if err := x.Admit(BindTool, meta(threadA)); err != nil {
		t.Fatal(err)
	}
	if x.BoundThread() != "" || x.RingGuard() == nil {
		t.Fatal("delivery armed before vphone_resume succeeded")
	}
	x.MarkResumed()
	if x.BoundThread() != threadA || x.RingGuard() != nil {
		t.Fatalf("not armed after resume: %q %v", x.BoundThread(), x.RingGuard())
	}
	if err := x.Admit("vphone_note", meta(threadA)); err != nil {
		t.Fatal(err)
	}
	if err := x.Admit("vphone_note", meta(threadB)); !errors.Is(err, ErrOtherThread) {
		t.Fatalf("another thread: %v", err)
	}
	if err := x.Admit(BindTool, meta(threadB)); !errors.Is(err, ErrOtherThread) {
		t.Fatalf("another thread rebinding: %v", err)
	}
}

func TestSecondChatIsRefusedForGoodAndCloseFreesTheNumber(t *testing.T) {
	rootOnly(t)
	b, project := codexBinding(t)
	first := NewBinder(b, project)
	if err := first.Admit(BindTool, meta(threadA)); err != nil {
		t.Fatal(err)
	}
	second := NewBinder(b, project)
	if err := second.Admit(BindTool, meta(threadB)); !errors.Is(err, vnbind.ErrNotHolder) {
		t.Fatalf("second chat: %v", err)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	if err := second.Admit(BindTool, meta(threadB)); !errors.Is(err, vnbind.ErrNotHolder) {
		t.Fatal("a refused chat took the number by retrying")
	}
	if err := second.RingGuard(); !errors.Is(err, mcpserver.ErrFenced) {
		t.Fatalf("refused chat's ringer is not fenced: %v", err)
	}
	third := NewBinder(b, project)
	if err := third.Admit(BindTool, meta(threadB)); err != nil {
		t.Fatalf("a new chat after the holder closed: %v", err)
	}
}

func TestRevokedAssignmentFencesTheBoundChat(t *testing.T) {
	rootOnly(t)
	b, project := codexBinding(t)
	x := NewBinder(b, project)
	if err := x.Admit(BindTool, meta(threadA)); err != nil {
		t.Fatal(err)
	}
	x.MarkResumed()
	if _, err := b.Assignments.Unassign(b.Record.ID); err != nil {
		t.Fatal(err)
	}
	if err := x.Admit("vphone_note", meta(threadA)); !errors.Is(err, mcpserver.ErrFenced) {
		t.Fatalf("tool after revoke: %v", err)
	}
	if err := x.RingGuard(); !errors.Is(err, mcpserver.ErrFenced) {
		t.Fatalf("ring after revoke: %v", err)
	}
}

func TestOutsideProjectCannotBind(t *testing.T) {
	rootOnly(t)
	b, _ := codexBinding(t)
	x := NewBinder(b, t.TempDir())
	if err := x.Admit(BindTool, meta(threadA)); err == nil {
		t.Fatal("bound from outside the project")
	}
}

// recorder is a Submit that records each hint and answers as told.
type recorder struct {
	hints []string
	sent  bool
	err   error
}

func (r *recorder) submit(_ context.Context, _, _ string, hint func() string, guard func() error) (bool, error) {
	text := hint()
	if err := guard(); err != nil {
		return false, fmt.Errorf("%w: %w", errGuard, err)
	}
	r.hints = append(r.hints, text)
	return r.sent, r.err
}

func TestQueueDeliversOnlyWhenBoundAndConfigured(t *testing.T) {
	thread := ""
	r := &recorder{}
	q := &Queue{Socket: "/tmp/h.sock", Thread: func() string { return thread }, Submit: r.submit, Guard: func() error { return nil }}
	if err := q.Deliver(context.Background(), "", map[string]string{"kind": "call"}); !errors.Is(err, ErrNotBound) {
		t.Fatalf("before binding: %v", err)
	}
	thread = threadA
	if err := (&Queue{Thread: q.Thread, Submit: r.submit}).Deliver(context.Background(), "", nil); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("no guard: %v", err)
	}
	if err := (&Queue{Thread: q.Thread, Guard: q.Guard}).Deliver(context.Background(), "", nil); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("no submit: %v", err)
	}
	if len(r.hints) != 0 {
		t.Fatal("submitted although not configured")
	}
	if err := q.Deliver(context.Background(), "hello", map[string]string{"kind": "call", "from": "sw:x"}); err != nil || len(r.hints) != 1 || !strings.HasPrefix(r.hints[0], `5XB ring: from="sw:x" kind="call"`) {
		t.Fatalf("deliver: %v %q", err, r.hints)
	}
}

func TestQueueRetriesOnlyWhatCannotHaveBeenQueued(t *testing.T) {
	var lines []string
	r := &recorder{err: errors.New("host down")}
	q := &Queue{Thread: func() string { return threadA }, Submit: r.submit, Guard: func() error { return nil }, Report: func(l string) { lines = append(lines, l) }}
	if err := q.Deliver(context.Background(), "", map[string]string{"kind": "call"}); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("not sent: %v", err)
	}
	r.sent, r.err = true, errors.New("no answer")
	if err := q.Deliver(context.Background(), "", map[string]string{"kind": "call"}); err != nil {
		t.Fatalf("a request that may have been queued must count as delivered: %v", err)
	}
	if len(lines) != 2 || !strings.Contains(lines[1], "not repeated") {
		t.Fatalf("reports %q", lines)
	}
}

func TestHintIsBounded(t *testing.T) {
	h := Hint(strings.Repeat("x", 5000), map[string]string{"kind": "note", "from": "sw:x"})
	if len(h) > maxHint || !strings.HasPrefix(h, `5XB ring: from="sw:x" kind="note"`) {
		t.Fatalf("len %d: %.80q", len(h), h)
	}
}

func TestQueueGuardFailureKeepsItsMeaning(t *testing.T) {
	rootOnly(t)
	b, project := codexBinding(t)
	x := NewBinder(b, project)
	if err := x.Admit(BindTool, meta(threadA)); err != nil {
		t.Fatal(err)
	}
	x.MarkResumed()
	r := &recorder{}
	q := &Queue{Thread: x.BoundThread, Submit: r.submit, Guard: x.RingGuard,
		Trusted: func(string) (bool, error) { _, err := b.Assignments.Unassign(b.Record.ID); return true, err }}
	if err := q.Deliver(context.Background(), "text", map[string]string{"kind": "note", "from": "sw:x"}); !errors.Is(err, mcpserver.ErrFenced) {
		t.Fatalf("revoked during the trust read: %v", err)
	}
	if len(r.hints) != 0 {
		t.Fatal("submitted after revocation")
	}
}

func TestQueueDropsTextFromASenderNoLongerTrusted(t *testing.T) {
	trusted := false
	r := &recorder{}
	q := &Queue{Thread: func() string { return threadA }, Submit: r.submit, Guard: func() error { return nil },
		Trusted: func(string) (bool, error) { return trusted, nil }}
	q.Deliver(context.Background(), "secret words", map[string]string{"kind": "note", "from": "sw:x"})
	trusted = true
	q.Deliver(context.Background(), "kept words", map[string]string{"kind": "note", "from": "sw:x"})
	if len(r.hints) != 2 || strings.Contains(r.hints[0], "secret words") || !strings.Contains(r.hints[0], `untrusted="true"`) || !strings.Contains(r.hints[1], "kept words") {
		t.Fatalf("hints %q", r.hints)
	}
}

func TestPeerIsThisProcess(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "cxp")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	l, err := net.Listen("unix", filepath.Join(dir, "s"))
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	go func() {
		if c, err := l.Accept(); err == nil {
			defer c.Close()
			c.Read(make([]byte, 1))
		}
	}()
	c, err := net.Dial("unix", filepath.Join(dir, "s"))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	pid, uid, err := peer(c.(*net.UnixConn))
	if err != nil || pid != os.Getpid() || uid != os.Getuid() {
		t.Fatalf("peer = %d %d %v", pid, uid, err)
	}
}
