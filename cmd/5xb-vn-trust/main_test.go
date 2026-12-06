package main

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/alpenlogic/number-five/internal/assignment"
)

const (
	vnSelf  = "d7q2m9x4d1f8a:00000000-0000-4000-8000-000000000001"
	vnPeer  = "d7q2m9x4d1f8a:00000000-0000-4000-8000-000000000002"
	vnOther = "d7q2m9x4d1f8a:00000000-0000-4000-8000-000000000003"
)

func assigned(t *testing.T, root, project, vn, label string) {
	t.Helper()
	st, err := assignment.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	a, err := st.Begin(assignment.Request{VN: vn, ServiceURL: "http://127.0.0.1:8087", App: "claude", Project: project,
		Label: label, SessionMode: "exclusive", Ring: "waiter"})
	if err == nil {
		err = st.Apply(a.ID, a.Generation)
	}
	if err == nil {
		err = st.Activate(a.ID, a.Generation)
	}
	if err != nil {
		t.Fatal(err)
	}
}

func cmd(t *testing.T, home, cwd string, args ...string) (string, error) {
	t.Helper()
	var out strings.Builder
	err := run(args, &out, home, cwd)
	return out.String(), err
}

func TestTrustCommand(t *testing.T) {
	home := t.TempDir()
	root := filepath.Join(home, ".5xb")
	project, err := assignment.CanonicalProject(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	other, err := assignment.CanonicalProject(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	assigned(t, root, project, vnSelf, "builder")
	assigned(t, root, other, vnPeer, "reviewer")

	out, err := cmd(t, home, project, "list")
	if err != nil || !strings.Contains(out, "trusts no numbers") || !strings.Contains(out, "-own-numbers off") {
		t.Fatalf("default list: %v %q", err, out)
	}
	if out, err = cmd(t, home, project, "add", vnOther, "-name", "Codex"); err != nil || !strings.Contains(out, "Codex ("+vnOther+")") {
		t.Fatalf("add: %v %q", err, out)
	}
	if out, err = cmd(t, home, project, "-own-numbers", "on"); err != nil {
		t.Fatal(err)
	}
	out, err = cmd(t, home, project, "list")
	if err != nil || !strings.Contains(out, "  Codex ("+vnOther+")\n") || !strings.Contains(out, "reviewer ("+vnPeer+")  (one of your numbers") {
		t.Fatalf("list after add and opt-in: %v %q", err, out)
	}
	if out, err = cmd(t, home, project, "remove", vnPeer); err != nil || !strings.Contains(out, "no longer trusts reviewer ("+vnPeer+")") {
		t.Fatalf("remove: %v %q", err, out)
	}
	if out, _ = cmd(t, home, project, "-number", "builder", "list"); strings.Contains(out, vnPeer) {
		t.Fatalf("a removed own number stays out while the opt-in is on: %q", out)
	}
	if _, err = cmd(t, home, t.TempDir(), "list"); err == nil {
		t.Fatal("outside an assigned project without -number must be refused")
	}
	if _, err = cmd(t, home, project, "add", "not-a-vn"); err == nil {
		t.Fatal("a malformed number must be refused")
	}
	if _, err = cmd(t, home, project, "-own-numbers", "maybe"); err == nil {
		t.Fatal("-own-numbers takes on or off")
	}
}
