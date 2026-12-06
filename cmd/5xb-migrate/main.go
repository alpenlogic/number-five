// Command 5xb-migrate moves a vSwitch installation's data to the Number
// Five names, once, by hand, with everything stopped:
//
//	~/.vswitch                      -> ~/.5xb
//	~/.config/vswitch-license       -> ~/.config/5xb-license
//	$(brew --prefix)/var/vswitch    -> var/5xb
//	$(brew --prefix)/etc/vswitch    -> etc/5xb (vswitch.json -> 5xb.json)
//
// and points each assigned project's hooks and MCP entries at the new
// programs and folders. Without -apply it only reports what it would do.
// It copies and never deletes: the old folders stay as a backup, marked
// MOVED-TO-5XB. It refuses while the old vswitch formula is installed, a
// switch service is registered, or any vSwitch program is running.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/alpenlogic/number-five/internal/migration"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("5xb-migrate", flag.ContinueOnError)
	flags.SetOutput(stderr)
	apply := flags.Bool("apply", false, "migrate (without it, only report)")
	prefix := flags.String("prefix", "", "Homebrew prefix (default: found from this program, or none)")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	home, err := os.UserHomeDir()
	if err != nil {
		fmt.Fprintln(stderr, "5xb-migrate:", err)
		return 1
	}
	if *prefix == "" {
		exe, _ := os.Executable()
		*prefix = brewPrefix(exe)
	}
	rep, err := migration.Run(migration.Options{
		Home: home, Prefix: *prefix, Apply: *apply, LaunchFiles: launchFiles(home),
	})
	for _, line := range rep.Lines {
		fmt.Fprintln(stdout, line)
	}
	if len(rep.Reassign) > 0 {
		fmt.Fprintln(stdout, "\nThese projects' hooks or MCP entries were edited or name programs 5xb-migrate cannot match; they were left as they were. In each, assign the number again with 5xb-vn-assign:")
		for _, p := range rep.Reassign {
			fmt.Fprintln(stdout, "  "+p)
		}
	}
	var refusal *migration.Refusal
	switch {
	case errors.As(err, &refusal):
		fmt.Fprintln(stderr, "5xb-migrate:", err)
		return 3
	case err != nil:
		fmt.Fprintln(stderr, "5xb-migrate:", err)
		return 1
	case !rep.Pending:
	case !*apply:
		fmt.Fprintln(stdout, "\nNothing was changed. Run 5xb-migrate -apply to migrate.")
	default:
		fmt.Fprintln(stdout, "\nDone. Start the switch with 5xb-start.")
	}
	return 0
}

// brewPrefix is the Homebrew prefix this program is installed under.
func brewPrefix(exe string) string {
	if exe, err := filepath.EvalSymlinks(exe); err == nil {
		if i := strings.Index(exe, "/Cellar/number-five/"); i > 0 {
			return exe[:i]
		}
	}
	return ""
}

// launchFiles are the service definitions Homebrew writes for either name.
func launchFiles(home string) []string {
	var out []string
	for _, name := range []string{"vswitch", "number-five"} {
		if runtime.GOOS == "darwin" {
			// Homebrew's older and current service file names.
			out = append(out, filepath.Join(home, "Library", "LaunchAgents", "homebrew.mxcl."+name+".plist"),
				filepath.Join(home, "Library", "LaunchAgents", "sh.brew."+name+".plist"))
		} else {
			out = append(out, filepath.Join(home, ".config", "systemd", "user", "homebrew."+name+".service"),
				filepath.Join(home, ".config", "systemd", "user", "sh.brew."+name+".service"))
		}
	}
	return out
}
