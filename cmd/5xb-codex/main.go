// 5xb-codex launches the qualified Codex host and its terminal together.
// It changes no project configuration, starts no switch and never picks a chat.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/alpenlogic/number-five/internal/assignment"
	"github.com/alpenlogic/number-five/internal/claudeadapter"
	"github.com/alpenlogic/number-five/internal/codexadapter"
	"github.com/alpenlogic/number-five/internal/codexruntime"

	"github.com/pelletier/go-toml/v2"
)

const qualifiedVersion = "codex-cli 0.167.1"

type binding struct {
	store  *assignment.Store
	a      assignment.Assignment
	server string
	args   []string
}

type lockedWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (w *lockedWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.w.Write(p)
}

// selectBinding reads assignment authority, never identity/credential files.
func selectBinding(root, project, ref string) (binding, error) {
	st, err := assignment.Open(root)
	if err != nil {
		return binding{}, err
	}
	m, err := st.Load()
	if err != nil {
		return binding{}, err
	}
	var found []assignment.Assignment
	for _, a := range m.Assignments {
		if a.State != assignment.Active || a.App != "codex" || (ref != "" && claudeadapter.Ref(a) != ref) {
			continue
		}
		if err := st.InScope(a.ID, project); errors.Is(err, assignment.ErrOutOfScope) {
			continue
		} else if err != nil {
			return binding{}, err
		}
		found = append(found, a)
	}
	if len(found) != 1 {
		return binding{}, errors.New("choose one active Codex assignment for this folder (5xb-vn-assign, or -assignment ID:GEN when several match)")
	}
	a := found[0]
	if a.SessionMode != "exclusive" {
		return binding{}, errors.New("this Codex version supports exclusive assignments only")
	}
	if err := st.Authorize(a.ID, a.Generation, a.VN, a.ServiceURL, a.App, a.Project); err != nil {
		return binding{}, err
	}
	var fragment *assignment.Fragment
	for i := range a.Fragments {
		f := &a.Fragments[i]
		if f.Kind == assignment.KindTOMLTable && f.State == assignment.FragmentApplied && f.Path == codexadapter.Config(a.Project) && len(f.Key) == 2 && f.Key[0] == "mcp_servers" {
			if fragment != nil {
				return binding{}, errors.New("the assignment has several MCP entries; recheck its setup")
			}
			fragment = f
		}
	}
	if fragment == nil {
		return binding{}, errors.New("the assignment has no installed MCP entry; run 5xb-vn-assign first")
	}
	f, err := os.Open(fragment.Path)
	if err != nil {
		return binding{}, errors.New("the project's MCP configuration cannot be read")
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, (1<<20)+1))
	var document map[string]any
	if err != nil || len(raw) > 1<<20 || toml.Unmarshal(raw, &document) != nil {
		return binding{}, errors.New("the project's MCP configuration is invalid or too large")
	}
	servers, _ := document["mcp_servers"].(map[string]any)
	actual, _ := servers[fragment.Key[1]].(map[string]any)
	var installed map[string]any
	if json.Unmarshal(fragment.Value, &installed) != nil || actual == nil {
		return binding{}, errors.New("the assignment's installed MCP entry is invalid")
	}
	// Preserve extra settings such as per-tool approvals. Refuse an edited
	// owned command or arguments, rather than silently replacing user edits.
	for _, key := range []string{"command", "args"} {
		if !reflect.DeepEqual(actual[key], installed[key]) {
			return binding{}, errors.New("the managed MCP command or arguments were edited; review the assignment before launching")
		}
	}
	args, ok := installed["args"].([]any)
	if !ok {
		return binding{}, errors.New("the installed MCP arguments are invalid")
	}
	b := binding{store: st, a: a, server: fragment.Key[1]}
	// The qualified CLI splits override paths on dots without interpreting
	// TOML-quoted key segments. Never configure a different server by accident.
	if strings.IndexFunc(b.server, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-')
	}) >= 0 || b.server == "" {
		return binding{}, errors.New("this Codex CLI requires an MCP server name with letters, digits, underscores or hyphens for launch overrides; assign with -server-name 5xb")
	}
	for _, arg := range args {
		s, ok := arg.(string)
		if !ok {
			return binding{}, errors.New("the installed MCP arguments are invalid")
		}
		b.args = append(b.args, s)
	}
	return b, nil
}

func (b binding) guard(project string) error {
	if err := b.store.Authorize(b.a.ID, b.a.Generation, b.a.VN, b.a.ServiceURL, b.a.App, b.a.Project); err != nil {
		return err
	}
	return b.store.InScope(b.a.ID, project)
}

func override(key string, value any) string {
	b, _ := json.Marshal(value) // These values are strings or string arrays: valid TOML too.
	return key + "=" + string(b)
}

// Block arguments which would redirect this launch's host, project or managed
// configuration. Other terminal options (model, sandbox, resume, prompt) pass
// through as ordinary argv, never shell code.
func terminalArgs(args []string) error {
	for _, a := range args {
		if a == "--" {
			break // Codex treats everything after this as literal prompt text.
		}
		switch a {
		case "agents", "exec", "e", "review", "login", "logout", "mcp", "plugin", "app-server", "remote-control", "app", "completion", "update", "doctor", "sandbox", "debug", "apply", "a", "queue", "archive", "delete", "migrate-rollouts", "migrate-nfs-db", "unarchive", "fork", "cloud", "exec-server", "features":
			return errors.New("this launcher supports the interactive terminal and resume; use codex directly for other subcommands")
		}
		for _, key := range []string{"--remote", "--cd", "--config", "--profile", "-C", "-c", "-p"} {
			if a == key || strings.HasPrefix(a, key+"=") || (len(key) == 2 && strings.HasPrefix(a, key) && len(a) > 2) {
				return errors.New("use the launcher's -project/-codex options; remote, project, profile and configuration overrides cannot be passed through")
			}
		}
	}
	return nil
}

func launch(args []string, in io.Reader, out, diagnostic io.Writer, runtimeMCP string) error {
	// The host and terminal can report simultaneously. Most callers use a
	// file, but diagnostic writers need not be concurrency-safe.
	diagnostic = &lockedWriter{w: diagnostic}
	fs := flag.NewFlagSet("5xb-codex", flag.ContinueOnError)
	fs.SetOutput(diagnostic)
	root := fs.String("root", "", "assignment directory (default ~/.5xb)")
	project := fs.String("project", ".", "assigned project or a folder inside it")
	ref := fs.String("assignment", "", "assignment ID:GEN, when several match")
	codex := fs.String("codex", "codex", "Codex 0.167.1 executable")
	fs.Usage = func() {
		fmt.Fprintln(diagnostic, "Usage: 5xb-codex [-project DIR] [-root DIR] [-codex PATH] [-assignment ID:GEN] [-- CODEX_ARGUMENTS]\nLaunches the qualified Codex terminal and its private host together. Requires an existing exclusive Codex number assignment.")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return err
	}
	if err := terminalArgs(fs.Args()); err != nil {
		return err
	}
	canonical, err := assignment.CanonicalProject(*project)
	if err != nil {
		return err
	}
	b, err := selectBinding(*root, canonical, *ref)
	if err != nil {
		return err
	}
	path, err := exec.LookPath(*codex)
	if err != nil {
		return errors.New("Codex was not found; install the supported Codex CLI first")
	}
	path, err = filepath.Abs(path)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	version, err := exec.CommandContext(ctx, path, "--version").Output()
	cancel()
	if err != nil || strings.TrimSpace(string(version)) != qualifiedVersion {
		return errors.New("this 5XB Codex integration is qualified for Codex 0.167.1 only; another version needs verification")
	}
	info, err := os.Stat(runtimeMCP)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0111 == 0 {
		return errors.New("5xb-mcp-codex is missing; install the matching 5XB tools or build the qualified Codex runtime")
	}
	// A short private directory also stays within Darwin's Unix socket limit.
	dir, err := os.MkdirTemp("/tmp", "5xb-codex-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	socket := filepath.Join(dir, "host.sock")
	key := "mcp_servers." + b.server
	configured := []string{"-c", override(key+".command", runtimeMCP), "-c", override(key+".args", append(append([]string{}, b.args...), "-codex-remote", socket))}
	env := append(os.Environ(), codexadapter.LaunchEnvironment+"="+claudeadapter.Ref(b.a))
	if err := b.guard(canonical); err != nil {
		return err
	}
	host := exec.Command(path, append(append([]string{}, configured...), "app-server", "--listen", "unix://"+socket)...)
	host.Dir, host.Env, host.Stdin, host.Stdout, host.Stderr = canonical, env, nil, io.Discard, diagnostic
	// Terminal interrupts belong to the TUI. A background host must not be
	// killed by Ctrl-C while the user is only stopping a model turn.
	host.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := host.Start(); err != nil {
		return errors.New("the private Codex host could not start")
	}
	hostDone := make(chan error, 1)
	go func() { hostDone <- host.Wait(); close(hostDone) }()
	defer func() {
		_ = host.Process.Signal(syscall.SIGTERM)
		select {
		case <-hostDone:
		case <-time.After(2 * time.Second):
			_ = host.Process.Kill()
			<-hostDone
		}
	}()
	signals := make(chan os.Signal, 4)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer signal.Stop(signals)
	deadline := time.NewTimer(10 * time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(25 * time.Millisecond)
	defer tick.Stop()
	var readySocket string
ready:
	for {
		select {
		case <-hostDone:
			return errors.New("the private Codex host exited before its terminal connected")
		case <-signals:
			return errors.New("Codex launch interrupted")
		case <-deadline.C:
			return errors.New("the private Codex host did not become ready in time")
		case <-tick.C:
			if path, err := codexruntime.ResolveSocket(socket); err == nil {
				readySocket = path
				break ready
			} else if !errors.Is(err, os.ErrNotExist) {
				return fmt.Errorf("the private Codex host endpoint is invalid: %w", err)
			}
		}
	}
	if err := b.guard(canonical); err != nil {
		return err
	}
	tuiArgs := append([]string{"--remote", "unix://" + readySocket, "-C", canonical}, configured...)
	tuiArgs = append(tuiArgs, fs.Args()...)
	tui := exec.Command(path, tuiArgs...)
	tui.Dir, tui.Env, tui.Stdin, tui.Stdout, tui.Stderr = canonical, env, in, out, diagnostic
	if err := tui.Start(); err != nil {
		return errors.New("the Codex terminal could not start")
	}
	tuiDone := make(chan error, 1)
	go func() { tuiDone <- tui.Wait() }()
	for {
		select {
		case err := <-tuiDone:
			return err
		case <-hostDone:
			_ = tui.Process.Kill()
			<-tuiDone
			return errors.New("the private Codex host stopped")
		case sig := <-signals:
			if sig == os.Interrupt {
				continue // The terminal receives and handles the same Ctrl-C.
			}
			_ = tui.Process.Signal(sig)
			select {
			case <-tuiDone:
			case <-time.After(2 * time.Second):
				_ = tui.Process.Kill()
				<-tuiDone
			}
			return errors.New("Codex launch stopped")
		}
	}
}

func main() {
	// Keep the stable link directory, e.g. Homebrew's bin, rather than a
	// versioned target which an upgrade can remove.
	self, err := exec.LookPath(os.Args[0])
	if err == nil {
		self, err = filepath.Abs(self)
	}
	if err == nil {
		err = launch(os.Args[1:], os.Stdin, os.Stdout, os.Stderr, filepath.Join(filepath.Dir(self), "5xb-mcp-codex"))
	}
	if err != nil && !errors.Is(err, flag.ErrHelp) {
		fmt.Fprintln(os.Stderr, "5xb-codex:", err)
		var exit *exec.ExitError
		if errors.As(err, &exit) && exit.ExitCode() > 0 {
			os.Exit(exit.ExitCode())
		}
		os.Exit(1)
	}
}
