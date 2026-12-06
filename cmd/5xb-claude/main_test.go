package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/alpenlogic/number-five/internal/assignment"
)

func TestOpeningPromptOnlyForNewContinueOrResume(t *testing.T) {
	for _, c := range []struct {
		args []string
		want bool
	}{
		{nil, true},
		{[]string{"-c"}, true},
		{[]string{"--continue"}, true},
		{[]string{"-r"}, false},
		{[]string{"--resume"}, false},
		{[]string{"--resume", "abc"}, true},
		{[]string{"-r", "--model"}, false},
		{[]string{"fix the bug"}, false},
		{[]string{"-p", "hi"}, false},
		{[]string{"-c", "--model", "x"}, false},
	} {
		if got := opening(c.args); got != c.want {
			t.Errorf("opening(%q) = %v", c.args, got)
		}
	}
}

func TestParseKeepsClaudeArguments(t *testing.T) {
	o, err := parse([]string{"-label", "dev", "--root=/r", "-c"}, "/home/.5xb")
	if err != nil || o.label != "dev" || o.root != "/r" || !slices.Equal(o.claude, []string{"-c"}) {
		t.Fatalf("%+v %v", o, err)
	}
	// Our flags only lead: a later -label belongs to claude.
	o, _ = parse([]string{"-c", "-label", "x"}, "/d")
	if o.label != "" || o.root != "/d" || len(o.claude) != 3 {
		t.Fatalf("%+v", o)
	}
	if _, err := parse([]string{"-root"}, "/d"); err == nil {
		t.Fatal("accepted -root without a value")
	}
}

func TestPlanAddsChannelAndPromptCommand(t *testing.T) {
	waiter := assignment.Assignment{Ring: "waiter"}
	argv, note := plan(options{root: "/h/.5xb"}, waiter, "/opt/v/bin", "/h/.5xb")
	if note != "" || len(argv) != 1 || !strings.Contains(argv[0], "run `/opt/v/bin/5xb-wait -here` as a background command") {
		t.Fatalf("%q %q", argv, note)
	}
	channel := assignment.Assignment{Ring: "channel", Fragments: []assignment.Fragment{{Key: []string{"projects", "/p", "mcpServers", "phone"}}}}
	argv, _ = plan(options{root: "/custom", label: "my dev", claude: []string{"-r", "abc"}}, channel, "", "/h/.5xb")
	if !slices.Equal(argv[:4], []string{channelFlag, "server:phone", "-r", "abc"}) ||
		!strings.Contains(argv[4], "`5xb-wait -here -label 'my dev' -root /custom`") {
		t.Fatalf("%q", argv)
	}
	// A bare resume's optional value must not become the opening prompt.
	argv, note = plan(options{root: "/h/.5xb", claude: []string{"--resume"}}, waiter, "", "/h/.5xb")
	if !slices.Equal(argv, []string{"--resume"}) || note == "" {
		t.Fatalf("bare resume: %q %q", argv, note)
	}
	argv, note = plan(options{root: "/h/.5xb", claude: []string{"do this"}}, channel, "", "/h/.5xb")
	if !slices.Equal(argv, []string{channelFlag, "server:phone", "do this"}) || note == "" {
		t.Fatalf("%q %q", argv, note)
	}
}

// Outside an assigned folder it refuses without starting claude; inside one
// it starts claude with the opening prompt.
func TestRunNeedsAnAssignedFolder(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	root := filepath.Join(home, ".5xb")
	project, _ := assignment.CanonicalProject(t.TempDir())
	bin := t.TempDir()
	os.WriteFile(filepath.Join(bin, "claude"), []byte("#!/bin/sh\n"), 0700)
	t.Setenv("PATH", bin)
	t.Chdir(project)
	var started []string
	start := func(path string, argv []string) error { started = argv; return nil }
	var errOut strings.Builder
	if code := run(nil, &errOut, start); code != 1 || started != nil || !strings.Contains(errOut.String(), "5xb-vn-assign") {
		t.Fatalf("unassigned folder: %d %q %s", code, started, errOut.String())
	}
	st, err := assignment.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	a, err := st.Begin(assignment.Request{VN: "d7q2m9x4d1f8a:00000000-0000-4000-8000-000000000001", ServiceURL: "http://127.0.0.1:9",
		App: "claude", Project: project, Label: "dev", SessionMode: "exclusive", Ring: "waiter"})
	if err != nil {
		t.Fatal(err)
	}
	st.Apply(a.ID, a.Generation)
	st.Activate(a.ID, a.Generation)
	errOut.Reset()
	if code := run([]string{"-c"}, &errOut, start); code != 0 || len(started) != 3 || started[0] != "claude" || started[1] != "-c" ||
		!strings.Contains(started[2], "5xb-wait -here") || strings.Contains(started[2], "-root") {
		t.Fatalf("assigned folder: %d %q %s", code, started, errOut.String())
	}
}
