// 5xb-vn-trust chooses which numbers an assigned agent hears from in
// full. A trusted number's note text, call message text and caller name are
// pushed to the agent; others are announced by name and number only. Changes
// apply from the next ring, with no reassigning or restart. Names are shown
// as "Name (VN)" and never replace the number.
//
//	5xb-vn-trust [-number VN|label] [-app claude|codex] add VN [-name NAME]
//	5xb-vn-trust [-number VN|label] [-app claude|codex] remove VN
//	5xb-vn-trust [-number VN|label] [-app claude|codex] list
//	5xb-vn-trust -own-numbers on|off
//
// Without -number, it acts on this project folder's assignment.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/alpenlogic/number-five/internal/address"
	"github.com/alpenlogic/number-five/internal/assignment"
)

const usage = `usage:
  5xb-vn-trust [-number VN|label] add VN [-name NAME]
  5xb-vn-trust [-number VN|label] remove VN
  5xb-vn-trust [-number VN|label] list
  5xb-vn-trust -own-numbers on|off`

func run(args []string, out io.Writer, home, cwd string) error {
	flags := flag.NewFlagSet("5xb-vn-trust", flag.ContinueOnError)
	flags.SetOutput(out)
	root := flags.String("root", filepath.Join(home, ".5xb"), "assignment directory")
	app := flags.String("app", "claude", "app when selecting this project's assignment: claude or codex")
	number := flags.String("number", "", "the assigned number (VN) or its label")
	own := flags.String("own-numbers", "", "on: all your numbers trust each other; off (the default): they do not")
	if err := flags.Parse(args); err != nil {
		return err
	}
	st, err := assignment.Open(*root)
	if err != nil {
		return err
	}
	if *own != "" {
		if flags.NArg() != 0 || *number != "" {
			return errors.New("-own-numbers applies to all your numbers; give it alone")
		}
		if *own != "on" && *own != "off" {
			return errors.New("-own-numbers must be on or off")
		}
		if err := st.SetOwnNumbers(*own == "on"); err != nil {
			return err
		}
		if *own == "on" {
			fmt.Fprintln(out, "Your numbers now trust each other, from the next ring. A number you remove with 5xb-vn-trust remove stays untrusted.")
		} else {
			fmt.Fprintln(out, "Your numbers no longer trust each other, unless you added them with 5xb-vn-trust add.")
		}
		return nil
	}
	if flags.NArg() == 0 {
		return errors.New(usage)
	}
	cmd, rest := flags.Arg(0), flags.Args()[1:]
	a, err := pick(st, *number, *app, cwd)
	if err != nil {
		return err
	}
	switch cmd {
	case "add":
		sub := flag.NewFlagSet("add", flag.ContinueOnError)
		sub.SetOutput(out)
		name := sub.String("name", "", "what to call this number, shown as Name (VN)")
		vn, err := oneVN(sub, rest)
		if err != nil {
			return err
		}
		if err := st.AddTrust(a.ID, vn, *name); err != nil {
			return err
		}
		tr, err := st.TrustFor(a.ID)
		if err != nil {
			return err
		}
		fmt.Fprintf(out, "%s now hears %s in full, from the next ring.\n", a.Label, tr.Display(vn))
	case "remove":
		vn, err := oneVN(flag.NewFlagSet("remove", flag.ContinueOnError), rest)
		if err != nil {
			return err
		}
		if err := st.RemoveTrust(a.ID, vn); err != nil {
			return err
		}
		tr, err := st.TrustFor(a.ID)
		if err != nil {
			return err
		}
		fmt.Fprintf(out, "%s no longer trusts %s, from the next ring. Text already shown to a chat cannot be taken back.\n", a.Label, tr.Display(vn))
	case "list":
		if len(rest) != 0 {
			return errors.New(usage)
		}
		tr, err := st.TrustFor(a.ID)
		if err != nil {
			return err
		}
		list := tr.List()
		if len(list) == 0 {
			fmt.Fprintf(out, "%s (%s) trusts no numbers: every caller is announced without their text.\n", a.Label, a.VN)
		} else {
			fmt.Fprintf(out, "%s (%s) hears these numbers in full:\n", a.Label, a.VN)
			for _, vn := range list {
				why := ""
				if !tr.Explicit(vn) {
					why = "  (one of your numbers; -own-numbers on)"
				}
				fmt.Fprintf(out, "  %s%s\n", tr.Display(vn), why)
			}
		}
		if !tr.OwnNumbers() {
			fmt.Fprintln(out, "Your own numbers do not trust each other (-own-numbers off).")
		}
	default:
		return errors.New(usage)
	}
	return nil
}

// oneVN parses "VN [flags]" or "[flags] VN".
func oneVN(fs *flag.FlagSet, args []string) (string, error) {
	vn := ""
	if len(args) > 0 && len(args[0]) > 0 && args[0][0] != '-' {
		vn, args = args[0], args[1:]
	}
	if err := fs.Parse(args); err != nil {
		return "", err
	}
	if vn == "" && fs.NArg() == 1 {
		vn = fs.Arg(0)
	} else if fs.NArg() != 0 {
		return "", errors.New(usage)
	}
	if !address.ValidVN(vn) {
		return "", fmt.Errorf("%q is not a number (VN)", vn)
	}
	return vn, nil
}

// pick finds the assignment named by -number (VN or label), or else this
// project's assignment for app.
func pick(st *assignment.Store, number, app, cwd string) (assignment.Assignment, error) {
	if app != "claude" && app != "codex" {
		return assignment.Assignment{}, errors.New("app must be claude or codex")
	}
	m, err := st.Load()
	if err != nil {
		return assignment.Assignment{}, err
	}
	project, _ := assignment.CanonicalProject(cwd)
	var matches []assignment.Assignment
	for _, a := range m.Assignments {
		if a.State == assignment.Removed {
			continue
		}
		if number != "" && (a.VN == number || a.Label == number) || number == "" && a.For(project) && a.App == app {
			matches = append(matches, a)
		}
	}
	switch len(matches) {
	case 0:
		return assignment.Assignment{}, errors.New("no matching assignment; run this in the project folder or name it with -number (see 5xb-vn-list)")
	case 1:
		return matches[0], nil
	}
	return assignment.Assignment{}, errors.New("more than one assignment matches; name it with -number")
}

func main() {
	home, _ := os.UserHomeDir()
	cwd, _ := os.Getwd()
	if err := run(os.Args[1:], os.Stdout, home, cwd); err != nil {
		fmt.Fprintln(os.Stderr, "5xb-vn-trust:", err)
		os.Exit(1)
	}
}
