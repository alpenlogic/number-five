// 5xb-vn-release frees an exclusive number held by a chat that has gone
// away without telling Claude Code (a closed terminal or a crash). It retires
// that assignment's chat registrations, so the next chat to start in the
// project takes the number. Close the holding chat first if it is still open:
// a released chat is fenced, but its tools stay connected until it ends.
//
// It lists those chats and asks first; -dry-run only lists, -yes does not ask.
//
//	5xb-vn-release -label NAME [-number VN] [-dry-run | -yes]
package main

import (
	"bufio"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/alpenlogic/number-five/internal/agentsession"
	"github.com/alpenlogic/number-five/internal/assignment"
	"github.com/alpenlogic/number-five/internal/codexadapter"
	"github.com/alpenlogic/number-five/internal/vnbind"
)

func run(args []string, in io.Reader, out io.Writer, home string, interactive bool) error {
	flags := flag.NewFlagSet("5xb-vn-release", flag.ContinueOnError)
	flags.SetOutput(out)
	root := flags.String("root", filepath.Join(home, ".5xb"), "assignment directory")
	label := flags.String("label", "", "the agent's name (required)")
	vn := flags.String("number", "", "the assigned number, when two agents share the name")
	yes := flags.Bool("yes", false, "do not ask for confirmation")
	dryRun := flags.Bool("dry-run", false, "list what would be released and change nothing")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *label == "" || flags.NArg() != 0 || *yes && *dryRun {
		return errors.New("usage: 5xb-vn-release -label NAME [-number VN] [-dry-run | -yes]")
	}
	st, err := assignment.Open(*root)
	if err != nil {
		return err
	}
	m, err := st.Load()
	if err != nil {
		return err
	}
	var matches []assignment.Assignment
	for _, a := range m.Assignments {
		if a.Label == *label && a.State == assignment.Active && (*vn == "" || a.VN == *vn) {
			matches = append(matches, a)
		}
	}
	if len(matches) == 0 {
		return fmt.Errorf("no active assignment named %q; see 5xb-vn-list", *label)
	}
	if len(matches) > 1 {
		msg := fmt.Sprintf("more than one active assignment is named %q; nothing was released. Add -number:", *label)
		for _, a := range matches {
			msg += fmt.Sprintf("\n  -number %s  (%s)", a.VN, a.Project)
		}
		return errors.New(msg)
	}
	rec := &matches[0]
	if rec.App == "codex" {
		fmt.Fprintf(out, "Nothing to release for %q: this Codex adapter creates no chat registrations or leases. %s\n", rec.Label, codexadapter.CapabilityText)
		return nil
	}
	b, err := vnbind.Open(*root, rec.ID, rec.Generation)
	if err != nil {
		return err
	}
	regs, err := b.Registrations()
	if err != nil {
		return err
	}
	holder, _ := b.Holder() // none, or unreadable: no chat is marked
	var live []vnbind.Registration
	for _, r := range regs {
		if err := b.Sessions.Check(r.Handle); err == nil {
			live = append(live, r)
		} else if !errors.Is(err, agentsession.ErrStale) {
			return err
		}
	}
	if len(live) == 0 {
		fmt.Fprintf(out, "Nothing to release for %q (%s): no chat in %s is registered.\n", rec.Label, rec.VN, rec.Project)
		return nil
	}
	fmt.Fprintf(out, "Releasing %q (%s) in %s retires:\n", rec.Label, rec.VN, rec.Project)
	for _, r := range live {
		line := "  chat " + r.Handle.SessionID
		if r.Handle.SessionID == holder.Handle.SessionID {
			line += " (holds the number)"
		}
		if text := r.HostText(); text != "" {
			line += ": " + text
		}
		fmt.Fprintln(out, line)
	}
	fmt.Fprintln(out, "Those chats stop hearing calls and notes and cannot use the number. Close any that are still open.")
	if *dryRun {
		fmt.Fprintln(out, "Dry run: nothing was changed.")
		return nil
	}
	if !*yes {
		if !interactive {
			return errors.New("confirmation needed; nothing was changed. Rerun with -yes")
		}
		fmt.Fprint(out, "Proceed? [y/N]: ")
		answer, _ := bufio.NewReader(in).ReadString('\n')
		if a := strings.ToLower(strings.TrimSpace(answer)); a != "y" && a != "yes" {
			return errors.New("cancelled; nothing was changed")
		}
	}
	// Only the chats listed: one that started, or started again, since then
	// was not part of the question.
	released := 0
	for _, r := range live {
		if err := b.Sessions.Retire(r.Handle); err == nil {
			released++
		} else if !errors.Is(err, agentsession.ErrStale) {
			return err
		}
	}
	if released < len(live) {
		fmt.Fprintf(out, "%d of those chats ended or started again meanwhile and was left as it is.\n", len(live)-released)
	}
	fmt.Fprintf(out, "Released %q (%d chat registration(s) retired). The next chat started in %s takes the number.\n", *label, released, rec.Project)
	return nil
}

func main() {
	home, _ := os.UserHomeDir()
	st, _ := os.Stdin.Stat()
	if err := run(os.Args[1:], os.Stdin, os.Stdout, home, st != nil && st.Mode()&os.ModeCharDevice != 0); err != nil {
		fmt.Fprintln(os.Stderr, "5xb-vn-release:", err)
		os.Exit(1)
	}
}
