package vnbind

import (
	"errors"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
)

// HostState is what can be told now about a Registration's Host.
type HostState int

const (
	HostUnknown HostState = iota // not recorded, or it cannot be looked up
	HostRunning
	HostGone   // no process here has that PID
	HostReused // the PID's start time differs: another process, or a clock or time zone change
)

// processStart is a process's start time as hooks record it, or "" if no
// process has that PID.
var processStart = func(pid int) (string, error) {
	out, err := exec.Command("ps", "-o", "lstart=", "-p", strconv.Itoa(pid)).Output()
	start := strings.Join(strings.Fields(string(out)), " ")
	if exit := (*exec.ExitError)(nil); errors.As(err, &exit) && exit.ExitCode() == 1 && start == "" {
		return "", nil
	}
	return start, err
}

// HostState looks up the process that last started this chat. It informs a
// person deciding whether to release a number. It is not proof that a chat
// ended (a chat can be open in more than one process, or outside this
// process namespace) and never frees a number by itself.
func (r Registration) HostState() (HostState, int) {
	id, start, ok := strings.Cut(r.Host, "@")
	pid, err := strconv.Atoi(id)
	if !ok || err != nil || pid < 2 || start == "" {
		return HostUnknown, 0
	}
	switch now, err := processStart(pid); {
	case err != nil:
		return HostUnknown, pid
	case now == "":
		return HostGone, pid
	case now != start:
		return HostReused, pid
	}
	return HostRunning, pid
}

// HostText says what HostState found, or "" when nothing is known.
func (r Registration) HostText() string {
	state, pid := r.HostState()
	switch state {
	case HostRunning:
		return fmt.Sprintf("it last started in process %d, which is still running", pid)
	case HostGone:
		return fmt.Sprintf("it last started in process %d, which is no longer running here", pid)
	case HostReused:
		return fmt.Sprintf("it last started in process %d, but that process now has a different start time", pid)
	}
	return ""
}

// Holder is the saved registration of the chat holding an exclusive number.
func (b *Binding) Holder() (Registration, error) {
	l, err := b.Sessions.CurrentLease()
	if err != nil {
		return Registration{}, err
	}
	r, err := b.Load(l.SessionID)
	if err == nil && (r.Lease != l.Generation || r.Handle.Generation != l.Registration) {
		return Registration{}, ErrReplaced
	}
	return r, err
}
