package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/alpenlogic/number-five/internal/assignment"
	"github.com/alpenlogic/number-five/internal/claudeadapter"
	"github.com/alpenlogic/number-five/internal/onboarding"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// The default assigned setup (waiter, no channel) gets the holder's names in
// tool results from startup, without channel capability or a ringer.
func TestPlainAssignedServerNamesToolResults(t *testing.T) {
	const peer = "d7q2m9x4d1f8a:00000000-0000-4000-8000-0000000000aa"
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	home, _ := filepath.EvalSymlinks(t.TempDir())
	root := filepath.Join(home, ".5xb")
	number := filepath.Join(root, "dev")
	os.MkdirAll(number, 0700)
	os.Chmod(root, 0700)
	os.WriteFile(filepath.Join(number, "identity.json"), []byte(`{"vn":"`+vn+`","credential":"names-private"}`), 0600)
	os.WriteFile(filepath.Join(number, "service.json"), []byte(`{"serviceURL":"http://127.0.0.1:9"}`), 0600)
	os.WriteFile(filepath.Join(number, "processed-cursors.json"), []byte(`{"inboxAfter":0,"calls":{}}`), 0600)
	project, _ := assignment.CanonicalProject(t.TempDir())
	st, _ := assignment.Open(root)
	a, err := st.Begin(assignment.Request{VN: vn, ServiceURL: "http://127.0.0.1:9", App: "claude", Project: project, Label: "dev",
		SessionMode: "exclusive", Ring: "waiter", StateDir: number})
	if err != nil {
		t.Fatal(err)
	}
	st.Apply(a.ID, a.Generation)
	if err := st.Activate(a.ID, a.Generation); err != nil {
		t.Fatal(err)
	}
	if err := st.AddTrust(a.ID, peer, "Reviewer"); err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		w := httptest.NewRecorder()
		if r.URL.Path == "/inbox" {
			io.WriteString(w, `{"messages":[{"sequence":1,"type":"CONTACT_MESSAGE","sourceVN":"`+peer+`","destinationVN":"`+vn+`","message":"hi"}]}`)
		} else {
			w.WriteHeader(http.StatusNotFound)
		}
		return w.Result(), nil
	})}
	inbox := func(ref string) (map[string]any, *mcp.InitializeResult) {
		t.Helper()
		e, err := onboarding.Open(onboarding.Config{StateDir: number, SwitchURL: "http://127.0.0.1:9", Client: client})
		if err != nil {
			t.Fatal(err)
		}
		defer e.Close()
		s, err := plainServer(e, root, ref)
		if err != nil {
			t.Fatal(err)
		}
		ct, sst := mcp.NewInMemoryTransports()
		ss, err := s.Connect(ctx, sst, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer ss.Close()
		cs, err := mcp.NewClient(&mcp.Implementation{Name: "names", Version: "1"}, nil).Connect(ctx, ct, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer cs.Close()
		result, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "vphone_inbox", Arguments: map[string]any{}})
		if err != nil || result.IsError {
			t.Fatalf("inbox: %v %+v", err, result)
		}
		var out map[string]any
		data, _ := json.Marshal(result.StructuredContent)
		json.Unmarshal(data, &out)
		return out, cs.InitializeResult()
	}
	out, init := inbox(claudeadapter.Ref(a))
	if names, _ := out["names"].(map[string]any); names[peer] != "Reviewer" {
		t.Fatalf("assigned plain server: want the holder's name for %s, got %v", peer, out)
	}
	if init.Capabilities.Experimental != nil {
		t.Fatalf("plain mode must not offer the channel: %+v", init.Capabilities.Experimental)
	}
	if out, _ := inbox(""); out["names"] != nil {
		t.Fatalf("an unassigned server's results carry no names: %v", out)
	}
}
