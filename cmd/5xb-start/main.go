// 5xb-start starts the switch and keeps it running, choosing how by
// itself so the user never has to. Where Homebrew can install a login
// service it uses one; where it cannot (a work computer that locks
// ~/Library/LaunchAgents, Linux without systemd, an install without
// Homebrew) it runs the switch in the background under the user's own
// account. Neither path needs administrator rights.
//
//	5xb-start [-config FILE] [-background] [-quiet]
//	5xb-start -status | -stop | -restart [-config FILE]
//	5xb-start -at-login | -no-at-login [-config FILE]
package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/alpenlogic/number-five/internal/dataroot"
)

// marker ends the one line -at-login adds to the user's shell startup file,
// so -no-at-login and a later -at-login find exactly that line.
const marker = "# added by vswitch-start -at-login"

// setup is where one switch's configuration, binary, log and supervisor
// lock live.
type setup struct {
	config      string
	address     string
	restartCode int
	drain       int
	stateDir    string
	logFile     string
	pidFile     string
	switchBin   string
	self        string
	prefix      string
	// workDir is where the switch runs, so relative paths in its
	// configuration mean what they did: Homebrew's var/5xb, as for its
	// service, for the Homebrew configuration, else the folder 5xb-start
	// was first run from.
	workDir string
	// brewConfig is true for the Homebrew install's own configuration, the
	// only one its service runs.
	brewConfig bool
}

// brewPrefix finds the Homebrew prefix that installed exe, or "" for an
// install without Homebrew.
func brewPrefix(exe string) string {
	if i := strings.Index(exe, "/Cellar/number-five/"); i > 0 {
		return exe[:i]
	}
	if parent := filepath.Dir(filepath.Dir(exe)); isDir(filepath.Join(parent, "Cellar", "number-five")) {
		return parent
	}
	return ""
}

func isDir(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func locate(configFlag, exe string) (setup, error) {
	return locateIn(configFlag, "", exe)
}

// locateIn is locate with the working folder dir that an earlier
// 5xb-start chose, or "" to choose it now.
func locateIn(configFlag, dir, exe string) (setup, error) {
	s := setup{config: configFlag, self: exe, prefix: brewPrefix(exe)}
	var brewDefault string
	if s.prefix != "" {
		brewDefault = dataroot.SwitchConfig(s.prefix)
	}
	if s.config == "" {
		if s.prefix == "" {
			return s, errors.New("give the switch configuration with -config FILE")
		}
		s.config = brewDefault
	}
	if abs, err := filepath.Abs(s.config); err == nil {
		s.config = abs
	}
	s.brewConfig = brewDefault != "" && sameFile(s.config, brewDefault)
	if brewDefault != "" && (s.config == brewDefault || s.brewConfig) {
		if err := dataroot.CheckSwitch(s.prefix); err != nil {
			return s, err
		}
	}
	switch {
	case dir != "":
		s.workDir = dir
	case s.brewConfig:
		s.workDir = dataroot.SwitchVar(s.prefix)
	default:
		wd, err := os.Getwd()
		if err != nil {
			return s, err
		}
		s.workDir = wd
	}
	data, err := os.ReadFile(s.config)
	if err != nil {
		return s, err
	}
	var cfg struct {
		Address         string `json:"address"`
		LogDirectory    string `json:"logDirectory"`
		RestartExitCode int    `json:"restartExitCode"`
		DrainSeconds    int    `json:"drainSeconds"`
	}
	if err := json.Unmarshal(data, &cfg); err != nil {
		return s, fmt.Errorf("%s: %w", s.config, err)
	}
	if cfg.Address == "" || cfg.LogDirectory == "" {
		return s, fmt.Errorf("%s has no address or logDirectory", s.config)
	}
	s.address, s.restartCode, s.drain = cfg.Address, cfg.RestartExitCode, cfg.DrainSeconds
	logDir := cfg.LogDirectory
	if !filepath.IsAbs(logDir) {
		logDir = filepath.Join(s.workDir, logDir)
	}
	s.stateDir = filepath.Dir(filepath.Clean(logDir))
	s.pidFile = filepath.Join(s.stateDir, "5xb-start.pid")
	s.logFile = filepath.Join(s.stateDir, "5xb.log")
	s.switchBin = filepath.Join(filepath.Dir(exe), "5xb")
	if s.prefix != "" {
		// The same log Homebrew's service writes, and the opt link, which
		// still points at the installed version after an upgrade removes
		// the old one.
		s.logFile = filepath.Join(s.prefix, "var", "log", "5xb.log")
		if opt := filepath.Join(s.prefix, "opt", "number-five", "bin", "5xb"); exists(opt) {
			s.switchBin = opt
		}
		if link := filepath.Join(s.prefix, "bin", "5xb-start"); exists(link) {
			s.self = link
		}
	}
	return s, nil
}

func sameFile(a, b string) bool {
	if a == b {
		return true
	}
	ia, errA := os.Stat(a)
	ib, errB := os.Stat(b)
	return errA == nil && errB == nil && os.SameFile(ia, ib)
}

func (s setup) url() string { return "http://" + s.address }

// answering reports whether a switch responds at the configured address.
func (s setup) answering() bool {
	client := http.Client{Timeout: time.Second}
	resp, err := client.Get(s.url() + "/service")
	if err != nil {
		return false
	}
	resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}

func (s setup) waitAnswering(limit time.Duration) bool {
	for deadline := time.Now().Add(limit); time.Now().Before(deadline); time.Sleep(250 * time.Millisecond) {
		if s.answering() {
			return true
		}
	}
	return false
}

// openControl opens the PID file only if it and its folder are this user's
// own and not writable by others, and never through a symbolic link, so
// neither the supervisor's write nor the process ID that -stop signals can
// come from someone else's file.
func (s setup) openControl(flags int) (*os.File, error) {
	uid := uint32(os.Getuid())
	owned := func(info os.FileInfo) bool {
		st, ok := info.Sys().(*syscall.Stat_t)
		return ok && st.Uid == uid && info.Mode().Perm()&0o022 == 0
	}
	if info, err := os.Lstat(s.stateDir); err != nil {
		return nil, err
	} else if !info.IsDir() || !owned(info) {
		return nil, fmt.Errorf("%s is not a folder of yours that only you can write", s.stateDir)
	}
	f, err := os.OpenFile(s.pidFile, flags|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0o600)
	if err != nil {
		return nil, err
	}
	if info, err := f.Stat(); err != nil || !info.Mode().IsRegular() || !owned(info) {
		f.Close()
		return nil, fmt.Errorf("%s is not a file of yours that only you can write", s.pidFile)
	}
	return f, nil
}

// supervisor returns the background supervisor's process ID, or 0 when none
// holds the lock on the PID file.
func (s setup) supervisor() int {
	f, err := s.openControl(os.O_RDONLY)
	if err != nil {
		return 0
	}
	defer f.Close()
	if syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) == nil {
		syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		return 0
	}
	data, _ := io.ReadAll(f)
	pid, _ := strconv.Atoi(strings.TrimSpace(string(data)))
	return pid
}

// brew returns Homebrew's command when its service would run this switch,
// or "".
func (s setup) brew() string {
	if !s.brewConfig {
		return ""
	}
	if path := filepath.Join(s.prefix, "bin", "brew"); exists(path) {
		return path
	}
	path, _ := exec.LookPath("brew")
	return path
}

// tail returns the last n lines of the log, for a start that failed.
func tail(path string, n int) []string {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	var lines []string
	for sc := bufio.NewScanner(f); sc.Scan(); {
		lines = append(lines, sc.Text())
		if len(lines) > n {
			lines = lines[1:]
		}
	}
	return lines
}

func (s setup) startFailed(out io.Writer) int {
	fmt.Fprintf(out, "The switch did not start. The last lines of %s:\n", s.logFile)
	for _, line := range tail(s.logFile, 10) {
		fmt.Fprintln(out, "  "+line)
	}
	fmt.Fprintln(out, "The log says why; a missing or expired license is the most common cause.")
	return 1
}

func start(s setup, background, quiet bool, out io.Writer) int {
	if s.answering() {
		if !quiet {
			fmt.Fprintf(out, "5XB is already running at %s.\n", s.url())
		}
		return 0
	}
	if brew := s.brew(); brew != "" && !background {
		if exec.Command(brew, "services", "start", "number-five").Run() == nil {
			if !s.waitAnswering(15 * time.Second) {
				return s.startFailed(out)
			}
			if !quiet {
				fmt.Fprintf(out, "5XB is running at %s as a Homebrew service. It starts again when you log in.\n", s.url())
			}
			return 0
		}
		if !quiet {
			fmt.Fprintln(out, "This computer does not let Homebrew add a login service (often a work computer's policy), so 5XB runs in the background instead.")
		}
	}
	if err := os.MkdirAll(filepath.Dir(s.logFile), 0o755); err != nil {
		fmt.Fprintln(out, "5xb-start:", err)
		return 1
	}
	log, err := os.OpenFile(s.logFile, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		fmt.Fprintln(out, "5xb-start:", err)
		return 1
	}
	defer log.Close()
	cmd := exec.Command(s.self, "-supervise", "-config", s.config, "-dir", s.workDir)
	cmd.Stdout, cmd.Stderr = log, log
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		fmt.Fprintln(out, "5xb-start:", err)
		return 1
	}
	cmd.Process.Release()
	if quiet {
		return 0
	}
	if !s.waitAnswering(15 * time.Second) {
		return s.startFailed(out)
	}
	fmt.Fprintf(out, "5XB is running in the background at %s.\n", s.url())
	fmt.Fprintln(out, "It keeps running after you close this window, until you log out or restart the computer.")
	if rc, _ := rcFile(); !hasLine(rc) {
		fmt.Fprintln(out, "Run 5xb-start again after you log in, or run 5xb-start -at-login once to have each new Terminal window do it.")
	}
	fmt.Fprintf(out, "Its log is %s. Stop it with 5xb-start -stop.\n", s.logFile)
	return 0
}

// restartAgain decides whether the supervisor starts the switch again after
// it exited with code having run for ran. A stop through 5xb-start stays
// stopped. An announced maintenance restart exits with the configuration's
// restartExitCode, 0 by default, and always restarts; any other exit 0 is a
// clean stop. A crash restarts only after a run long enough to show the
// switch can start, so a bad license or configuration does not loop.
func restartAgain(code int, ran time.Duration, stopping bool, restartCode int) bool {
	switch {
	case stopping:
		return false
	case code == restartCode:
		return true
	case code == 0:
		return false
	default:
		return ran >= 10*time.Second
	}
}

// supervise runs the switch in the foreground of the background process,
// holding the PID file's lock for as long as it runs.
func supervise(s setup, signals <-chan os.Signal, logf func(string, ...any)) int {
	if err := os.MkdirAll(s.stateDir, 0o700); err != nil {
		logf("5xb-start: %v", err)
		return 1
	}
	f, err := s.openControl(os.O_CREATE | os.O_RDWR)
	if err != nil {
		logf("5xb-start: %v", err)
		return 1
	}
	defer f.Close()
	if syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		logf("5xb-start: another 5xb-start already runs this switch")
		return 0
	}
	defer os.Remove(s.pidFile)
	f.Truncate(0)
	fmt.Fprintf(f, "%d\n", os.Getpid())
	var stopping atomic.Bool
	for {
		cmd := exec.Command(s.switchBin, "-config", s.config, "-verbose=false")
		cmd.Dir, cmd.Stdout, cmd.Stderr = s.workDir, os.Stdout, os.Stderr
		began := time.Now()
		if err := cmd.Start(); err != nil {
			logf("5xb-start: %v", err)
			return 1
		}
		done := make(chan struct{})
		go func() {
			for {
				select {
				case sig := <-signals:
					stopping.Store(true)
					cmd.Process.Signal(sig)
				case <-done:
					return
				}
			}
		}()
		err := cmd.Wait()
		close(done)
		code := 0
		if exit, ok := err.(*exec.ExitError); ok {
			code = exit.ExitCode()
		} else if err != nil {
			code = 1
		}
		if !restartAgain(code, time.Since(began), stopping.Load(), s.restartCode) {
			return code
		}
		logf("5xb-start: the switch exited %d; starting it again", code)
		time.Sleep(time.Second)
	}
}

func stop(s setup, out io.Writer) int {
	if pid := s.supervisor(); pid > 0 {
		if err := syscall.Kill(pid, syscall.SIGTERM); err != nil {
			fmt.Fprintln(out, "5xb-start:", err)
			return 1
		}
		for deadline := time.Now().Add(time.Duration(s.drain+10) * time.Second); time.Now().Before(deadline); time.Sleep(250 * time.Millisecond) {
			if s.supervisor() == 0 {
				fmt.Fprintln(out, "5XB stopped.")
				return 0
			}
		}
		fmt.Fprintf(out, "5XB (process %d) is still stopping; active calls may be concluding.\n", pid)
		return 1
	}
	running := s.answering()
	if brew := s.brew(); brew != "" && running {
		if exec.Command(brew, "services", "stop", "number-five").Run() == nil && s.waitStopped() {
			fmt.Fprintln(out, "5XB stopped.")
			return 0
		}
	}
	if running {
		fmt.Fprintf(out, "The switch at %s was not started by 5xb-start. Stop it where it was started (Ctrl+C in its Terminal window).\n", s.url())
		return 1
	}
	fmt.Fprintln(out, "5XB is not running.")
	return 0
}

func (s setup) waitStopped() bool {
	for deadline := time.Now().Add(time.Duration(s.drain+10) * time.Second); time.Now().Before(deadline); time.Sleep(250 * time.Millisecond) {
		if !s.answering() {
			return true
		}
	}
	return false
}

func status(s setup, out io.Writer) int {
	running := s.answering()
	pid := s.supervisor()
	switch {
	case running && pid > 0:
		fmt.Fprintf(out, "5XB is running in the background at %s (process %d).\n", s.url(), pid)
	case running:
		fmt.Fprintf(out, "5XB is running at %s (as a Homebrew service or in a Terminal window).\n", s.url())
	case pid > 0:
		fmt.Fprintf(out, "5XB is starting or stopping in the background (process %d).\n", pid)
	default:
		fmt.Fprintln(out, "5XB is not running. Start it with 5xb-start.")
	}
	fmt.Fprintf(out, "Configuration: %s\nLog: %s\n", s.config, s.logFile)
	if rc, err := rcFile(); err == nil && hasLine(rc) {
		fmt.Fprintf(out, "Each new Terminal window starts it (line in %s).\n", rc)
	}
	if running {
		return 0
	}
	return 1
}

// rcFile is the startup file of the user's login shell that a new
// Terminal window reads.
func rcFile() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	switch filepath.Base(os.Getenv("SHELL")) {
	case "zsh":
		return filepath.Join(home, ".zshrc"), nil
	case "bash":
		if runtime.GOOS == "darwin" {
			return filepath.Join(home, ".bash_profile"), nil
		}
		return filepath.Join(home, ".bashrc"), nil
	}
	return filepath.Join(home, ".profile"), nil
}

// owned reports whether line is the one -at-login added: a command that
// ends with the marker, not a comment or text that merely mentions it.
func owned(line string) bool {
	line = strings.TrimRight(line, "\r\n")
	return strings.HasSuffix(line, " "+marker) && !strings.HasPrefix(strings.TrimSpace(line), "#")
}

func hasLine(rc string) bool {
	data, err := os.ReadFile(rc)
	if err != nil {
		return false
	}
	for _, line := range strings.SplitAfter(string(data), "\n") {
		if owned(line) {
			return true
		}
	}
	return false
}

func quote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// withoutLine returns text with the -at-login line removed.
func withoutLine(text string) string {
	var kept []string
	for _, line := range strings.SplitAfter(text, "\n") {
		if !owned(line) {
			kept = append(kept, line)
		}
	}
	return strings.Join(kept, "")
}

// atLogin adds (or replaces) or removes the one startup line. The file is
// rewritten in place, so a startup file that is a symbolic link keeps
// pointing where it did.
func atLogin(s setup, add bool, out io.Writer) int {
	rc, err := rcFile()
	if err != nil {
		fmt.Fprintln(out, "5xb-start:", err)
		return 1
	}
	data, err := os.ReadFile(rc)
	if err != nil && !os.IsNotExist(err) {
		fmt.Fprintln(out, "5xb-start:", err)
		return 1
	}
	text := withoutLine(string(data))
	if add {
		if text != "" && !strings.HasSuffix(text, "\n") {
			text += "\n"
		}
		dir := ""
		if !s.brewConfig {
			dir = " -dir " + quote(s.workDir)
		}
		text += fmt.Sprintf("%s -background -quiet -config %s%s %s\n", quote(s.self), quote(s.config), dir, marker)
	} else if text == string(data) {
		fmt.Fprintf(out, "%s has no 5xb-start line.\n", rc)
		return 0
	}
	if err := os.WriteFile(rc, []byte(text), 0o644); err != nil {
		fmt.Fprintln(out, "5xb-start:", err)
		return 1
	}
	if add {
		fmt.Fprintf(out, "Added one line to %s: each new Terminal window starts 5XB in the background if it is not already running.\nRemove it with 5xb-start -no-at-login.\n", rc)
	} else {
		fmt.Fprintf(out, "Removed the 5xb-start line from %s.\n", rc)
	}
	return 0
}

func run(args []string, out io.Writer) int {
	flags := flag.NewFlagSet("5xb-start", flag.ContinueOnError)
	flags.SetOutput(out)
	config := flags.String("config", "", "switch configuration (default: the Homebrew install's etc/5xb/5xb.json)")
	background := flags.Bool("background", false, "run in the background without trying a Homebrew service")
	quiet := flags.Bool("quiet", false, "print nothing and do not wait, for a shell startup file")
	doStatus := flags.Bool("status", false, "show whether the switch is running and how")
	doStop := flags.Bool("stop", false, "stop the switch")
	doRestart := flags.Bool("restart", false, "stop the switch, then start it (after an upgrade)")
	addLogin := flags.Bool("at-login", false, "add a line to your shell startup file that starts the switch in each new Terminal window")
	removeLogin := flags.Bool("no-at-login", false, "remove that line")
	doSupervise := flags.Bool("supervise", false, "internal: run the switch in this process")
	dir := flags.String("dir", "", "internal: the folder the switch runs in")
	usage := "usage: 5xb-start [-config FILE] [-background] [-quiet] | -status | -stop | -restart | -at-login | -no-at-login"
	if err := flags.Parse(args); err != nil || flags.NArg() != 0 {
		fmt.Fprintln(out, usage)
		return 2
	}
	actions := 0
	for _, b := range []bool{*doStatus, *doStop, *doRestart, *addLogin, *removeLogin, *doSupervise} {
		if b {
			actions++
		}
	}
	if actions > 1 {
		fmt.Fprintln(out, usage)
		return 2
	}
	exe, err := os.Executable()
	if err != nil {
		fmt.Fprintln(out, "5xb-start:", err)
		return 1
	}
	s, err := locateIn(*config, *dir, exe)
	if err != nil {
		fmt.Fprintln(out, "5xb-start:", err)
		return 1
	}
	switch {
	case *doSupervise:
		signals := make(chan os.Signal, 1)
		signal.Notify(signals, syscall.SIGTERM, syscall.SIGINT)
		return supervise(s, signals, func(format string, a ...any) { fmt.Fprintf(os.Stderr, format+"\n", a...) })
	case *doStatus:
		return status(s, out)
	case *doStop:
		return stop(s, out)
	case *doRestart:
		if code := stop(s, out); code != 0 {
			return code
		}
		return start(s, *background, *quiet, out)
	case *addLogin, *removeLogin:
		return atLogin(s, *addLogin, out)
	}
	return start(s, *background, *quiet, out)
}

func main() { os.Exit(run(os.Args[1:], os.Stdout)) }
