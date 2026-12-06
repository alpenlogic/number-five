package codexruntime

import (
	"encoding/json"
	"strings"
	"testing"
)

// Review regression (Codex, PR #115), adapted to the one-connection submit:
// an assignment revoked while the host check runs (here, during the host's
// thread/read) must stop the queue request.
func TestReviewRevocationDuringHostCheckPreventsEnqueue(t *testing.T) {
	b, project := codexBinding(t)
	x := NewBinder(b, project)
	if err := x.Admit(BindTool, hostMeta(threadA)); err != nil {
		t.Fatal(err)
	}
	x.MarkResumed()
	if err := x.RingGuard(); err != nil {
		t.Fatal(err)
	}
	read := host("idle", nil)
	f := &fakeAppServer{answer: host("idle", map[string]func(json.RawMessage) any{"thread/read": func(p json.RawMessage) any {
		b.Assignments.Unassign(b.Record.ID)
		return read("thread/read", p)
	}})}
	startFake(t, f)
	q := Queue{Socket: f.socket, Thread: x.BoundThread, Submit: selfHost(t).Submit, Guard: x.RingGuard}
	_ = q.Deliver(t.Context(), "private content", map[string]string{"kind": "note"})
	if strings.Contains(f.sent(), "thread/queue/add") {
		t.Fatal("queued after the assignment was revoked during the host check")
	}
}
