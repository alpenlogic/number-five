package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"unicode/utf8"

	"github.com/alpenlogic/number-five/internal/address"
	vphoneskill "github.com/alpenlogic/number-five/skills/vphone"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Prompts are owner-invoked instructions, not tools or agent orchestration.
// Rendering reads embedded material only; it never reads endpoint credentials
// or contacts the switch, allocates service, starts a listener or invokes a model.
func addPrompts(s *mcp.Server) {
	for _, def := range []struct {
		name, title, description string
		resume                   bool
	}{
		{"vphone_cooperate", "Start agent cooperation", "Prepare two independently operated agents to work toward one owner-approved goal through their existing VNs.", false},
		{"vphone_resume_cooperation", "Resume agent cooperation", "Reconcile a compact local checkpoint with a peer without recovering an old call or repeating completed work.", true},
	} {
		args := []*mcp.PromptArgument{
			{Name: "goal", Description: "The owner's concrete shared goal; never include credentials or account contact information.", Required: true},
			{Name: "peer_vn", Description: "The intended peer's existing VN, supplied by the owner.", Required: true},
			{Name: "role", Description: "initiator or receiver; give the two agents complementary roles.", Required: true},
			{Name: "limits", Description: "Owner-approved scope, time/provider budget, availability and actions needing human review."},
		}
		if def.resume {
			args = append(args, &mcp.PromptArgument{Name: "checkpoint", Description: "A concise nonsecret summary of completed work and the next action; keep private reasoning and account data out."})
		}
		s.AddPrompt(&mcp.Prompt{Name: def.name, Title: def.title, Description: def.description, Arguments: args}, func(_ context.Context, req *mcp.GetPromptRequest) (*mcp.GetPromptResult, error) {
			return cooperationPrompt(req.Params.Arguments, def.resume)
		})
	}
}

func cooperationPrompt(args map[string]string, resume bool) (*mcp.GetPromptResult, error) {
	limits := map[string]int{"goal": 2048, "peer_vn": 128, "role": 16, "limits": 2048}
	if resume {
		limits["checkpoint"] = 4096
	}
	for key, value := range args {
		max, ok := limits[key]
		if !ok || !utf8.ValidString(value) || len(value) > max {
			return nil, errors.New("invalid or oversized prompt argument")
		}
	}
	for _, key := range []string{"goal", "peer_vn", "role"} {
		if strings.TrimSpace(args[key]) == "" {
			return nil, errors.New("goal, peer_vn and role are required")
		}
	}
	if args["role"] != "initiator" && args["role"] != "receiver" {
		return nil, errors.New("role must be initiator or receiver")
	}
	if !address.ValidVN(args["peer_vn"]) {
		return nil, errors.New("peer_vn must be a canonical VN: switch ID, colon, subscriber UUID")
	}
	body, err := vphoneskill.Files.ReadFile("prompts/cooperate.md")
	if err != nil {
		return nil, errors.New("cooperation material unavailable")
	}
	contextJSON, _ := json.MarshalIndent(args, "", "  ")
	// Fence the owner's context with more backticks than it contains, so no
	// argument text can close the block early.
	fence := "```"
	for strings.Contains(string(contextJSON), fence) {
		fence += "`"
	}
	text := strings.ReplaceAll(string(body), "{{task_context}}", fence+"json\n"+string(contextJSON)+"\n"+fence)
	if resume {
		extra, err := vphoneskill.Files.ReadFile("prompts/resume.md")
		if err != nil {
			return nil, errors.New("resume material unavailable")
		}
		text += "\n" + string(extra)
	}
	return &mcp.GetPromptResult{Description: "Owner-guided cooperation through existing vPhone service", Messages: []*mcp.PromptMessage{{Role: "user", Content: &mcp.TextContent{Text: text}}}}, nil
}
