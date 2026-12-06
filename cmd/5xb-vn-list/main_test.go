package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alpenlogic/number-five/internal/assignment"
)

const vn = "d7q2m9x4d1f8a:00000000-0000-4000-8000-000000000001"

func TestListIsReadOnlyAndReportsRecovery(t *testing.T) {
	root := filepath.Join(t.TempDir(), "5xb")
	var out, errOut strings.Builder
	if code := run([]string{"-root", root}, &out, &errOut); code != 0 || !strings.Contains(out.String(), "No numbers") {
		t.Fatalf("empty list: %d %q %q", code, out.String(), errOut.String())
	}
	if _, err := os.Stat(root); !os.IsNotExist(err) {
		t.Fatal("list created the directory")
	}
	s, _ := assignment.Open(root)
	project, _ := assignment.CanonicalProject(t.TempDir())
	a, err := s.Begin(assignment.Request{VN: vn, ServiceURL: "http://127.0.0.1:8087", App: "claude", Project: project, Label: "dev", SessionMode: "shared", Ring: "waiter"})
	if err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(filepath.Join(root, "assignments.json"))
	out.Reset()
	if code := run([]string{"-root", root}, &out, &errOut); code != 0 {
		t.Fatal(errOut.String())
	}
	for _, want := range []string{"dev", "claude", "shared", "pending", vn, project, "interrupted"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("list lacks %q:\n%s", want, out.String())
		}
	}
	after, _ := os.ReadFile(filepath.Join(root, "assignments.json"))
	if string(before) != string(after) {
		t.Fatal("list changed the manifest")
	}
	out.Reset()
	if code := run([]string{"-root", root, "-json"}, &out, &errOut); code != 0 {
		t.Fatal(errOut.String())
	}
	var got []assignment.Assignment
	if err := json.Unmarshal([]byte(out.String()), &got); err != nil || len(got) != 1 || got[0].ID != a.ID {
		t.Fatalf("json %v %s", err, out.String())
	}
	if _, err := s.Recover(); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	run([]string{"-root", root}, &out, &errOut)
	if !strings.Contains(out.String(), "No numbers") {
		t.Fatalf("removed assignment shown without -all:\n%s", out.String())
	}
	out.Reset()
	run([]string{"-root", root, "-all"}, &out, &errOut)
	if !strings.Contains(out.String(), "removed") {
		t.Fatalf("-all lacks removed:\n%s", out.String())
	}
	if code := run([]string{"extra"}, &out, &errOut); code != 2 {
		t.Fatal("extra argument accepted")
	}
}
