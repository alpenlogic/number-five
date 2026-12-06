package assignment

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestCodexApplyingIntentDoesNotOwnIdenticalUserContent(t *testing.T) {
	s, project := setup(t)
	f := mcpFragment(project)
	user := map[string]any{"mcpServers": map[string]any{"5xb": json.RawMessage(f.Value)}, "unrelated": true}
	before, _ := json.Marshal(user)
	if err := os.WriteFile(f.Path, before, 0600); err != nil {
		t.Fatal(err)
	}
	a, err := s.Begin(request(vnA, project, f))
	if err != nil {
		t.Fatal(err)
	}
	// Apply commits an applying intent before it checks the target. This is a
	// crash at that point: no project write happened, and the entry is the user's.
	m, err := s.Load()
	if err != nil {
		t.Fatal(err)
	}
	m.find(a.ID).Fragments[0].State = FragmentApplying
	if err = s.save(m); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Recover(); err != nil {
		t.Fatal(err)
	}
	after, err := os.ReadFile(f.Path)
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]json.RawMessage
	if json.Unmarshal(after, &got) != nil {
		t.Fatal("invalid config after recovery")
	}
	var servers map[string]json.RawMessage
	if json.Unmarshal(got["mcpServers"], &servers) != nil {
		t.Fatal("missing user MCP table")
	}
	if _, ok := servers["5xb"]; !ok {
		t.Fatal("recovery deleted pre-existing identical user content that was never installed")
	}
}

func TestCodexRejectCredentialBearingServiceBeforePersisting(t *testing.T) {
	s, project := setup(t)
	r := request(vnA, project)
	r.ServiceURL = "https://person:PRIVATE-CREDENTIAL-CANARY@example.invalid/path?token=PRIVATE-TOKEN-CANARY"
	if _, err := s.Begin(r); err == nil {
		t.Fatal("accepted credential-bearing non-origin service URL")
	}
	if _, err := os.Stat(filepath.Join(s.root, manifestFile)); !os.IsNotExist(err) {
		t.Fatal("invalid service origin was persisted")
	}
}

func TestCodexManifestRejectsTrailingDocument(t *testing.T) {
	s, project := setup(t)
	assign(t, s, request(vnA, project))
	p := filepath.Join(s.root, manifestFile)
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(p, append(b, []byte("\n{}\n")...), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Load(); err == nil {
		t.Fatal("accepted trailing document after authoritative manifest")
	}
}

func TestCodexStateRootSymlinkDoesNotChangeTargetPermissions(t *testing.T) {
	_, project := setup(t)
	target := t.TempDir()
	if err := os.Chmod(target, 0755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "assignment-root")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	s, err := Open(link)
	if err != nil {
		return
	}
	_, _ = s.Begin(request(vnA, project))
	st, err := os.Stat(target)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0755 {
		t.Fatal("failed Begin changed permissions through a state-root symlink")
	}
}

func TestCodexSiblingHooksRestoreInitiallyAbsentContainers(t *testing.T) {
	s, project := setup(t)
	path := filepath.Join(project, ".claude", "settings.local.json")
	os.MkdirAll(filepath.Dir(path), 0700)
	os.WriteFile(path, []byte(`{"permissions":{}}`), 0600)
	start := hookFragment(project)
	end := Fragment{Kind: KindJSONElement, Path: path, Key: []string{"hooks", "SessionEnd"}, Value: json.RawMessage(`{"hooks":[{"type":"command","command":"end"}]}`)}
	a := assign(t, s, request(vnA, project, start, end))
	if _, err := s.Unassign(a.ID); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]json.RawMessage
	json.Unmarshal(raw, &got)
	if _, ok := got["hooks"]; ok {
		t.Fatalf("left a container that assignment created: %s", raw)
	}
}
