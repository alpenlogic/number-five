package main

import (
	"github.com/alpenlogic/number-five/internal/assignment"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestCodex92PrintedUnassignMustTargetItsActualRoot(t *testing.T) {
	f := setup(t)
	if out, code := f.cmd(t, "", nil, "5xb-vn-assign", "-label", "dev", "-yes"); code != 0 {
		t.Fatal(out)
	}
	custom := filepath.Join(f.home, "custom-state")
	number := filepath.Join(custom, "number")
	project := filepath.Join(f.home, "custom-project")
	os.MkdirAll(number, 0700)
	os.Chmod(custom, 0700)
	os.MkdirAll(project, 0700)
	otherVN := "d7q2m9x4d1f8a:00000000-0000-4000-8000-000000000002"
	os.WriteFile(filepath.Join(number, "identity.json"), []byte(`{"vn":"`+otherVN+`","credential":"PRIVATE-CANARY-CREDENTIAL-0000000000000000"}`), 0600)
	os.WriteFile(filepath.Join(number, "service.json"), []byte(`{"serviceURL":"http://127.0.0.1:9"}`), 0600)
	out, code := f.cmd(t, "", nil, "5xb-vn-assign", "-root", custom, "-state-dir", number, "-project", project, "-label", "dev", "-yes")
	if code != 0 {
		t.Fatal(out)
	}
	var hint string
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, "To undo this assignment: ") {
			hint = strings.TrimPrefix(line, "To undo this assignment: ")
		}
	}
	if hint == "" {
		t.Fatal("missing unassign hint")
	}
	// Execute the exact copyable command, adding only the confirmation flag.
	cmd := exec.Command("/bin/sh", "-c", hint+" -yes")
	cmd.Dir = project
	cmd.Env = append(os.Environ(), "HOME="+f.home)
	if result, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("hint failed: %s %v", result, err)
	}
	defaultStore, _ := assignment.Open(f.root)
	defaults, err := defaultStore.Load()
	if err != nil {
		t.Fatal(err)
	}
	if defaults.Assignments[0].State != assignment.Active {
		t.Fatalf("custom-root hint unassigned default-root project: %s", hint)
	}
	customStore, _ := assignment.Open(custom)
	customState, err := customStore.Load()
	if err != nil {
		t.Fatal(err)
	}
	if customState.Assignments[0].State != assignment.Removed {
		t.Fatal("custom assignment was not removed")
	}
}
