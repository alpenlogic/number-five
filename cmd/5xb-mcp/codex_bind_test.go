package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alpenlogic/number-five/internal/assignment"
	"github.com/alpenlogic/number-five/internal/codexruntime"
	"github.com/alpenlogic/number-five/internal/vnbind"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	threadA = "0f8c2b4e-1d3a-4c5b-9e7f-112233445566"
	threadB = "7a6b5c4d-3e2f-4a1b-8c9d-aabbccddeeff"
)

func hostMeta(thread string) mcp.Meta {
	return mcp.Meta{"threadId": thread, "sessionId": "tree", "x-codex-turn-metadata": map[string]any{
		"thread_id": thread, "session_id": "tree", "turn_id": "t1", "codex_version": "0.167.1"}}
}

// bindServer serves stand-in tools through bindTools; resume fails while
// *resumeFails is set.
func bindServer(t *testing.T, resumeFails *bool) (*mcp.ClientSession, *codexruntime.Binder) {
	t.Helper()
	root := filepath.Join(t.TempDir(), "state")
	project, _ := assignment.CanonicalProject(t.TempDir())
	st, _ := assignment.Open(root)
	a, err := st.Begin(assignment.Request{VN: vn, ServiceURL: "http://127.0.0.1:9", App: "codex", Project: project, Label: "dev", SessionMode: "exclusive", Ring: "waiter"})
	if err != nil {
		t.Fatal(err)
	}
	st.Apply(a.ID, a.Generation)
	st.Activate(a.ID, a.Generation)
	os.MkdirAll(a.StateDir, 0o700)
	b, err := vnbind.Open(root, a.ID, a.Generation)
	if err != nil {
		t.Fatal(err)
	}
	binder := codexruntime.NewBinder(b, project)
	s := mcp.NewServer(&mcp.Implementation{Name: "t", Version: "1"}, nil)
	mcp.AddTool(s, &mcp.Tool{Name: "vphone_resume"}, func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, struct{}, error) {
		if *resumeFails {
			return nil, struct{}{}, errors.New("switch unreachable")
		}
		return nil, struct{}{}, nil
	})
	mcp.AddTool(s, &mcp.Tool{Name: "vphone_note"}, func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, struct{}, error) {
		return nil, struct{}{}, nil
	})
	bindTools(s, binder)
	serverT, clientT := mcp.NewInMemoryTransports()
	ctx := context.Background()
	go s.Run(ctx, serverT)
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "c", Version: "1"}, nil).Connect(ctx, clientT, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cs.Close() })
	return cs, binder
}

func call(t *testing.T, cs *mcp.ClientSession, tool string, meta mcp.Meta) (bool, string) {
	t.Helper()
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: tool, Arguments: map[string]any{}, Meta: meta})
	if err != nil {
		t.Fatal(err)
	}
	text := ""
	if len(res.Content) > 0 {
		text = res.Content[0].(*mcp.TextContent).Text
	}
	return !res.IsError, text
}

func TestBindToolsArmsOnlyAfterASuccessfulResume(t *testing.T) {
	fails := true
	cs, binder := bindServer(t, &fails)
	if ok, text := call(t, cs, "vphone_note", hostMeta(threadA)); ok || !strings.Contains(text, "vphone_resume first") {
		t.Fatalf("tool before binding: %v %q", ok, text)
	}
	if ok, _ := call(t, cs, "vphone_note", nil); ok {
		t.Fatal("a request without host metadata was admitted")
	}
	if ok, _ := call(t, cs, "vphone_resume", hostMeta(threadA)); ok {
		t.Fatal("failing resume reported success")
	}
	if binder.BoundThread() != "" {
		t.Fatal("a failed resume armed delivery")
	}
	fails = false
	if ok, text := call(t, cs, "vphone_resume", hostMeta(threadA)); !ok {
		t.Fatalf("resume: %q", text)
	}
	if binder.BoundThread() != threadA {
		t.Fatal("a successful resume did not arm delivery")
	}
	if ok, _ := call(t, cs, "vphone_note", hostMeta(threadA)); !ok {
		t.Fatal("the bound thread was refused")
	}
	if ok, text := call(t, cs, "vphone_note", hostMeta(threadB)); ok || !strings.Contains(text, "different Codex thread") {
		t.Fatalf("another thread: %v %q", ok, text)
	}
}
