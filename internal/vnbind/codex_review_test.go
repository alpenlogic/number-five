package vnbind

import (
	"github.com/alpenlogic/number-five/internal/assignment"
	"os"
	"path/filepath"
	"testing"
)

func TestCodexRegistrationSaveMustNotFollowChatsSymlink(t *testing.T) {
	root := filepath.Join(t.TempDir(), "state")
	project, _ := assignment.CanonicalProject(t.TempDir())
	st, _ := assignment.Open(root)
	a, err := st.Begin(assignment.Request{VN: "d7q2m9x4d1f8a:00000000-0000-4000-8000-000000000001", ServiceURL: "http://127.0.0.1:9", App: "claude", Project: project, Label: "dev", SessionMode: "exclusive", Ring: "waiter"})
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
	outside := t.TempDir()
	os.Chmod(outside, 0755)
	if err = os.Symlink(outside, filepath.Join(root, "chats")); err != nil {
		t.Fatal(err)
	}
	if err = b.Save(Registration{Root: root, Handle: h}); err == nil {
		t.Fatal("saved private registration through chats symlink")
	}
	entries, err := os.ReadDir(outside)
	if err != nil || len(entries) != 0 {
		t.Fatal("changed symlink target")
	}
}
