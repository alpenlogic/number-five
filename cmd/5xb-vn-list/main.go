// 5xb-vn-list shows which agent app and project each of the holder's
// numbers is assigned to. It only reads: an interrupted assignment change is
// reported for a later assign or unassign to finish, never repaired here.
//
//	5xb-vn-list [-root DIR] [-all] [-json]
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"text/tabwriter"

	"github.com/alpenlogic/number-five/internal/assignment"
)

func run(args []string, out, errOut io.Writer) int {
	flags := flag.NewFlagSet("5xb-vn-list", flag.ContinueOnError)
	flags.SetOutput(errOut)
	root := flags.String("root", "", "assignment directory (default ~/.5xb)")
	all := flags.Bool("all", false, "include removed assignments")
	asJSON := flags.Bool("json", false, "print the assignments as JSON")
	if err := flags.Parse(args); err != nil || flags.NArg() != 0 {
		fmt.Fprintln(errOut, "usage: 5xb-vn-list [-root DIR] [-all] [-json]")
		return 2
	}
	s, err := assignment.Open(*root)
	if err != nil {
		fmt.Fprintln(errOut, "5xb-vn-list:", err)
		return 1
	}
	m, err := s.Load()
	if err != nil {
		fmt.Fprintln(errOut, "5xb-vn-list:", err)
		return 1
	}
	var shown []assignment.Assignment
	for _, a := range m.Assignments {
		if *all || a.State != assignment.Removed {
			shown = append(shown, a)
		}
	}
	if *asJSON {
		if shown == nil {
			shown = []assignment.Assignment{}
		}
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		if err := enc.Encode(shown); err != nil {
			return 1
		}
		return 0
	}
	if len(shown) == 0 {
		fmt.Fprintln(out, "No numbers are assigned to agents.")
		return 0
	}
	w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "LABEL\tAPP\tMODE\tSTATE\tNUMBER\tPROJECT")
	for _, a := range shown {
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\n", a.Label, a.App, a.SessionMode, a.State, a.VN, a.Project)
	}
	w.Flush()
	for _, a := range shown {
		switch a.State {
		case assignment.Pending, assignment.Revoking:
			fmt.Fprintf(out, "\n%s: an earlier change was interrupted. The next assign or unassign shows the recovery plan before finishing it.\n", a.Label)
		}
		for _, f := range a.Fragments {
			if f.State == assignment.FragmentEdited {
				fmt.Fprintf(out, "\n%s: left your edited entry %v in %s in place.\n", a.Label, f.Key, f.Path)
			}
		}
	}
	return 0
}

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }
