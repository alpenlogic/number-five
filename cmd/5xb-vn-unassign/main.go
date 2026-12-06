// 5xb-vn-unassign undoes 5xb-vn-assign: it revokes the assignment
// first (running chats stop using the number at their next check), then
// removes only the entries 5XB wrote, leaving any you have edited. The
// number stays enrolled and its saved state is kept, ready to assign again.
//
//	5xb-vn-unassign [-label NAME | -number VN] [-yes]   (default: this project's Claude assignment)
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

	"github.com/alpenlogic/number-five/internal/assignment"
)

func run(args []string, in io.Reader, out io.Writer, home, cwd string, interactive bool) error {
	flags := flag.NewFlagSet("5xb-vn-unassign", flag.ContinueOnError)
	flags.SetOutput(out)
	root := flags.String("root", filepath.Join(home, ".5xb"), "assignment directory")
	app := flags.String("app", "claude", "app when selecting this project's assignment: claude or codex")
	label := flags.String("label", "", "the agent's name")
	vn := flags.String("number", "", "the assigned number (VN)")
	yes := flags.Bool("yes", false, "do not ask for confirmation")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("unexpected arguments")
	}
	if *app != "claude" && *app != "codex" {
		return errors.New("app must be claude or codex")
	}
	st, err := assignment.Open(*root)
	if err != nil {
		return err
	}
	m, err := st.Load()
	if err != nil {
		return err
	}
	project, _ := assignment.CanonicalProject(cwd)
	var matches []assignment.Assignment
	for _, a := range m.Assignments {
		if a.State == assignment.Removed {
			continue
		}
		switch {
		case *label != "" && a.Label == *label, *vn != "" && a.VN == *vn,
			*label == "" && *vn == "" && a.For(project) && a.App == *app:
			matches = append(matches, a)
		}
	}
	if len(matches) == 0 {
		return errors.New("no matching assignment; see 5xb-vn-list")
	}
	if len(matches) > 1 {
		return errors.New("more than one assignment matches; name it with -label or -number")
	}
	a := matches[0]
	fmt.Fprintf(out, "Unassign %q (%s, %s in %s)? Chats in that project stop using the number; the entries 5XB added are removed.\n", a.Label, a.VN, a.App, a.Project)
	if !*yes {
		if !interactive {
			return errors.New("confirmation needed; rerun with -yes")
		}
		fmt.Fprint(out, "Proceed? [y/N]: ")
		answer, _ := bufio.NewReader(in).ReadString('\n')
		if a := strings.ToLower(strings.TrimSpace(answer)); a != "y" && a != "yes" {
			return errors.New("cancelled; nothing was changed")
		}
	}
	outcomes, err := st.Unassign(a.ID)
	for _, o := range outcomes {
		switch o.Result {
		case assignment.FragmentRemoved:
			fmt.Fprintf(out, "  removed %v from %s\n", o.Fragment.Key, o.Fragment.Path)
		case assignment.FragmentEdited:
			fmt.Fprintf(out, "  left your edited %v in %s in place\n", o.Fragment.Key, o.Fragment.Path)
		case assignment.FragmentUncertain:
			fmt.Fprintf(out, "  left %v in %s in place (an interrupted write may have added it)\n", o.Fragment.Key, o.Fragment.Path)
		case assignment.FragmentMissing:
			fmt.Fprintf(out, "  %v in %s was already gone\n", o.Fragment.Key, o.Fragment.Path)
		}
	}
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "Done. %s is unassigned and kept enrolled.\n", a.VN)
	return nil
}

func main() {
	home, _ := os.UserHomeDir()
	cwd, _ := os.Getwd()
	st, _ := os.Stdin.Stat()
	if err := run(os.Args[1:], os.Stdin, os.Stdout, home, cwd, st != nil && st.Mode()&os.ModeCharDevice != 0); err != nil {
		fmt.Fprintln(os.Stderr, "5xb-vn-unassign:", err)
		os.Exit(1)
	}
}
