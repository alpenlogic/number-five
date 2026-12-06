package vnbind

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/alpenlogic/number-five/internal/assignment"
)

func TestCodexSessionTreeCannotAuthorizeEvenWithARegistrationAndLease(t *testing.T) {
	root := filepath.Join(t.TempDir(), "state")
	project, _ := assignment.CanonicalProject(t.TempDir())
	st, _ := assignment.Open(root)
	a, err := st.Begin(assignment.Request{VN: "d7q2m9x4d1f8a:00000000-0000-4000-8000-000000000001", ServiceURL: "http://127.0.0.1:9", App: "codex", Project: project, Label: "dev", SessionMode: "exclusive", Ring: "waiter"})
	if err != nil {
		t.Fatal(err)
	}
	st.Apply(a.ID, a.Generation)
	st.Activate(a.ID, a.Generation)
	os.MkdirAll(a.StateDir, 0700)
	b, err := Open(root, a.ID, a.Generation)
	if err != nil {
		t.Fatal(err)
	}
	h, err := b.Sessions.Attach("shared-session-tree")
	if err != nil {
		t.Fatal(err)
	}
	l, err := b.Sessions.AcquireLease(h, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := b.Guard(Registration{Root: root, Handle: h, Lease: l.Generation}, project); err == nil {
		t.Fatal("unproven chat identity authorized tools or polling")
	}
}
