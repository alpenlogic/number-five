package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alpenlogic/number-five/internal/calls"
	"github.com/alpenlogic/number-five/internal/onboarding"
	"github.com/alpenlogic/number-five/internal/transport/rest"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// The holder's trust list pre-approves answering a trusted caller, or a
// trusted inviter's bridge invitation. Any other answer needs untrusted, and
// a trust list that cannot be read trusts nobody. Refusals reach no switch.
func TestAnswerIsPreApprovedOnlyForTrustedCallers(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	store, err := calls.New(calls.Config{Directory: t.TempDir(), MaxMessageBytes: 4096})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	const friend, stranger, me, guest = "d7q2m9x4d1f8a:00000000-0000-4000-8000-000000000001", "d7q2m9x4d1f8a:00000000-0000-4000-8000-000000000002", "d7q2m9x4d1f8a:00000000-0000-4000-8000-000000000003", "d7q2m9x4d1f8a:00000000-0000-4000-8000-000000000004"
	credentials := map[string]string{friend: "trust-friend", stranger: "trust-stranger", me: "trust-me", guest: "trust-guest"}
	handler := (&rest.Server{Store: store, Credentials: credentials, MaxBody: 16384, MaxWait: time.Second}).Handler()
	answers := 0
	client := &http.Client{Transport: testTransport(func(r *http.Request) (*http.Response, error) {
		if strings.HasSuffix(r.URL.Path, "/answer") {
			answers++
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w.Result(), nil
	})}
	var trustErr error
	trust := Trust(func() (map[string]bool, map[string]string, error) {
		return map[string]bool{friend: true}, map[string]string{friend: "Friend"}, trustErr
	})
	sessions := map[string]*mcp.ClientSession{}
	for vn := range credentials {
		dir := t.TempDir()
		e, err := onboarding.Open(onboarding.Config{StateDir: dir, SwitchURL: "http://127.0.0.1:8087", Client: client})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { e.Close() })
		identity, _ := json.Marshal(map[string]string{"vn": vn, "credential": credentials[vn]})
		if err := os.WriteFile(filepath.Join(dir, "identity.json"), identity, 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "processed-cursors.json"), []byte(`{"inboxAfter":0,"calls":{}}`), 0600); err != nil {
			t.Fatal(err)
		}
		ct, st := mcp.NewInMemoryTransports()
		ss, err := NewTrusted(e, trust).Connect(ctx, st, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { ss.Close() })
		cs, err := mcp.NewClient(&mcp.Implementation{Name: "trust-test", Version: "1"}, nil).Connect(ctx, ct, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { cs.Close() })
		sessions[vn] = cs
	}
	call := func(vn, tool string, args map[string]any) (map[string]any, string) {
		t.Helper()
		result, err := sessions[vn].CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: args})
		if err != nil {
			t.Fatalf("%s: %v", tool, err)
		}
		if result.IsError {
			text := ""
			for _, c := range result.Content {
				if tc, ok := c.(*mcp.TextContent); ok {
					text += tc.Text
				}
			}
			return nil, text
		}
		var out map[string]any
		data, _ := json.Marshal(result.StructuredContent)
		json.Unmarshal(data, &out)
		return out, ""
	}
	dial := func(from, to string) string {
		t.Helper()
		out, refused := call(from, "vphone_dial", map[string]any{"destinationVN": to})
		if refused != "" {
			t.Fatalf("dial: %s", refused)
		}
		return out["callId"].(string)
	}

	// A trusted caller is answered at once, whatever its runId.
	trusted := dial(friend, me)
	if _, refused := call(me, "vphone_answer", map[string]any{"callId": trusted}); refused != "" {
		t.Fatalf("trusted caller refused: %s", refused)
	}

	// A bridge invitation is judged by its inviter: here a trusted one.
	invite, refused := call(friend, "vphone_invite", map[string]any{"callId": trusted, "destinationVN": guest})
	if refused != "" {
		t.Fatalf("invite: %s", refused)
	}
	if _, refused := call(guest, "vphone_answer", map[string]any{"callId": trusted, "invitationId": invite["invitationId"]}); refused != "" {
		t.Fatalf("trusted inviter's bridge refused: %s", refused)
	}
	call(friend, "vphone_hangup", map[string]any{"callId": trusted})
	call(me, "vphone_hangup", map[string]any{"callId": trusted})
	call(guest, "vphone_hangup", map[string]any{"callId": trusted})

	// An untrusted caller needs untrusted, and the refusal says how.
	before := answers
	untrusted := dial(stranger, me)
	if _, refused := call(me, "vphone_answer", map[string]any{"callId": untrusted}); !strings.Contains(refused, stranger+" is not on your trust list") || !strings.Contains(refused, "untrusted true") {
		t.Fatalf("untrusted caller not refused with guidance: %q", refused)
	}
	if answers != before {
		t.Fatal("a refused answer reached the switch")
	}
	if _, refused := call(me, "vphone_answer", map[string]any{"callId": untrusted, "untrusted": true}); refused != "" {
		t.Fatalf("explicit untrusted answer refused: %s", refused)
	}
	call(stranger, "vphone_hangup", map[string]any{"callId": untrusted})

	// An unreadable trust list trusts nobody, not even a listed caller.
	trustErr = errors.New("trust list unreadable")
	unreadable := dial(friend, me)
	if _, refused := call(me, "vphone_answer", map[string]any{"callId": unreadable}); !strings.Contains(refused, "trust list cannot be read") || !strings.Contains(refused, "untrusted true") {
		t.Fatalf("answer allowed with an unreadable trust list: %q", refused)
	}
}
