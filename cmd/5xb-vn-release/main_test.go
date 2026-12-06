package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alpenlogic/number-five/internal/agentsession"
	"github.com/alpenlogic/number-five/internal/assignment"
	"github.com/alpenlogic/number-five/internal/vnbind"
)

func TestReleaseAsksAndRetiresOnlyWhatItListed(t *testing.T) {
	root := filepath.Join(t.TempDir(), "state")
	st, err := assignment.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	project, _ := assignment.CanonicalProject(t.TempDir())
	a, err := st.Begin(assignment.Request{VN: "d7q2m9x4d1f8a:00000000-0000-4000-8000-000000000001", ServiceURL: "http://127.0.0.1:9", App: "claude", Project: project, Label: "dev", SessionMode: "exclusive", Ring: "waiter"})
	if err := errors.Join(err, st.Apply(a.ID, a.Generation), st.Activate(a.ID, a.Generation), os.MkdirAll(a.StateDir, 0700)); err != nil {
		t.Fatal(err)
	}
	b, err := vnbind.Open(root, a.ID, a.Generation)
	if err != nil {
		t.Fatal(err)
	}
	start := func(chat string) vnbind.Registration {
		t.Helper()
		h, err := b.Sessions.Attach(chat)
		if err != nil {
			t.Fatal(err)
		}
		r := vnbind.Registration{Root: root, Handle: h}
		if l, err := b.Sessions.AcquireLease(h, 0); err == nil {
			r.Lease = l.Generation
		}
		if err := b.Save(r); err != nil {
			t.Fatal(err)
		}
		return r
	}
	release := func(in interface{ Read([]byte) (int, error) }, interactive bool, extra ...string) (string, error) {
		var out bytes.Buffer
		err := run(append([]string{"-root", root, "-label", "dev"}, extra...), in, &out, t.TempDir(), interactive)
		return out.String(), err
	}
	if out, err := release(strings.NewReader(""), false); err != nil || !strings.Contains(out, "Nothing to release") {
		t.Fatalf("no chats: %v %s", err, out)
	}
	held, other := start("held"), start("other")
	current := func(r vnbind.Registration) bool {
		err := b.Sessions.Check(r.Handle)
		if err != nil && !errors.Is(err, agentsession.ErrStale) {
			t.Fatal(err)
		}
		return err == nil
	}
	for name, try := range map[string]func() (string, error){
		"no terminal": func() (string, error) { return release(strings.NewReader("y\n"), false) },
		"no":          func() (string, error) { return release(strings.NewReader("n\n"), true) },
		"no answer":   func() (string, error) { return release(strings.NewReader(""), true) },
		"both flags":  func() (string, error) { return release(strings.NewReader(""), true, "-yes", "-dry-run") },
	} {
		if out, err := try(); err == nil || !current(held) || !current(other) {
			t.Fatalf("%s: %v %s", name, err, out)
		}
	}
	out, err := release(strings.NewReader("y\n"), true, "-dry-run")
	if err != nil || !current(held) || !current(other) || !strings.Contains(out, "chat held (holds the number)") || !strings.Contains(out, "chat other\n") {
		t.Fatalf("dry run: %v %s", err, out)
	}
	// A chat that starts while the question is open is left alone.
	var late vnbind.Registration
	out, err = release(answering(func() { late = start("late") }), true)
	if err != nil || current(held) || current(other) || !current(late) || !strings.Contains(out, "2 chat registration(s) retired") {
		t.Fatalf("release: %v %s", err, out)
	}
	if out, err = release(nil, false, "-yes"); err != nil || current(late) || !strings.Contains(out, "chat late") {
		t.Fatalf("-yes: %v %s", err, out)
	}
}

// answering says yes after running before.
type answering func()

func (before answering) Read(p []byte) (int, error) {
	before()
	return copy(p, "y\n"), nil
}
