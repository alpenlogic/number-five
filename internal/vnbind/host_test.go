package vnbind

import (
	"errors"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
)

func TestHostStateTellsAClosedHostFromARunningOne(t *testing.T) {
	// Real processes: this one, and one that has exited.
	out, err := exec.Command("ps", "-o", "lstart=", "-p", strconv.Itoa(os.Getpid())).Output()
	if err != nil {
		t.Fatal(err)
	}
	me := strconv.Itoa(os.Getpid()) + "@" + strings.Join(strings.Fields(string(out)), " ")
	if s, pid := (Registration{Host: me}).HostState(); s != HostRunning || pid != os.Getpid() {
		t.Fatalf("running host: %v %d", s, pid)
	}
	if s, _ := (Registration{Host: strconv.Itoa(os.Getpid()) + "@Thu Jan 1 00:00:00 1970"}).HostState(); s != HostReused {
		t.Fatalf("reused PID: %v", s)
	}
	gone := exec.Command("true")
	if err := gone.Run(); err != nil {
		t.Fatal(err)
	}
	r := Registration{Host: strconv.Itoa(gone.Process.Pid) + "@Thu Jan 1 00:00:00 1970"}
	if s, _ := r.HostState(); s != HostGone || !strings.Contains(r.HostText(), "no longer running") {
		t.Fatalf("exited host: %v %q", s, r.HostText())
	}
	for _, host := range []string{"", "A", "@x", "x@y", "1@Thu", "-5@Thu", "12@"} {
		if r := (Registration{Host: host}); r.HostText() != "" {
			t.Fatalf("%q: %q", host, r.HostText())
		}
	}
	defer func(f func(int) (string, error)) { processStart = f }(processStart)
	processStart = func(int) (string, error) { return "", errors.New("ps failed") }
	if s, _ := (Registration{Host: me}).HostState(); s != HostUnknown {
		t.Fatalf("a failed lookup decided something: %v", s)
	}
}
