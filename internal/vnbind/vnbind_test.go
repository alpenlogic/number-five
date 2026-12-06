package vnbind

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/alpenlogic/number-five/internal/agentsession"
	"github.com/alpenlogic/number-five/internal/assignment"
)

// A registration file that is a link, or readable by others, is refused.
func TestLoadRefusesUnsafeRegistration(t *testing.T) {
	root := filepath.Join(t.TempDir(), "state")
	project, _ := assignment.CanonicalProject(t.TempDir())
	st, _ := assignment.Open(root)
	a, err := st.Begin(assignment.Request{VN: "d7q2m9x4d1f8a:00000000-0000-4000-8000-000000000001", ServiceURL: "http://127.0.0.1:9",
		App: "claude", Project: project, Label: "dev", SessionMode: "exclusive", Ring: "waiter"})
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
	h, err := b.Sessions.Attach("chat")
	if err != nil {
		t.Fatal(err)
	}
	if err := b.Save(Registration{Root: root, Handle: h}); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Load("chat"); err != nil {
		t.Fatal(err)
	}
	dir, _ := b.chatDir(false)
	path := filepath.Join(dir, agentsession.Key("claude", "chat")+".json")
	os.Chmod(path, 0644)
	if _, err := b.Load("chat"); err == nil {
		t.Fatal("loaded a registration readable by others")
	}
	moved := filepath.Join(t.TempDir(), "elsewhere.json")
	os.Rename(path, moved)
	os.Chmod(moved, 0600)
	os.Symlink(moved, path)
	if _, err := b.Load("chat"); err == nil {
		t.Fatal("loaded a registration through a link")
	}
	if _, err := b.Registrations(); err == nil {
		t.Fatal("listed a registration through a link")
	}
}

// newExclusive makes an active exclusive assignment and opens its binding.
func newExclusive(t *testing.T) (*Binding, string, string) {
	t.Helper()
	root := filepath.Join(t.TempDir(), "state")
	project, _ := assignment.CanonicalProject(t.TempDir())
	st, _ := assignment.Open(root)
	a, err := st.Begin(assignment.Request{VN: "d7q2m9x4d1f8a:00000000-0000-4000-8000-000000000001", ServiceURL: "http://127.0.0.1:9",
		App: "claude", Project: project, Label: "dev", SessionMode: "exclusive", Ring: "waiter"})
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
	return b, root, project
}

// attachHolder registers chat as a start hook does and takes the lease.
func attachHolder(t *testing.T, b *Binding, root, chat string) Registration {
	t.Helper()
	h, err := b.Sessions.Attach(chat)
	if err != nil {
		t.Fatal(err)
	}
	l, err := b.Sessions.AcquireLease(h, 0)
	if err != nil {
		t.Fatal(err)
	}
	r := Registration{Root: root, Handle: h, Lease: l.Generation}
	if err := b.Save(r); err != nil {
		t.Fatal(err)
	}
	return r
}

// A short session reference opens the saved registration; a token from an
// earlier start hook still opens what it names; neither parses as the other.
func TestOpenSessionTakesARefOrAnOldToken(t *testing.T) {
	b, root, project := newExclusive(t)
	reg := attachHolder(t, b, root, "chat")
	ref := Ref(reg)
	if len(ref) > 100 {
		t.Fatalf("reference %q is not short", ref)
	}
	if ob, r, err := OpenSession(root, ref); err != nil || r != reg || ob.Guard(r, project) != nil {
		t.Fatalf("ref opened %+v, %v", r, err)
	}
	token, _ := Token(reg)
	if _, err := ParseRef(token); err == nil {
		t.Fatal("a token parsed as a reference")
	}
	if _, r, err := OpenSession("/elsewhere", token); err != nil || r != reg {
		t.Fatalf("token opened %+v, %v", r, err)
	}
	id := b.Record.ID
	for _, bad := range []string{id + ".1.1.1:other-chat", id + ".9.1.1:chat", id + ".1.2.1:chat", id + ".1.1.2:chat",
		"chat", id + ".0.1.1:chat", id + ".1.0.1:chat", id + ".1.1:chat", ":chat", ".1.1.1:chat"} {
		if _, _, err := OpenSession(root, bad); err == nil {
			t.Fatalf("opened %q", bad)
		}
	}
}

// A reference from an earlier start never adopts the chat's replacement
// registration or a lease it took again, just as its token would not
// (Codex review of #140).
func TestAnOldRefCannotAdoptAReplacement(t *testing.T) {
	b, root, project := newExclusive(t)
	first := attachHolder(t, b, root, "chat")
	ref := Ref(first)
	if err := b.Sessions.Retire(first.Handle); err != nil {
		t.Fatal(err)
	}
	second := attachHolder(t, b, root, "chat")
	if second.Handle.Generation == first.Handle.Generation {
		t.Fatal("no replacement")
	}
	if rb, rr, err := OpenSession(root, ref); err == nil && rb.Guard(rr, project) == nil {
		t.Fatalf("old ref adopted registration %d (lease %d)", rr.Handle.Generation, rr.Lease)
	}
	if _, _, err := OpenSession(root, Ref(second)); err != nil {
		t.Fatal(err)
	}

	// The same registration taking a new lease (an authorized takeover)
	// leaves references to the earlier lease unable to open.
	ref = Ref(second)
	l, err := b.Sessions.Takeover(second.Handle, second.Lease, 0)
	if err != nil {
		t.Fatal(err)
	}
	if l.Generation == second.Lease {
		t.Fatal("lease generation did not change")
	}
	second.Lease = l.Generation
	if err := b.Save(second); err != nil {
		t.Fatal(err)
	}
	if rb, rr, err := OpenSession(root, ref); err == nil && rb.Guard(rr, project) == nil {
		t.Fatalf("old ref adopted lease %d", rr.Lease)
	}
	if _, _, err := OpenSession(root, Ref(second)); err != nil {
		t.Fatal(err)
	}
}
