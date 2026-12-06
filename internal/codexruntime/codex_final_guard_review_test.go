package codexruntime

import (
	"strings"
	"testing"
)

// Review regression (Codex, PR #115), adapted to the one-connection submit:
// an assignment revoked during the live trust read must stop the request.
func TestReviewRevocationDuringTrustReadPreventsEnqueue(t *testing.T) {
	b, project := codexBinding(t)
	x := NewBinder(b, project)
	if err := x.Admit(BindTool, hostMeta(threadA)); err != nil {
		t.Fatal(err)
	}
	x.MarkResumed()
	f := &fakeAppServer{answer: host("idle", nil)}
	startFake(t, f)
	q := Queue{Socket: f.socket, Thread: x.BoundThread, Submit: selfHost(t).Submit, Guard: x.RingGuard,
		Trusted: func(string) (bool, error) {
			_, err := b.Assignments.Unassign(b.Record.ID)
			return true, err
		}}
	_ = q.Deliver(t.Context(), "private content", map[string]string{"kind": "note", "from": "peer"})
	if strings.Contains(f.sent(), "thread/queue/add") {
		t.Fatal("queued after the assignment was revoked during the live trust read")
	}
}
