// 5xb-vn-assign ties an agent app in this project folder to one of the
// holder's numbers. It shows exactly what it will write, asks first, and can be
// undone with 5xb-vn-unassign. It only uses numbers already enrolled (for
// example with 5xb-account enroll); it never enrolls or reads credentials.
//
//	5xb-vn-assign [-label NAME] [-number VN | -state-dir DIR] [-ring waiter|channel] [-trust VN,VN] [-yes]
package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/alpenlogic/number-five/internal/address"
	"github.com/alpenlogic/number-five/internal/assignment"
	"github.com/alpenlogic/number-five/internal/claudeadapter"
	"github.com/alpenlogic/number-five/internal/codexadapter"
	"github.com/alpenlogic/number-five/internal/onboarding"
)

// number is an enrolled number found under the assignment directory.
type number struct {
	VN, StateDir, ServiceURL string
}

// enrolled finds number directories (an identity.json beside a service.json)
// up to three levels below root, reading only the VN and the service binding.
func enrolled(root string) []number {
	var out []number
	filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() && strings.Count(strings.TrimPrefix(path, root), string(filepath.Separator)) > 3 {
			return filepath.SkipDir
		}
		if d.Name() != "identity.json" {
			return nil
		}
		dir := filepath.Dir(path)
		var id struct {
			VN string `json:"vn"`
		}
		var svc struct {
			ServiceURL string `json:"serviceURL"`
		}
		b1, e1 := os.ReadFile(path)
		b2, e2 := os.ReadFile(filepath.Join(dir, "service.json"))
		if e1 == nil && e2 == nil && json.Unmarshal(b1, &id) == nil && json.Unmarshal(b2, &svc) == nil && id.VN != "" {
			out = append(out, number{id.VN, dir, svc.ServiceURL})
		}
		return nil
	})
	sort.Slice(out, func(i, j int) bool { return out[i].StateDir < out[j].StateDir })
	return out
}

type ui struct {
	in          *bufio.Reader
	out         io.Writer
	interactive bool
}

func (u ui) ask(prompt string) (string, error) {
	if !u.interactive {
		return "", errors.New("missing input in a non-interactive run: " + strings.TrimSuffix(prompt, ": "))
	}
	fmt.Fprint(u.out, prompt)
	line, err := u.in.ReadString('\n')
	if err != nil && line == "" {
		return "", errors.New("no answer")
	}
	return strings.TrimSpace(line), nil
}

func (u ui) confirm(prompt string, yes bool) error {
	if yes {
		return nil
	}
	answer, err := u.ask(prompt + " [y/N]: ")
	if err != nil {
		return err
	}
	if a := strings.ToLower(answer); a != "y" && a != "yes" {
		return errors.New("cancelled; nothing was changed")
	}
	return nil
}

type env struct {
	home, cwd, binDir string
	interactive       bool
}

func run(args []string, in io.Reader, out io.Writer, e env) error {
	flags := flag.NewFlagSet("5xb-vn-assign", flag.ContinueOnError)
	flags.SetOutput(out)
	root := flags.String("root", filepath.Join(e.home, ".5xb"), "assignment directory")
	app := flags.String("app", "claude", "agent app: claude or codex (Codex config only; chat attribution and wake unavailable)")
	label := flags.String("label", "", "a name for this agent, such as dev or reviewer")
	vn := flags.String("number", "", "the number (VN) to assign")
	stateDir := flags.String("state-dir", "", "the number's existing private directory")
	serviceURL := flags.String("switch-url", "", "switch origin (default: the one the number was enrolled with)")
	project := flags.String("project", e.cwd, "project folder")
	mode := flags.String("mode", "exclusive", "session mode: exclusive (shared is not available yet)")
	ring := flags.String("ring", "waiter", "Claude rings: waiter or channel; Codex reserves waiter but does not start a listener")
	serverName := flags.String("server-name", "5xb", "the MCP server name to install")
	transport := flags.String("ring-transport", "auto", "how the chat hears rings: auto (the switch's event stream, polling on a switch without one), stream or poll")
	trust := flags.String("trust", "", "comma-separated numbers (VNs) whose notes and caller names the agent is shown; others are announced without their text")
	yes := flags.Bool("yes", false, "do not ask for confirmation")
	ringTimeout := flags.Duration("ring-timeout", 0, "how long this number's calls ring before the switch ends them as no answer, 5s to 5m (default: leave the number's setting; the switch default is 30s)")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("unexpected arguments")
	}
	if r := *ringTimeout; r != 0 && (r%time.Second != 0 || r < 5*time.Second || r > 300*time.Second) {
		return errors.New("-ring-timeout must be whole seconds from 5s to 5m")
	}
	var trusted []string
	for _, t := range strings.Split(*trust, ",") {
		if t = strings.TrimSpace(t); t == "" {
			continue
		}
		if !address.ValidVN(t) {
			return fmt.Errorf("-trust: %q is not a number (VN)", t)
		}
		trusted = append(trusted, t)
	}
	u := ui{bufio.NewReader(in), out, e.interactive}
	if *app != "claude" && *app != "codex" {
		return fmt.Errorf("setup for %q is not available; choose claude or codex", *app)
	}
	if *mode != "exclusive" {
		return errors.New("shared mode is not available yet; use exclusive")
	}
	if *app == "codex" && *ring != "waiter" {
		return errors.New("Codex has no channel adapter; ring=waiter is reserved and does not enable listening or wake")
	}
	st, err := assignment.Open(*root)
	if err != nil {
		return err
	}
	if plan, err := st.RecoveryPlan(); err != nil {
		return err
	} else if len(plan) > 0 {
		fmt.Fprintln(out, "An earlier assign or unassign was interrupted:")
		for _, a := range plan {
			fmt.Fprintf(out, "  %s (%s in %s): %s; it will be rolled back or finished, leaving entries it cannot prove it wrote.\n", a.Label, a.App, a.Project, a.State)
		}
		if err := u.confirm("Finish that first?", *yes); err != nil {
			return err
		}
		outcomes, err := st.Recover()
		report(out, outcomes)
		if err != nil {
			return err
		}
	}
	proj, err := assignment.CanonicalProject(*project)
	if err != nil {
		return err
	}
	appName := "Claude Code"
	if *app == "codex" {
		appName = "Codex"
	}
	if _, err := os.Stat(filepath.Join(e.home, "."+*app)); err != nil {
		fmt.Fprintf(out, "Note: %s was not found; %s may not be set up for this user yet.\n", filepath.Join(e.home, "."+*app), appName)
	}
	bins := claudeadapter.Binaries{MCP: filepath.Join(e.binDir, "5xb-mcp"), Hook: filepath.Join(e.binDir, "5xb-vn-hook")}
	requiredBins := []string{bins.MCP, bins.Hook}
	if *app == "claude" {
		requiredBins = append(requiredBins, filepath.Join(e.binDir, "5xb-wait"))
	}
	for _, b := range requiredBins {
		if _, err := os.Stat(b); err != nil {
			return fmt.Errorf("%s is missing; install 5XB's commands together", b)
		}
	}

	m, err := st.Load()
	if err != nil {
		return err
	}
	taken := map[string]string{}
	for _, a := range m.Assignments {
		if a.State != assignment.Removed {
			taken[a.VN] = a.Label
		}
	}
	var chosen number
	switch {
	case *stateDir != "":
		for _, n := range enrolled(filepath.Dir(*stateDir)) {
			if n.StateDir == filepath.Clean(*stateDir) {
				chosen = n
			}
		}
		if chosen.VN == "" {
			return fmt.Errorf("%s holds no enrolled number", *stateDir)
		}
	default:
		var free []number
		for _, n := range enrolled(*root) {
			if taken[n.VN] == "" && (*vn == "" || n.VN == *vn) {
				free = append(free, n)
			}
		}
		if len(free) == 0 {
			if *vn != "" {
				return fmt.Errorf("%s is not an enrolled, unassigned number under %s", *vn, *root)
			}
			return fmt.Errorf("no unassigned numbers under %s; enroll one with 5xb-account enroll first", *root)
		}
		chosen = free[0]
		if len(free) > 1 {
			fmt.Fprintln(out, "Unassigned numbers:")
			for i, n := range free {
				fmt.Fprintf(out, "  %d. %s  (%s)\n", i+1, n.VN, n.StateDir)
			}
			answer, err := u.ask("Which number? ")
			if err != nil {
				return err
			}
			i, err := strconv.Atoi(answer)
			if err != nil || i < 1 || i > len(free) {
				return errors.New("not one of the listed numbers")
			}
			chosen = free[i-1]
		}
	}
	if owner := taken[chosen.VN]; owner != "" {
		return fmt.Errorf("%s is already assigned (to %s); unassign it first", chosen.VN, owner)
	}
	if *serviceURL == "" {
		*serviceURL = chosen.ServiceURL
	}
	if *label == "" {
		if *label, err = u.ask("Name this agent (for example dev or reviewer): "); err != nil {
			return err
		}
	}

	opts := claudeadapter.Options{Home: e.home, ServerName: *serverName, Bin: bins, Transport: *transport}
	plan := func(a assignment.Assignment) ([]assignment.Fragment, error) {
		return claudeadapter.Plan(st.Root(), a, opts)
	}
	configPath, hookPath := claudeadapter.ClaudeJSON(e.home), claudeadapter.SettingsLocal(proj)
	if *app == "codex" {
		plan = func(a assignment.Assignment) ([]assignment.Fragment, error) {
			return codexadapter.Plan(st.Root(), a, codexadapter.Options{ServerName: *serverName, Bin: bins})
		}
		configPath, hookPath = codexadapter.Config(proj), codexadapter.Hooks(proj)
	}
	fmt.Fprintf(out, "\nAssign %s to %s in %s as %q (%s, ring: %s). This will add:\n", chosen.VN, appName, proj, *label, *mode, *ring)
	fmt.Fprintf(out, "  - MCP server %q for this project only, in %s\n", *serverName, configPath)
	hooks := "SessionStart, UserPromptSubmit (turn-start check), Stop (keep listening) and SessionEnd hooks"
	if *app == "codex" {
		hooks = "SessionStart, UserPromptSubmit (turn-start check, with 5xb-codex) and SessionEnd hooks"
	}
	fmt.Fprintf(out, "  - %s in %s\n", hooks, hookPath)
	fmt.Fprintf(out, "  - a record in %s\n", filepath.Join(*root, "assignments.json"))
	if *app == "codex" {
		fmt.Fprintln(out, "Started with 5xb-codex (Codex CLI 0.167.1), the chat gets calls, notes and wake-ups. Started as plain codex, setup is configuration only: no tools, listener or wake. The number is reserved to this project until unassigned.")
		fmt.Fprintln(out, "Project and hook trust are reviewed in Codex by you; setup never grants trust. These project files may be tracked by git; review before committing.")
		fmt.Fprintln(out, "-trust forwards no text in this adapter while delivery is unavailable.")
	} else if len(trusted) > 0 {
		fmt.Fprintf(out, "The agent is shown notes and caller names from: %s. Others are announced without their text.\n", strings.Join(trusted, ", "))
	} else {
		fmt.Fprintln(out, "No numbers are trusted (-trust), so every note is announced without its text.")
	}
	if *ringTimeout != 0 {
		fmt.Fprintf(out, "Calls from this number ring for %s before the switch ends them as no answer (in %s).\n", *ringTimeout, filepath.Join(chosen.StateDir, "settings.json"))
	}
	fmt.Fprintln(out, "Your other settings are kept. 5xb-vn-unassign removes exactly these entries.")
	if err := u.confirm("Proceed?", *yes); err != nil {
		return err
	}
	a, err := st.Begin(assignment.Request{VN: chosen.VN, ServiceURL: *serviceURL, App: *app, Project: proj, Label: *label,
		SessionMode: *mode, Ring: *ring, StateDir: chosen.StateDir,
		PlanFor: plan})
	if err != nil {
		return err
	}
	if err := st.Apply(a.ID, a.Generation); err != nil {
		outcomes, rerr := st.Recover()
		report(out, outcomes)
		if errors.Is(err, assignment.ErrCollision) {
			return fmt.Errorf("%v\nNothing was assigned. Choose another -server-name, or remove that entry yourself", err)
		}
		return errors.Join(err, rerr)
	}
	if err := st.Activate(a.ID, a.Generation); err != nil {
		return err
	}
	if *ringTimeout != 0 {
		if err := onboarding.WriteSettings(chosen.StateDir, onboarding.Settings{RingTimeoutSeconds: int(*ringTimeout / time.Second)}); err != nil {
			return fmt.Errorf("assigned, but could not save the ring timeout: %v; set ringTimeoutSeconds in %s yourself, or unassign and assign again with -ring-timeout", err, filepath.Join(chosen.StateDir, "settings.json"))
		}
	}
	// -trust seeds the live trust list that 5xb-vn-trust edits.
	for _, vn := range trusted {
		if err := st.AddTrust(a.ID, vn, ""); err != nil {
			return fmt.Errorf("assigned, but could not record trust for %s: %v; add it with 5xb-vn-trust add", vn, err)
		}
	}
	if *app == "codex" {
		fmt.Fprintf(out, "\nDone. %q is configured for %s.\n", *label, chosen.VN)
		fmt.Fprintln(out, "Review project trust and the hooks in Codex (/hooks); no trust is granted by this command. Then start Codex here with 5xb-codex to answer calls and notes; plain codex gets configuration only.")
	} else {
		fmt.Fprintf(out, "\nDone. %q now answers %s.\n", *label, chosen.VN)
		fmt.Fprintln(out, "Start Claude Code in this folder with 5xb-claude (5xb-claude -c to continue the last chat): the chat starts listening at once. A plain claude chat is told how to listen too, once you type.")
		if *ring == "channel" {
			fmt.Fprintf(out, "5xb-claude loads the channel for you; plain claude needs: claude --dangerously-load-development-channels server:%s\n", *serverName)
		}
	}
	if *app == "claude" {
		fmt.Fprintf(out, "To free the number from a chat that closed without ending cleanly: %s\n", claudeadapter.ReleaseCommand(e.binDir, st.Root(), a))
	}
	fmt.Fprintf(out, "To undo this assignment: %s\n", claudeadapter.UnassignCommand(e.binDir, st.Root(), a))
	return nil
}

// commandDir is where this command was run from, without resolving symlinks:
// a package manager's stable link directory (such as Homebrew's bin) survives
// upgrades, while the versioned directory it points into does not.
func commandDir() string {
	path := os.Args[0]
	if !strings.ContainsRune(path, filepath.Separator) {
		if found, err := exec.LookPath(path); err == nil {
			path = found
		}
	}
	if abs, err := filepath.Abs(path); err == nil {
		return filepath.Dir(abs)
	}
	return ""
}

func report(out io.Writer, outcomes []assignment.Outcome) {
	for _, o := range outcomes {
		switch o.Result {
		case assignment.FragmentEdited:
			fmt.Fprintf(out, "  left your edited %v in %s in place\n", o.Fragment.Key, o.Fragment.Path)
		case assignment.FragmentUncertain:
			fmt.Fprintf(out, "  left %v in %s in place: an interrupted write may or may not have added it; remove it yourself if it is 5XB's\n", o.Fragment.Key, o.Fragment.Path)
		}
	}
}

func main() {
	home, _ := os.UserHomeDir()
	cwd, _ := os.Getwd()
	binDir := commandDir()
	st, _ := os.Stdin.Stat()
	interactive := st != nil && st.Mode()&os.ModeCharDevice != 0
	if err := run(os.Args[1:], os.Stdin, os.Stdout, env{home, cwd, binDir, interactive}); err != nil {
		fmt.Fprintln(os.Stderr, "5xb-vn-assign:", err)
		os.Exit(1)
	}
}
