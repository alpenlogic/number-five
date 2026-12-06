package assignment

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

const (
	vnA     = "d7q2m9x4d1f8a:00000000-0000-4000-8000-000000000001"
	vnB     = "d7q2m9x4d1f8a:00000000-0000-4000-8000-000000000002"
	service = "http://127.0.0.1:8087"
)

func setup(t *testing.T) (*Store, string) {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "5xb"))
	if err != nil {
		t.Fatal(err)
	}
	project, err := CanonicalProject(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return s, project
}

func mcpFragment(project string) Fragment {
	return Fragment{Kind: KindJSONMember, Path: filepath.Join(project, ".mcp-test.json"), Key: []string{"mcpServers", "5xb"},
		Value: json.RawMessage(`{"command":"5xb-mcp","args":["-state-dir","/x"]}`)}
}

func hookFragment(project string) Fragment {
	return Fragment{Kind: KindJSONElement, Path: filepath.Join(project, ".claude", "settings.local.json"), Key: []string{"hooks", "SessionStart"},
		Value: json.RawMessage(`{"hooks":[{"type":"command","command":"5xb-vn-hook claude start"}]}`)}
}

func request(vn, project string, plan ...Fragment) Request {
	return Request{VN: vn, ServiceURL: service, App: "claude", Project: project, Label: "dev", SessionMode: "exclusive", Ring: "waiter", Plan: plan}
}

func assign(t *testing.T, s *Store, r Request) Assignment {
	t.Helper()
	a, err := s.Begin(r)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Apply(a.ID, a.Generation); err != nil {
		t.Fatal(err)
	}
	if err := s.Activate(a.ID, a.Generation); err != nil {
		t.Fatal(err)
	}
	return a
}

func TestAssignAuthorizesOnlyOnceActiveAndUnassignRevokesFirst(t *testing.T) {
	s, project := setup(t)
	a, err := s.Begin(request(vnA, project, mcpFragment(project), hookFragment(project)))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Authorize(a.ID, a.Generation, vnA, service, "claude", project); !errors.Is(err, ErrRevoked) {
		t.Fatalf("pending authorized: %v", err)
	}
	if err := s.Apply(a.ID, a.Generation); err != nil {
		t.Fatal(err)
	}
	if err := s.Authorize(a.ID, a.Generation, vnA, service, "claude", project); !errors.Is(err, ErrRevoked) {
		t.Fatal("applied but not activated must not authorize")
	}
	if err := s.Activate(a.ID, a.Generation); err != nil {
		t.Fatal(err)
	}
	if err := s.Authorize(a.ID, a.Generation, vnA, service, "claude", project); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		gen                    uint64
		vn, svc, app, proj, id string
		want                   error
	}{
		{a.Generation + 1, vnA, service, "claude", project, a.ID, ErrGeneration},
		{a.Generation, vnB, service, "claude", project, a.ID, ErrMismatch},
		{a.Generation, vnA, "http://other:1", "claude", project, a.ID, ErrMismatch},
		{a.Generation, vnA, service, "codex", project, a.ID, ErrMismatch},
		{a.Generation, vnA, service, "claude", "/elsewhere", a.ID, ErrMismatch},
		{a.Generation, vnA, service, "claude", project, "missing", ErrNotFound},
	} {
		if err := s.Authorize(c.id, c.gen, c.vn, c.svc, c.app, c.proj); !errors.Is(err, c.want) {
			t.Errorf("Authorize(%+v) = %v, want %v", c, err, c.want)
		}
	}
	if _, err := s.Begin(request(vnA, project)); err == nil || !strings.Contains(err.Error(), "already assigned") {
		t.Fatalf("second assignment of the same VN: %v", err)
	}
	out, err := s.Unassign(a.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != 2 || out[0].Result != FragmentRemoved || out[1].Result != FragmentRemoved {
		t.Fatalf("outcomes %+v", out)
	}
	if err := s.Authorize(a.ID, a.Generation, vnA, service, "claude", project); !errors.Is(err, ErrRevoked) {
		t.Fatalf("authorized after unassign: %v", err)
	}
	m, _ := s.Load()
	if got := m.find(a.ID); got.State != Removed || got.Generation != a.Generation+1 {
		t.Fatalf("record %+v", got)
	}
	// The number is free again.
	assign(t, s, request(vnA, project))
}

func TestFragmentsPreserveUserContentOrderAndEdits(t *testing.T) {
	s, project := setup(t)
	settings := filepath.Join(project, ".claude", "settings.local.json")
	os.MkdirAll(filepath.Dir(settings), 0700)
	user := `{"permissions":{"allow":["Bash(ls)"]},"hooks":{"SessionStart":[{"hooks":[{"type":"command","command":"echo mine"}]}]},"model":"x"}`
	if err := os.WriteFile(settings, []byte(user), 0644); err != nil {
		t.Fatal(err)
	}
	a := assign(t, s, request(vnA, project, hookFragment(project), mcpFragment(project)))
	b, _ := os.ReadFile(settings)
	if !strings.Contains(string(b), "echo mine") || !strings.Contains(string(b), "5xb-vn-hook") {
		t.Fatalf("hook not appended beside the user's:\n%s", b)
	}
	if i, j := strings.Index(string(b), "permissions"), strings.Index(string(b), "model"); i < 0 || j < i {
		t.Fatal("key order not preserved")
	}
	if st, _ := os.Stat(settings); st.Mode().Perm() != 0644 {
		t.Fatal("file mode changed")
	}
	// The user edits the MCP entry 5XB installed; removal must leave it.
	mcp := filepath.Join(project, ".mcp-test.json")
	edited := `{"mcpServers":{"5xb":{"command":"5xb-mcp","args":["-state-dir","/x","-channel"]}},"other":1}`
	os.WriteFile(mcp, []byte(edited), 0600)
	out, err := s.Unassign(a.ID)
	if err != nil {
		t.Fatal(err)
	}
	results := map[string]string{}
	for _, o := range out {
		results[o.Fragment.Kind] = o.Result
	}
	if results[KindJSONElement] != FragmentRemoved || results[KindJSONMember] != FragmentEdited {
		t.Fatalf("results %v", results)
	}
	b, _ = os.ReadFile(settings)
	if strings.Contains(string(b), "5xb-vn-hook") || !strings.Contains(string(b), "echo mine") || !strings.Contains(string(b), "Bash(ls)") {
		t.Fatalf("removal touched user content or missed ours:\n%s", b)
	}
	b, _ = os.ReadFile(mcp)
	if !strings.Contains(string(b), "-channel") || !strings.Contains(string(b), `"other"`) {
		t.Fatalf("edited fragment was removed:\n%s", b)
	}
}

func TestCollisionStopsAndRollsBack(t *testing.T) {
	s, project := setup(t)
	mcp := filepath.Join(project, ".mcp-test.json")
	os.WriteFile(mcp, []byte(`{"mcpServers":{"5xb":{"command":"someone-elses"}}}`), 0600)
	a, err := s.Begin(request(vnA, project, hookFragment(project), mcpFragment(project)))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Apply(a.ID, a.Generation); !errors.Is(err, ErrCollision) {
		t.Fatalf("collision not reported: %v", err)
	}
	if err := s.Activate(a.ID, a.Generation); err == nil {
		t.Fatal("activated with an unapplied fragment")
	}
	if _, err := s.Begin(request(vnB, project)); !errors.Is(err, ErrRecoveryNeeded) {
		t.Fatalf("new change before recovery: %v", err)
	}
	plan, _ := s.RecoveryPlan()
	if len(plan) != 1 || plan[0].ID != a.ID {
		t.Fatalf("recovery plan %+v", plan)
	}
	if _, err := s.Recover(); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(mcp)
	if !strings.Contains(string(b), "someone-elses") {
		t.Fatal("rollback touched the colliding entry")
	}
	b, _ = os.ReadFile(filepath.Join(project, ".claude", "settings.local.json"))
	if strings.Contains(string(b), "5xb-vn-hook") {
		t.Fatal("rollback left the applied hook")
	}
	if plan, _ := s.RecoveryPlan(); len(plan) != 0 {
		t.Fatal("recovery not finished")
	}
}

func TestInterruptedWritesRecover(t *testing.T) {
	s, project := setup(t)
	a, err := s.Begin(request(vnA, project, mcpFragment(project), hookFragment(project)))
	if err != nil {
		t.Fatal(err)
	}
	// Simulate a crash after the first fragment's file write but before the
	// manifest recorded it as applied.
	m, _ := s.Load()
	rec := m.find(a.ID)
	if _, _, err := applyFragment(rec.Fragments[0]); err != nil {
		t.Fatal(err)
	}
	rec.Fragments[0].State = FragmentApplying
	s.save(m)
	// Readers keep refusing it, and list sees it as needing recovery.
	if err := s.Authorize(a.ID, a.Generation, vnA, service, "claude", project); err == nil {
		t.Fatal("interrupted pending assignment authorized")
	}
	out, err := s.Recover()
	if err != nil {
		t.Fatal(err)
	}
	// Ownership of an interrupted write is unknown: it is left and reported.
	if len(out) != 1 || out[0].Result != FragmentUncertain {
		t.Fatalf("outcomes %+v", out)
	}
	b, _ := os.ReadFile(filepath.Join(project, ".mcp-test.json"))
	if !strings.Contains(string(b), "5xb-mcp") {
		t.Fatal("recovery deleted content it cannot prove it wrote")
	}
	os.Remove(filepath.Join(project, ".mcp-test.json"))
	// An interrupted unassign (revoked, fragments still present) finishes.
	a = assign(t, s, request(vnA, project, mcpFragment(project)))
	m, _ = s.Load()
	s.revoke(&m, m.find(a.ID))
	if err := s.Authorize(a.ID, a.Generation, vnA, service, "claude", project); !errors.Is(err, ErrRevoked) {
		t.Fatal("revoking assignment authorized")
	}
	if _, err := s.Recover(); err != nil {
		t.Fatal(err)
	}
	b, _ = os.ReadFile(filepath.Join(project, ".mcp-test.json"))
	if strings.Contains(string(b), "5xb-mcp") {
		t.Fatal("interrupted unassign not finished")
	}
}

func TestInScopeNestedProjectsAndSymlinks(t *testing.T) {
	s, project := setup(t)
	nested := filepath.Join(project, "sub", "inner")
	deep := filepath.Join(project, "sub", "other")
	os.MkdirAll(nested, 0700)
	os.MkdirAll(deep, 0700)
	outer := assign(t, s, request(vnA, project))
	r := request(vnB, nested)
	r.Label = "inner"
	inner := assign(t, s, r)
	for _, c := range []struct {
		id, cwd string
		want    error
	}{
		{outer.ID, project, nil},
		{outer.ID, deep, nil},
		{outer.ID, nested, ErrOutOfScope},
		{inner.ID, nested, nil},
		{inner.ID, deep, ErrOutOfScope},
		{outer.ID, t.TempDir(), ErrOutOfScope},
	} {
		if err := s.InScope(c.id, c.cwd); !errors.Is(err, c.want) {
			t.Errorf("InScope(%s) = %v, want %v", c.cwd, err, c.want)
		}
	}
	// A symlink into the project counts as inside; one out of it does not.
	link := filepath.Join(t.TempDir(), "link")
	os.Symlink(deep, link)
	if err := s.InScope(outer.ID, link); err != nil {
		t.Fatalf("symlink into project: %v", err)
	}
	escape := filepath.Join(project, "escape")
	os.Symlink(t.TempDir(), escape)
	if err := s.InScope(outer.ID, escape); !errors.Is(err, ErrOutOfScope) {
		t.Fatalf("symlink out of project: %v", err)
	}
}

func TestReadersLeaveNoTraceAndManifestIsPrivate(t *testing.T) {
	s, project := setup(t)
	if _, err := s.Load(); err != nil {
		t.Fatal(err)
	}
	s.Authorize("x", 1, vnA, service, "claude", project)
	if _, err := os.Stat(s.root); !os.IsNotExist(err) {
		t.Fatal("a read-only call created the directory")
	}
	assign(t, s, request(vnA, project))
	st, _ := os.Stat(s.root)
	mf, _ := os.Stat(filepath.Join(s.root, manifestFile))
	if st.Mode().Perm() != 0700 || mf.Mode().Perm() != 0600 {
		t.Fatalf("modes %v %v", st.Mode().Perm(), mf.Mode().Perm())
	}
	b, _ := os.ReadFile(filepath.Join(s.root, manifestFile))
	if strings.Contains(string(b), "credential") {
		t.Fatal("manifest mentions credentials")
	}
	if dir, _ := s.NumberDir(vnA); dir != filepath.Join(s.root, "numbers", "d7q2m9x4d1f8a", "00000000-0000-4000-8000-000000000001") {
		t.Fatalf("number dir %s", dir)
	}
}

func TestConcurrentAssignOfOneNumberAdmitsOne(t *testing.T) {
	s, project := setup(t)
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for i := range 8 {
		wg.Go(func() {
			r := request(vnA, project)
			r.Label = "dev" + string(rune('a'+i))
			_, err := s.Begin(r)
			errs <- err
		})
	}
	wg.Wait()
	close(errs)
	ok := 0
	for err := range errs {
		if err == nil {
			ok++
		}
	}
	if ok != 1 {
		t.Fatalf("%d concurrent assignments of one VN succeeded", ok)
	}
}

func TestValidation(t *testing.T) {
	s, project := setup(t)
	bad := []func(*Request){
		func(r *Request) { r.VN = "001-0001" },
		func(r *Request) { r.App = "copilot" },
		func(r *Request) { r.SessionMode = "both" },
		func(r *Request) { r.Ring = "pager" },
		func(r *Request) { r.Label = "has space" },
		func(r *Request) { r.ServiceURL = "ftp://x" },
		func(r *Request) { r.Project = project + "/../" + filepath.Base(project) },
		func(r *Request) {
			r.Plan = []Fragment{{Kind: "toml", Path: "/x", Key: []string{"a"}, Value: json.RawMessage(`1`)}}
		},
		func(r *Request) {
			r.Plan = []Fragment{{Kind: KindJSONMember, Path: "rel", Key: []string{"a"}, Value: json.RawMessage(`1`)}}
		},
		func(r *Request) {
			r.Plan = []Fragment{{Kind: KindJSONMember, Path: "/x", Key: []string{"a"}, Value: json.RawMessage(`{`)}}
		},
	}
	for i, mutate := range bad {
		r := request(vnA, project)
		mutate(&r)
		if _, err := s.Begin(r); err == nil {
			t.Errorf("case %d accepted", i)
		}
	}
}

func TestRecoveryNeverDeletesAnIdenticalUserEntry(t *testing.T) {
	s, project := setup(t)
	mcp := filepath.Join(project, ".mcp-test.json")
	user := `{"mcpServers":{"5xb":{"command":"5xb-mcp","args":["-state-dir","/x"]}}}`
	os.WriteFile(mcp, []byte(user), 0600)
	a, err := s.Begin(request(vnA, project, mcpFragment(project)))
	if err != nil {
		t.Fatal(err)
	}
	// The identical pre-existing entry is a collision before any intent.
	if err := s.Apply(a.ID, a.Generation); !errors.Is(err, ErrCollision) {
		t.Fatalf("identical user entry not refused: %v", err)
	}
	m, _ := s.Load()
	if st := m.find(a.ID).Fragments[0].State; st != FragmentPlanned {
		t.Fatalf("collision recorded intent: %s", st)
	}
	// Even a crash right after recording intent must not delete it.
	m.find(a.ID).Fragments[0].State = FragmentApplying
	s.save(m)
	out, err := s.Recover()
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != 1 || out[0].Result != FragmentUncertain {
		t.Fatalf("outcomes %+v", out)
	}
	if b, _ := os.ReadFile(mcp); !strings.Contains(string(b), "5xb-mcp") {
		t.Fatal("recovery deleted the user's identical entry")
	}
}

func TestWriteCommittedBeforeSyncFailureStaysUncertain(t *testing.T) {
	s, project := setup(t)
	a, err := s.Begin(request(vnA, project, mcpFragment(project)))
	if err != nil {
		t.Fatal(err)
	}
	failed := false
	syncDir = func(d *os.File) error {
		if !failed && strings.HasSuffix(d.Name(), filepath.Base(project)) {
			failed = true
			return errors.New("injected directory sync failure")
		}
		return d.Sync()
	}
	defer func() { syncDir = func(d *os.File) error { return d.Sync() } }()
	if err := s.Apply(a.ID, a.Generation); err == nil || !failed {
		t.Fatalf("sync failure not reported: %v", err)
	}
	m, _ := s.Load()
	if st := m.find(a.ID).Fragments[0].State; st != FragmentApplying {
		t.Fatalf("a possibly committed write was recorded as %s", st)
	}
	if err := s.Activate(a.ID, a.Generation); err == nil {
		t.Fatal("activated after an uncertain write")
	}
}

func TestServiceOriginIsCanonicalAndSecretFree(t *testing.T) {
	for raw, want := range map[string]string{
		"HTTPS://Switch.Example.com/": "https://switch.example.com",
		"https://example.com:8443":    "https://example.com:8443",
		"http://127.0.0.1:8087":       "http://127.0.0.1:8087",
		"http://localhost:8087/":      "http://localhost:8087",
		"http://[::1]:8087":           "http://[::1]:8087",
	} {
		if got, err := ServiceOrigin(raw); err != nil || got != want {
			t.Errorf("ServiceOrigin(%q) = %q, %v; want %q", raw, got, err, want)
		}
	}
	for _, raw := range []string{
		"https://person:PRIVATE-CANARY@example.com",
		"https://example.com/path",
		"https://example.com/?token=PRIVATE-CANARY",
		"https://example.com/#frag",
		"http://192.168.1.10:8087",
		"ftp://example.com",
		"example.com",
	} {
		if _, err := ServiceOrigin(raw); err == nil {
			t.Errorf("ServiceOrigin(%q) accepted", raw)
		}
	}
	s, project := setup(t)
	r := request(vnA, project)
	r.ServiceURL = "https://person:PRIVATE-CANARY@example.com/p?token=PRIVATE-CANARY"
	if _, err := s.Begin(r); err == nil {
		t.Fatal("credential-bearing URL accepted")
	}
	if _, err := os.Stat(filepath.Join(s.root, manifestFile)); !os.IsNotExist(err) {
		t.Fatal("rejected request created a manifest")
	}
	r.ServiceURL = "HTTP://LOCALHOST:8087/"
	a := assign(t, s, r)
	if a.ServiceURL != "http://localhost:8087" {
		t.Fatalf("recorded %q", a.ServiceURL)
	}
	if err := s.Authorize(a.ID, a.Generation, vnA, "http://localhost:8087/", "claude", project); err != nil {
		t.Fatalf("equivalent origin refused: %v", err)
	}
}

func TestLoadRejectsUnsafeOrInconsistentManifests(t *testing.T) {
	s, project := setup(t)
	a := assign(t, s, request(vnA, project))
	path := filepath.Join(s.root, manifestFile)
	good, _ := os.ReadFile(path)
	os.Chmod(path, 0644)
	if _, err := s.Load(); err == nil {
		t.Fatal("group/world-readable manifest trusted")
	}
	os.Chmod(path, 0600)
	var m Manifest
	json.Unmarshal(good, &m)
	for name, mutate := range map[string]func(*Manifest){
		"duplicate id": func(m *Manifest) { m.Assignments = append(m.Assignments, m.Assignments[0]) },
		"two live one VN": func(m *Manifest) {
			b := m.Assignments[0]
			b.ID = "00000000-0000-4000-8000-0000000000ff"
			m.Assignments = append(m.Assignments, b)
		},
		"zero generation":    func(m *Manifest) { m.Assignments[0].Generation = 0 },
		"unknown state":      func(m *Manifest) { m.Assignments[0].State = "paused" },
		"non-origin service": func(m *Manifest) { m.Assignments[0].ServiceURL = "https://u:p@example.com" },
		"relative project":   func(m *Manifest) { m.Assignments[0].Project = "proj" },
	} {
		c := m
		c.Assignments = append([]Assignment(nil), m.Assignments...)
		mutate(&c)
		b, _ := json.Marshal(c)
		os.WriteFile(path, b, 0600)
		if _, err := s.Load(); err == nil {
			t.Errorf("%s: manifest accepted", name)
		}
		if err := s.Authorize(a.ID, a.Generation, vnA, service, "claude", project); err == nil {
			t.Errorf("%s: authorized from an invalid manifest", name)
		}
	}
	os.WriteFile(path, []byte(`{"version":1,"assignments":[],"extra":true}`), 0600)
	if _, err := s.Load(); err == nil {
		t.Error("unknown field accepted")
	}
}

func TestDuplicateKeysAreRefusedBeforeEditing(t *testing.T) {
	s, project := setup(t)
	settings := filepath.Join(project, ".claude", "settings.local.json")
	os.MkdirAll(filepath.Dir(settings), 0700)
	dup := `{"hooks":{"SessionStart":[]},"hooks":{"Stop":[]}}`
	os.WriteFile(settings, []byte(dup), 0600)
	a, err := s.Begin(request(vnA, project, hookFragment(project)))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Apply(a.ID, a.Generation); err == nil || !strings.Contains(err.Error(), "duplicate") {
		t.Fatalf("duplicate keys not refused: %v", err)
	}
	if b, _ := os.ReadFile(settings); string(b) != dup {
		t.Fatal("file changed despite duplicate keys")
	}
}

func TestLoadRequiresExactlyOneDocument(t *testing.T) {
	s, project := setup(t)
	assign(t, s, request(vnA, project))
	path := filepath.Join(s.root, manifestFile)
	b, _ := os.ReadFile(path)
	os.WriteFile(path, append(b, []byte(`{"version":1,"assignments":[]}`)...), 0600)
	if _, err := s.Load(); err == nil {
		t.Fatal("trailing second JSON document accepted")
	}
}

func TestSymlinkedRootIsRefusedBeforeAnyChange(t *testing.T) {
	_, project := setup(t)
	target := t.TempDir()
	os.Chmod(target, 0755)
	link := filepath.Join(t.TempDir(), "5xb")
	os.Symlink(target, link)
	s, _ := Open(link)
	if _, err := s.Begin(request(vnA, project)); err == nil {
		t.Fatal("symlinked root accepted")
	}
	if st, _ := os.Stat(target); st.Mode().Perm() != 0755 {
		t.Fatalf("symlink target mode changed to %v", st.Mode().Perm())
	}
	entries, _ := os.ReadDir(target)
	if len(entries) != 0 {
		t.Fatal("wrote into the symlink target")
	}
}

func TestRemovalPrunesOnlyContainersItCreated(t *testing.T) {
	s, project := setup(t)
	settings := filepath.Join(project, ".claude", "settings.local.json")
	os.MkdirAll(filepath.Dir(settings), 0700)
	// The user already has an empty SessionStart list; hooks.SessionStop is new.
	user := `{"hooks":{"SessionStart":[]}}`
	os.WriteFile(settings, []byte(user), 0600)
	stop := Fragment{Kind: KindJSONElement, Path: settings, Key: []string{"hooks", "SessionStop"}, Value: json.RawMessage(`{"x":1}`)}
	a := assign(t, s, request(vnA, project, hookFragment(project), stop, mcpFragment(project)))
	m, _ := s.Load()
	got := map[string]int{}
	for _, f := range m.find(a.ID).Fragments {
		got[strings.Join(f.Key, ".")] = f.Created
	}
	if got["hooks.SessionStart"] != 0 || got["hooks.SessionStop"] != 1 || got["mcpServers.5xb"] != 2 {
		t.Fatalf("created counts %v", got)
	}
	if _, err := s.Unassign(a.ID); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(settings); strings.Join(strings.Fields(string(b)), "") != `{"hooks":{"SessionStart":[]}}` {
		t.Fatalf("settings not returned to the user's shape:\n%s", b)
	}
	// The MCP file did not exist before, so it is removed, not left as {}.
	if b, err := os.ReadFile(filepath.Join(project, ".mcp-test.json")); !os.IsNotExist(err) {
		t.Fatalf("file 5XB created was not removed:\n%s", b)
	}
}

// A file and folder the assignment created are removed when nothing else is
// left in them; a file the user added content to, or a folder with other
// files, stays.
func TestRemovalDeletesOnlyEmptyFilesAndFoldersItCreated(t *testing.T) {
	s, project := setup(t)
	dir := filepath.Join(project, ".claude")
	settings := filepath.Join(dir, "settings.local.json")
	stop := Fragment{Kind: KindJSONElement, Path: settings, Key: []string{"hooks", "SessionStop"}, Value: json.RawMessage(`{"x":1}`)}
	a := assign(t, s, request(vnA, project, hookFragment(project), stop))
	m, _ := s.Load()
	fs := m.find(a.ID).Fragments
	if !fs[0].CreatedFile || !fs[0].CreatedDir || fs[1].CreatedFile || fs[1].CreatedDir {
		t.Fatalf("only the first fragment created the file and folder: %+v", fs)
	}
	if _, err := s.Unassign(a.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(dir); !os.IsNotExist(err) {
		t.Fatal("the .claude folder 5XB created was left behind")
	}

	// Again, but the user adds a setting and another file meanwhile.
	b := assign(t, s, request(vnB, project, hookFragment(project)))
	raw, _ := os.ReadFile(settings)
	var obj map[string]json.RawMessage
	json.Unmarshal(raw, &obj)
	obj["permissions"] = json.RawMessage(`{}`)
	raw, _ = json.Marshal(obj)
	os.WriteFile(settings, raw, 0600)
	os.WriteFile(filepath.Join(dir, "settings.json"), []byte(`{}`), 0600)
	if _, err := s.Unassign(b.ID); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(settings); strings.Join(strings.Fields(string(got)), "") != `{"permissions":{}}` {
		t.Fatalf("user's setting not kept: %s", got)
	}
	if _, err := os.Stat(filepath.Join(dir, "settings.json")); err != nil {
		t.Fatal("user's other file was removed")
	}

	// A file and folder that were already there stay, even empty.
	os.WriteFile(settings, []byte("{}\n"), 0600)
	c := assign(t, s, request(vnA, project, hookFragment(project)))
	if _, err := s.Unassign(c.ID); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(settings); err != nil || strings.TrimSpace(string(got)) != "{}" {
		t.Fatalf("pre-existing empty settings file was removed: %q %v", got, err)
	}

	// A created file the user replaced with a link is not followed or removed.
	os.Remove(settings)
	d := assign(t, s, request(vnB, project, hookFragment(project)))
	elsewhere := filepath.Join(t.TempDir(), "settings.json")
	raw, _ = os.ReadFile(settings)
	os.WriteFile(elsewhere, raw, 0600)
	os.Remove(settings)
	os.Symlink(elsewhere, settings)
	s.Unassign(d.ID)
	if st, err := os.Lstat(settings); err != nil || st.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("user's link was removed: %v", err)
	}
	if _, err := os.Stat(elsewhere); err != nil {
		t.Fatal("link target was removed")
	}
}

// ForFolder picks the one active assignment covering a folder, as InScope
// decides, and needs a label when two numbers cover it.
func TestForFolderPicksTheFoldersAssignment(t *testing.T) {
	s, project := setup(t)
	nested := filepath.Join(project, "sub", "inner")
	deep := filepath.Join(project, "sub", "other")
	os.MkdirAll(nested, 0700)
	os.MkdirAll(deep, 0700)
	outer := assign(t, s, request(vnA, project))
	r := request(vnB, nested)
	r.Label = "inner"
	inner := assign(t, s, r)
	for cwd, want := range map[string]string{project: outer.ID, deep: outer.ID, nested: inner.ID} {
		if a, err := s.ForFolder("claude", cwd, ""); err != nil || a.ID != want {
			t.Errorf("ForFolder(%s) = %s, %v", cwd, a.ID, err)
		}
	}
	if _, err := s.ForFolder("codex", project, ""); err == nil {
		t.Error("found a claude assignment for codex")
	}
	if _, err := s.ForFolder("claude", t.TempDir(), ""); err == nil || !strings.Contains(err.Error(), "no claude number") {
		t.Errorf("outside every project: %v", err)
	}
	// A second number on the same project needs a label.
	r = request("d7q2m9x4d1f8a:00000000-0000-4000-8000-000000000003", project)
	r.Label = "second"
	second, err := s.Begin(r)
	if err != nil {
		t.Skipf("one project holds one number per app: %v", err)
	}
	s.Apply(second.ID, second.Generation)
	s.Activate(second.ID, second.Generation)
	if _, err := s.ForFolder("claude", deep, ""); err == nil || !strings.Contains(err.Error(), "pick one with -label") {
		t.Errorf("two numbers without a label: %v", err)
	}
	if a, err := s.ForFolder("claude", deep, "second"); err != nil || a.Label != "second" {
		t.Errorf("label second: %+v %v", a, err)
	}
}
