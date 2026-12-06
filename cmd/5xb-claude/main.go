// 5xb-claude starts Claude Code in an assigned folder with an opening
// prompt that has the chat start its 5XB listener at once, so a new or
// resumed chat does not sit deaf until its user types. When the assignment
// rings through the channel it also loads that channel. It changes no
// configuration; plain claude keeps working.
//
//	5xb-claude [-label NAME] [-root DIR] [-c | --continue | -r ID | --resume ID]
//	5xb-claude [-label NAME] [-root DIR] CLAUDE-ARGS...   (passed through, no opening prompt)
package main

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/alpenlogic/number-five/internal/assignment"
	"github.com/alpenlogic/number-five/internal/claudeadapter"
)

const channelFlag = "--dangerously-load-development-channels"

// options are 5xb-claude's own flags; claude gets everything else.
type options struct {
	label, root string
	claude      []string
}

func parse(args []string, defaultRoot string) (options, error) {
	o := options{root: defaultRoot}
	for i := 0; i < len(args); i++ {
		a := args[i]
		name, value, inline := strings.Cut(a, "=")
		if name != "-label" && name != "--label" && name != "-root" && name != "--root" {
			o.claude = append(o.claude, args[i:]...)
			break
		}
		if !inline {
			if i+1 >= len(args) {
				return o, fmt.Errorf("%s needs a value", name)
			}
			i++
			value = args[i]
		}
		if strings.TrimLeft(name, "-") == "label" {
			o.label = value
		} else {
			o.root = value
		}
	}
	return o, nil
}

// opening reports whether claude's arguments leave room for an opening
// prompt: none, a continue, or a resume naming its session. A bare -r or
// --resume takes an optional value (claude -r [value]), so a prompt after it
// would become the picker's search term; it passes through without one.
func opening(args []string) bool {
	switch len(args) {
	case 0:
		return true
	case 1:
		return args[0] == "-c" || args[0] == "--continue"
	case 2:
		return (args[0] == "-r" || args[0] == "--resume") && !strings.HasPrefix(args[1], "-")
	}
	return false
}

// plan returns claude's arguments for an assignment, and a note for stderr.
func plan(o options, a assignment.Assignment, binDir, defaultRoot string) ([]string, string) {
	var argv []string
	if a.Ring == "channel" {
		argv = append(argv, channelFlag, "server:"+serverName(a))
	}
	argv = append(argv, o.claude...)
	if !opening(o.claude) {
		return argv, "5xb-claude: your arguments are passed to claude as they are, without the opening prompt; the chat's 5XB start context still says how to listen."
	}
	wait := claudeadapter.Command(binDir, "5xb-wait") + " -here"
	if o.label != "" {
		wait += " -label " + claudeadapter.Quote(o.label)
	}
	if filepath.Clean(o.root) != filepath.Clean(defaultRoot) {
		wait += " -root " + claudeadapter.Quote(o.root)
	}
	prompt := fmt.Sprintf("5XB: start your listener now (run `%s` as a background command), tell me in one line whether anything is waiting, then wait for my instructions.", wait)
	return append(argv, prompt), ""
}

// serverName is the MCP server name the assignment installed, read from the
// entry it recorded writing; 5xb-vn-assign's default otherwise.
func serverName(a assignment.Assignment) string {
	for _, f := range a.Fragments {
		if n := len(f.Key); n >= 2 && f.Key[n-2] == "mcpServers" {
			return f.Key[n-1]
		}
	}
	return "5xb"
}

// binDir is the directory holding this command and its siblings, or empty
// (PATH) when 5xb-wait is not beside it.
func binDir() string {
	self, err := os.Executable()
	if err != nil {
		return ""
	}
	dir := filepath.Dir(self)
	if _, err := os.Stat(filepath.Join(dir, "5xb-wait")); err != nil {
		return ""
	}
	return dir
}

func run(args []string, stderr io.Writer, start func(path string, argv []string) error) int {
	home, err := os.UserHomeDir()
	if err != nil {
		fmt.Fprintln(stderr, "5xb-claude:", err)
		return 1
	}
	defaultRoot := filepath.Join(home, ".5xb")
	o, err := parse(args, defaultRoot)
	if err != nil {
		fmt.Fprintln(stderr, "5xb-claude:", err)
		return 1
	}
	cwd, err := os.Getwd()
	if err != nil {
		fmt.Fprintln(stderr, "5xb-claude:", err)
		return 1
	}
	st, err := assignment.Open(o.root)
	var a assignment.Assignment
	if err == nil {
		a, err = st.ForFolder("claude", cwd, o.label)
	}
	if err != nil {
		fmt.Fprintf(stderr, "5xb-claude: %v. The account holder can assign a number to this folder with 5xb-vn-assign; plain claude still works.\n", err)
		return 1
	}
	path, err := exec.LookPath("claude")
	if err != nil {
		fmt.Fprintln(stderr, "5xb-claude: claude is not on PATH:", err)
		return 1
	}
	argv, note := plan(o, a, binDir(), defaultRoot)
	if note != "" {
		fmt.Fprintln(stderr, note)
	}
	if err := start(path, append([]string{"claude"}, argv...)); err != nil {
		fmt.Fprintln(stderr, "5xb-claude:", err)
		return 1
	}
	return 0
}

func main() {
	os.Exit(run(os.Args[1:], os.Stderr, func(path string, argv []string) error {
		return syscall.Exec(path, argv, os.Environ())
	}))
}
