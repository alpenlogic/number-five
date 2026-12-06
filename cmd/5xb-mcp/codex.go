package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/alpenlogic/number-five/internal/claudeadapter"
	"github.com/alpenlogic/number-five/internal/codexruntime"
	"github.com/alpenlogic/number-five/internal/mcpserver"
	"github.com/alpenlogic/number-five/internal/onboarding"
	"github.com/alpenlogic/number-five/internal/vnbind"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// runCodex serves an assigned Codex number through the experimental runtime
// (§11): tools only for the one thread that bound with vphone_resume, and
// rings queued into that thread through the host at socket.
func runCodex(ctx context.Context, state, clientState, backend, public, root, ref, socket string) error {
	if !filepath.IsAbs(socket) {
		return errors.New("-codex-remote must be an absolute socket path")
	}
	id, gen, err := claudeadapter.ParseRef(ref)
	if err != nil {
		return err
	}
	b, err := vnbind.Open(root, id, gen)
	if err != nil {
		return err
	}
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	e, err := onboarding.Open(onboarding.Config{StateDir: state, ClientStateDir: clientState, SwitchURL: backend, PublicURL: public})
	if err != nil {
		return err
	}
	defer e.Close()
	host, err := codexruntime.StartupHost()
	if err != nil {
		return err
	}
	binder := codexruntime.NewBinder(b, cwd)
	defer binder.Close()
	report := func(line string) { fmt.Fprintln(os.Stderr, "5xb-mcp:", line) }
	trust, err := assignedTrust(root, ref)
	if err != nil {
		return err
	}
	queue := &codexruntime.Queue{Socket: socket, Thread: binder.BoundThread, Submit: host.Submit, Guard: binder.RingGuard, Report: report,
		Trusted: func(vn string) (bool, error) {
			set, _, err := trust()
			return set[vn], err
		}}
	ringer := mcpserver.NewRinger(&mcp.StdioTransport{})
	ringer.Guard = binder.RingGuard
	ringer.Transport = mcpserver.RingAuto
	ringer.Report = report
	ringer.Deliver = queue.Deliver
	ringer.Trust = trust
	go mcpserver.RunRinger(ctx, e, ringer, nil)
	s := mcpserver.NewChannel(e, ringer)
	bindTools(s, binder)
	return s.Run(ctx, ringer)
}

// bindTools admits each tool call through binder, from the host's request
// metadata, and arms delivery once the binding tool succeeds.
func bindTools(s *mcp.Server, binder *codexruntime.Binder) {
	s.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			if method != "tools/call" {
				return next(ctx, method, req)
			}
			p, ok := req.GetParams().(*mcp.CallToolParamsRaw)
			if !ok {
				return refusal(errors.New("unexpected request")), nil
			}
			if err := binder.Admit(p.Name, p.GetMeta()); err != nil {
				return refusal(err), nil
			}
			res, err := next(ctx, method, req)
			if r, ok := res.(*mcp.CallToolResult); ok && err == nil && !r.IsError && p.Name == codexruntime.BindTool {
				binder.MarkResumed()
			}
			return res, err
		}
	})
}

func refusal(err error) *mcp.CallToolResult {
	return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: "5XB: this chat cannot use the number now: " + err.Error()}}}
}
