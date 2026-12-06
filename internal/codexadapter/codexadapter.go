// Package codexadapter plans project-local Codex assignment configuration.
// It does not infer a thread from a session-tree ID. Until host caller
// attribution is proven, its MCP server refuses tools and hooks report the
// capability gap without registering, taking a lease, or starting a waiter.
package codexadapter

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/alpenlogic/number-five/internal/assignment"
	"github.com/alpenlogic/number-five/internal/claudeadapter"

	"github.com/pelletier/go-toml/v2"
)

type Options struct {
	ServerName string
	Bin        claudeadapter.Binaries
}

// LaunchEnvironment requests runtime instructions, never number authority.
// Exact chat binding still comes only from the qualified MCP host metadata.
const LaunchEnvironment = "NUMBER_FIVE_CODEX_ASSIGNMENT"

func Config(project string) string { return filepath.Join(project, ".codex", "config.toml") }
func Hooks(project string) string  { return filepath.Join(project, ".codex", "hooks.json") }

// CapabilityText is deliberately distinct from successful installation:
// configuration is supported; exclusive chat attribution and wake are not.
const CapabilityText = "Codex assignment configuration is installed, but exact-chat MCP caller attribution is unverified. " +
	"Codex session_id may be shared by forks or subagents, so it does not identify this chat. " +
	"This integration offers no 5XB tools, does not register a chat or take the number's lease, and starts no listener. " +
	"Automatic active-turn delivery and idle wake are not implemented by this adapter. " +
	"Do not bypass these guards or pick another thread."

func Plan(root string, a assignment.Assignment, o Options) ([]assignment.Fragment, error) {
	if a.App != "codex" || a.SessionMode != "exclusive" || a.Ring != "waiter" {
		return nil, errors.New("Codex setup supports exclusive mode only, with ring=waiter reserved; chat attribution and wake remain unavailable")
	}
	for _, p := range []string{root, o.Bin.MCP, o.Bin.Hook} {
		if !filepath.IsAbs(p) {
			return nil, fmt.Errorf("%q must be an absolute path", p)
		}
	}
	// Avoid introducing a second hook representation into the same layer.
	// Existing JSON hook entries are preserved by the fragment engine.
	if raw, err := os.ReadFile(Config(a.Project)); err == nil {
		var config map[string]any
		if err := toml.Unmarshal(raw, &config); err != nil {
			return nil, errors.New("project configuration is not valid TOML")
		}
		if _, exists := config["hooks"]; exists {
			return nil, errors.New("this project uses inline TOML hooks; choose one hook representation before assigning (nothing was added)")
		}
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	name := o.ServerName
	if name == "" {
		name = "5xb"
	}
	server, err := json.Marshal(map[string]any{"command": o.Bin.MCP, "args": []string{
		"-state-dir", a.StateDir, "-switch-url", a.ServiceURL, "-assignment-root", root, "-assignment", claudeadapter.Ref(a),
	}})
	if err != nil {
		return nil, err
	}
	hook := func(event string) json.RawMessage {
		cmd := strings.Join([]string{claudeadapter.Quote(o.Bin.Hook), "codex", event, "-root", claudeadapter.Quote(root), "-assignment", claudeadapter.Ref(a)}, " ")
		b, _ := json.Marshal(map[string]any{"hooks": []map[string]any{{"type": "command", "command": cmd, "timeout": 3}}})
		return b
	}
	return []assignment.Fragment{
		{Kind: assignment.KindTOMLTable, Path: Config(a.Project), Key: []string{"mcp_servers", name}, Value: server},
		{Kind: assignment.KindJSONElement, Path: Hooks(a.Project), Key: []string{"hooks", "SessionStart"}, Value: hook("start")},
		{Kind: assignment.KindJSONElement, Path: Hooks(a.Project), Key: []string{"hooks", "UserPromptSubmit"}, Value: hook("prompt")},
		{Kind: assignment.KindJSONElement, Path: Hooks(a.Project), Key: []string{"hooks", "SessionEnd"}, Value: hook("end")},
	}, nil
}

// Check reads only the assignment authority and canonical project scope.
// It never opens endpoint identity, cursor, registration, or lease files.
func Check(root, ref, cwd string) (assignment.Assignment, error) {
	id, gen, err := claudeadapter.ParseRef(ref)
	if err != nil {
		return assignment.Assignment{}, err
	}
	st, err := assignment.Open(root)
	if err != nil {
		return assignment.Assignment{}, err
	}
	a, err := st.Get(id)
	if err != nil {
		return a, err
	}
	if a.App != "codex" {
		return a, errors.New("the assignment belongs to another app")
	}
	if err := st.Authorize(id, gen, a.VN, a.ServiceURL, a.App, a.Project); err != nil {
		return a, err
	}
	if err := st.InScope(id, cwd); err != nil {
		return a, err
	}
	return a, nil
}
