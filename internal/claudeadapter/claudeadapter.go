// Package claudeadapter plans the Claude Code configuration that ties one
// project's chats to an assigned number: a local-scope MCP server entry and
// project-local SessionStart/SessionEnd hooks. Every fragment names the
// assignment ID, so its content identifies 5XB as its writer. It plans
// only; internal/assignment applies and removes the fragments.
package claudeadapter

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/alpenlogic/number-five/internal/assignment"
)

// Binaries are the absolute paths of the installed 5XB commands.
type Binaries struct {
	MCP  string
	Hook string
}

// Options are the holder's choices for one assignment.
type Options struct {
	Home       string // the user's home, holding ~/.claude.json
	ServerName string // MCP server name; "5xb" unless the user chose another
	Bin        Binaries
	// Transport is the ring transport the waiter and channel use: poll,
	// stream or auto. Empty leaves it unset, which polls.
	Transport string
}

// ValidTransport reports whether t is a -ring-transport value; empty is unset.
func ValidTransport(t string) bool {
	return t == "" || t == "poll" || t == "stream" || t == "auto"
}

// ClaudeJSON is the user configuration file holding local-scope MCP servers.
func ClaudeJSON(home string) string { return filepath.Join(home, ".claude.json") }

// SettingsLocal is the project's uncommitted Claude Code settings file.
func SettingsLocal(project string) string {
	return filepath.Join(project, ".claude", "settings.local.json")
}

// quote makes a POSIX shell word, since hook commands run through a shell.
// Quote makes s one shell word, quoting anything beyond a conservative set.
func Quote(s string) string {
	if s != "" && strings.IndexFunc(s, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("/._-:,", r))
	}) < 0 {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// Command names a 5XB command by its path in bin, or bare for PATH.
func Command(bin, name string) string {
	if bin == "" {
		return name
	}
	return Quote(filepath.Join(bin, name))
}

// ReleaseCommand frees exactly a's number under root.
func ReleaseCommand(bin, root string, a assignment.Assignment) string {
	return Command(bin, "5xb-vn-release") + " -root " + Quote(root) + " -label " + Quote(a.Label) + " -number " + Quote(a.VN)
}

// UnassignCommand undoes exactly a under root. It names the number alone:
// unassign matches a label or a number, so adding the label could widen it.
func UnassignCommand(bin, root string, a assignment.Assignment) string {
	return Command(bin, "5xb-vn-unassign") + " -root " + Quote(root) + " -number " + Quote(a.VN)
}

// Ref names an assignment generation, the form every command takes.
func Ref(a assignment.Assignment) string {
	return a.ID + ":" + strconv.FormatUint(a.Generation, 10)
}

// ParseRef splits "<id>:<generation>".
func ParseRef(ref string) (string, uint64, error) {
	id, gen, ok := strings.Cut(ref, ":")
	n, err := strconv.ParseUint(gen, 10, 64)
	if !ok || id == "" || err != nil || n == 0 {
		return "", 0, fmt.Errorf("assignment must be <id>:<generation>, not %q", ref)
	}
	return id, n, nil
}

// Plan returns the fragments for assignment a, which must be a Claude Code
// assignment that has just been begun.
func Plan(root string, a assignment.Assignment, o Options) ([]assignment.Fragment, error) {
	if a.App != "claude" {
		return nil, fmt.Errorf("the Claude Code adapter cannot set up a %s assignment", a.App)
	}
	for _, p := range []string{o.Home, o.Bin.MCP, o.Bin.Hook, root} {
		if !filepath.IsAbs(p) {
			return nil, fmt.Errorf("%q must be an absolute path", p)
		}
	}
	name := o.ServerName
	if name == "" {
		name = "5xb"
	}
	args := []string{"-state-dir", a.StateDir, "-switch-url", a.ServiceURL, "-assignment-root", root, "-assignment", Ref(a)}
	// Trust is read live from the assignment store, never from these args.
	if !ValidTransport(o.Transport) {
		return nil, fmt.Errorf("ring transport %q must be poll, stream or auto", o.Transport)
	}
	if a.Ring == "channel" {
		args = append(args, "-channel")
		if o.Transport != "" {
			args = append(args, "-ring-transport", o.Transport)
		}
	}
	server, err := json.Marshal(map[string]any{"type": "stdio", "command": o.Bin.MCP, "args": args, "env": map[string]string{}})
	if err != nil {
		return nil, err
	}
	hook := func(event string) (json.RawMessage, error) {
		words := []string{Quote(o.Bin.Hook), "claude", event, "-root", Quote(root), "-assignment", Ref(a)}
		if o.Transport != "" && event != "end" {
			words = append(words, "-ring-transport", o.Transport)
		}
		cmd := strings.Join(words, " ")
		return json.Marshal(map[string]any{"hooks": []map[string]any{{"type": "command", "command": cmd}}})
	}
	start, err := hook("start")
	if err != nil {
		return nil, err
	}
	end, err := hook("end")
	if err != nil {
		return nil, err
	}
	stop, err := hook("stop")
	if err != nil {
		return nil, err
	}
	prompt, err := hook("prompt")
	if err != nil {
		return nil, err
	}
	return []assignment.Fragment{
		{Kind: assignment.KindJSONMember, Path: ClaudeJSON(o.Home), Key: []string{"projects", a.Project, "mcpServers", name}, Value: server},
		{Kind: assignment.KindJSONElement, Path: SettingsLocal(a.Project), Key: []string{"hooks", "SessionStart"}, Value: start},
		{Kind: assignment.KindJSONElement, Path: SettingsLocal(a.Project), Key: []string{"hooks", "SessionEnd"}, Value: end},
		{Kind: assignment.KindJSONElement, Path: SettingsLocal(a.Project), Key: []string{"hooks", "Stop"}, Value: stop},
		{Kind: assignment.KindJSONElement, Path: SettingsLocal(a.Project), Key: []string{"hooks", "UserPromptSubmit"}, Value: prompt},
	}, nil
}
