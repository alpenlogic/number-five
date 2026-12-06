// Package mcpserver supplies onboarding and portable instructions over MCP.
// Its call tools are a thin layer over the REST contract, which stays the
// common path every entity can use directly.
package mcpserver

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io/fs"
	"path"

	"github.com/alpenlogic/number-five/internal/onboarding"
	vphoneskill "github.com/alpenlogic/number-five/skills/vphone"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const Version = "0.1.0"

func New(endpoint *onboarding.Endpoint) *mcp.Server { return newServer(endpoint, nil, nil) }

// NewTrusted is New for an assigned number: tool results carry the holder's
// names, and vphone_answer checks callers against the holder's trust list,
// both read at each call. It adds no channel and starts nothing.
func NewTrusted(endpoint *onboarding.Endpoint, trust Trust) *mcp.Server {
	return newServer(endpoint, nil, trust)
}

// Trust reads the holder's trusted set and names by VN as they stand now
// (§11 Names and trust).
type Trust func() (trusted map[string]bool, names map[string]string, err error)

// Names reads the holder's names by VN as they stand now (§11 Names and trust).
type Names func() (map[string]string, error)

// names is the names half of t, or nil without a trust list.
func (t Trust) names() Names {
	if t == nil {
		return nil
	}
	return func() (map[string]string, error) {
		_, n, err := t()
		return n, err
	}
}

// trusts reports whether vn is on the trust list now. No list trusts
// nobody; a list that cannot be read trusts nobody and returns its error.
func (t Trust) trusts(vn string) (bool, error) {
	if t == nil {
		return false, nil
	}
	set, _, err := t()
	return err == nil && set[vn], err
}

// pick is the named subset of vns for a tool result, or nil when there is no
// provider or it cannot be read. A name is a convenience; the VN is always given.
func (n Names) pick(vns ...string) map[string]string {
	if n == nil {
		return nil
	}
	names, err := n()
	if err != nil {
		return nil
	}
	var out map[string]string
	for _, vn := range vns {
		if name := names[vn]; name != "" {
			if out == nil {
				out = map[string]string{}
			}
			out[vn] = name
		}
	}
	return out
}

// newServer adds the channel capability when ringer is non-nil.
func newServer(endpoint *onboarding.Endpoint, ringer *Ringer, trust Trust) *mcp.Server {
	instructions := "Development 5XB onboarding and calls. Each server process owns one private endpoint state directory. Read the vPhone resources. Your number is provisioned by its account holder, who writes its credentials into this directory; resume it with vphone_resume. This server cannot enroll numbers or see account details. Place and handle calls and notes with the vphone_* tools or directly through REST (curl); both use the same API. Context and cursors belong to the entity: vphone_ack only after acting. Credentials stay in private files, never tool results. No runtime activation, production privacy, OAuth, TLS hosting or federation is provided."
	opts := &mcp.ServerOptions{Instructions: instructions, Capabilities: &mcp.ServerCapabilities{}}
	switch {
	case ringer != nil && ringer.Deliver != nil:
		// The earlier handshake also keeps a Codex host's connection private
		// to this chat (§11, private-process path).
		opts.Instructions += codexInstructions
		opts.SupportedProtocolVersions = channelProtocolVersions()
	case ringer != nil:
		opts.Instructions += channelInstructions
		opts.Capabilities.Experimental = map[string]any{channelCapability: map[string]any{}}
		opts.SupportedProtocolVersions = channelProtocolVersions()
	}
	s := mcp.NewServer(&mcp.Implementation{Name: "5xb-onboarding", Version: Version}, opts)
	mcp.AddTool(s, &mcp.Tool{Name: "switch_service", Description: "Check 5XB health and compatible service capabilities. Does not dial or start a listener.", Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}}, func(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, onboarding.Capabilities, error) {
		v, err := endpoint.Discover(ctx)
		return nil, v, err
	})
	additive := false
	mcp.AddTool(s, &mcp.Tool{Name: "vphone_resume", Description: "Authenticate this endpoint's saved VN, preserve processed cursors, and refresh private curl configuration. Never allocates a number or starts a listener.", Annotations: &mcp.ToolAnnotations{DestructiveHint: &additive, IdempotentHint: true}}, func(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, onboarding.Ready, error) {
		v, err := endpoint.Resume(ctx)
		return nil, v, err
	})
	addCallTools(s, endpoint, ringer, trust)
	addPrompts(s)
	_ = fs.WalkDir(vphoneskill.Files, ".", func(name string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		data, err := vphoneskill.Files.ReadFile(name)
		if err != nil {
			return err
		}
		mime := "text/markdown"
		if path.Ext(name) == ".py" {
			mime = "text/x-python"
		}
		uri := "vphone:///" + name
		s.AddResource(&mcp.Resource{URI: uri, Name: name, MIMEType: mime, Description: fmt.Sprintf("Canonical portable vPhone material; SHA-256 %x", sha256.Sum256(data))}, func(context.Context, *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
			return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{URI: uri, MIMEType: mime, Text: string(data)}}}, nil
		})
		return nil
	})
	return s
}

// who shows vn as "Name (VN)" when the holder named it, else the VN alone.
func (n Names) who(vn string) string {
	if name := n.pick(vn)[vn]; name != "" {
		return name + " (" + vn + ")"
	}
	return vn
}
