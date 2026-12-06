package mcpserver

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/alpenlogic/number-five/internal/onboarding"
	vphoneskill "github.com/alpenlogic/number-five/skills/vphone"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type testTransport func(*http.Request) (*http.Response, error)

func (f testTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestSDKLifecycleOnboardingAndCanonicalResources(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	const secret = "never-return-this-test-credential"
	enrolls := 0
	httpClient := &http.Client{Transport: testTransport(func(r *http.Request) (*http.Response, error) {
		w := httptest.NewRecorder()
		switch r.URL.Path {
		case "/healthz":
		case "/service":
			io.WriteString(w, `{"protocolVersion":3,"switchId":"d7q2m9x4d1f8a","authentication":"bearer","selfRegistration":true,"contactInbox":true}`)
		case "/numbers":
			enrolls++
			json.NewEncoder(w).Encode(map[string]string{"vn": "d7q2m9x4d1f8a:00000000-0000-4000-8000-000000000088", "credential": secret})
		case "/invitations":
			if r.Header.Get("Authorization") != "Bearer "+secret {
				t.Error("authentication missing")
			}
			io.WriteString(w, "[]")
		default:
			t.Errorf("MCP must not call %s", r.URL.Path)
		}
		return w.Result(), nil
	})}
	e, err := onboarding.Open(onboarding.Config{StateDir: t.TempDir(), SwitchURL: "http://127.0.0.1:8087", Client: httpClient})
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	// The account holder provisions the number; the MCP server only resumes it.
	if _, err := e.Enroll(ctx, "account-credential-held-by-the-holder", ""); err != nil {
		t.Fatal(err)
	}
	s := New(e)
	ct, st := mcp.NewInMemoryTransports()
	ss, err := s.Connect(ctx, st, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ss.Close()
	client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "1"}, nil)
	session, err := client.Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	tools, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("tools: %v", err)
	}
	var names []string
	for _, tool := range tools.Tools {
		names = append(names, tool.Name)
	}
	slices.Sort(names)
	want := []string{"switch_service", "vphone_ack", "vphone_answer", "vphone_decline", "vphone_dial", "vphone_disconnect", "vphone_hangup", "vphone_inbox", "vphone_invitations", "vphone_invite", "vphone_listen", "vphone_note", "vphone_resume", "vphone_say", "vphone_status", "vphone_withdraw"}
	if !slices.Equal(names, want) {
		t.Fatalf("tools = %v; want %v", names, want)
	}
	resources, err := session.ListResources(ctx, nil)
	if err != nil || len(resources.Resources) < 6 {
		t.Fatalf("resources: %v", err)
	}
	for _, r := range resources.Resources {
		contents, err := session.ReadResource(ctx, &mcp.ReadResourceParams{URI: r.URI})
		if err != nil {
			t.Fatal(err)
		}
		canonical, err := vphoneskill.Files.ReadFile(strings.TrimPrefix(r.URI, "vphone:///"))
		if err != nil || contents.Contents[0].Text != string(canonical) {
			t.Fatalf("resource drift: %s", r.URI)
		}
	}
	if result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "vphone_enroll", Arguments: map[string]any{}}); err == nil && !result.IsError {
		t.Fatal("the consumer-facing MCP server can still enroll numbers")
	}
	for _, name := range []string{"switch_service", "vphone_resume", "vphone_resume"} {
		result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: map[string]any{}})
		if err != nil || result.IsError {
			t.Fatalf("%s: %v, %+v", name, err, result)
		}
		b, _ := json.Marshal(result)
		if strings.Contains(string(b), secret) || strings.Contains(string(b), "Bearer ") {
			t.Fatal("credential leaked to MCP")
		}
	}
	if enrolls != 1 {
		t.Fatalf("enrollments=%d", enrolls)
	}
}
