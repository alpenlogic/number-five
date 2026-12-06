package migration

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/alpenlogic/number-five/internal/adminstore"
	"github.com/alpenlogic/number-five/internal/assignment"
)

const (
	vnClaude = "d7q2m9x4d1f8a:00000000-0000-4000-8000-000000000001"
	vnCodex  = "d7q2m9x4d1f8a:00000000-0000-4000-8000-000000000002"
)

type fixture struct {
	home, prefix, old       string
	claudeProj, codexProj   string
	external                string
	claudeJSON, claudeHooks string
	codexTOML, codexHooks   string
	switchID                string
}

func write(t *testing.T, path, data string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), mode); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func raw(t *testing.T, v any) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// newFixture builds a stopped vSwitch install: a Claude project and a Codex
// project assigned through the real assignment store (the Codex number's
// state kept outside ~/.vswitch), a chat registration, a license key, and
// a Homebrew switch with a real administrative database.
func newFixture(t *testing.T) fixture {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f := fixture{home: filepath.Join(base, "home"), prefix: filepath.Join(base, "brew")}
	f.old = filepath.Join(f.home, ".vswitch")
	for _, name := range []string{"5xb-mcp", "5xb-vn-hook"} {
		write(t, filepath.Join(f.prefix, "bin", name), "#!/bin/sh\n", 0755)
	}
	if err := os.MkdirAll(f.old, 0700); err != nil {
		t.Fatal(err)
	}
	f.claudeProj, f.codexProj, f.external = filepath.Join(base, "claude-proj"), filepath.Join(base, "codex proj"), filepath.Join(base, "external")
	for _, d := range []string{f.claudeProj, f.codexProj} {
		if err := os.MkdirAll(d, 0755); err != nil {
			t.Fatal(err)
		}
	}
	f.claudeJSON = filepath.Join(f.home, ".claude.json")
	write(t, f.claudeJSON, `{"projects":{"/elsewhere":{"mcpServers":{"other":{"command":"x"}}}},"theme":"dark"}`, 0600)
	f.claudeHooks = filepath.Join(f.claudeProj, ".claude", "settings.local.json")
	f.codexTOML = filepath.Join(f.codexProj, ".codex", "config.toml")
	write(t, f.codexTOML, "model = \"gpt\"\n", 0600)
	f.codexHooks = filepath.Join(f.codexProj, ".codex", "hooks.json")
	write(t, filepath.Join(f.external, "identity.json"), `{"vn":"`+vnCodex+`"}`, 0600)
	if err := os.Chmod(f.external, 0700); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(f.external, "credential.json"), `{"secret":"external"}`, 0600)

	st, err := assignment.Open(f.old)
	if err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(f.prefix, "bin")
	assign := func(r assignment.Request) {
		a, err := st.Begin(r)
		if err != nil {
			t.Fatal(err)
		}
		if err := st.Apply(a.ID, a.Generation); err != nil {
			t.Fatal(err)
		}
		if err := st.Activate(a.ID, a.Generation); err != nil {
			t.Fatal(err)
		}
	}
	assign(assignment.Request{VN: vnClaude, ServiceURL: "http://127.0.0.1:8087", App: "claude", Project: f.claudeProj,
		Label: "dev", SessionMode: "exclusive", Ring: "waiter",
		PlanFor: func(a assignment.Assignment) ([]assignment.Fragment, error) {
			ref := a.ID + ":1"
			return []assignment.Fragment{
				{Kind: assignment.KindJSONMember, Path: f.claudeJSON, Key: []string{"projects", f.claudeProj, "mcpServers", "vswitch"},
					Value: raw(t, map[string]any{"type": "stdio", "env": map[string]any{}, "command": filepath.Join(bin, "vswitch-mcp"),
						"args": []string{"-state-dir", a.StateDir, "-assignment-root", f.old, "-assignment", ref}})},
				{Kind: assignment.KindJSONElement, Path: f.claudeHooks, Key: []string{"hooks", "SessionStart"},
					Value: raw(t, map[string]any{"hooks": []any{map[string]any{"type": "command",
						"command": filepath.Join(bin, "vswitch-vn-hook") + " claude start -root " + f.old + " -assignment " + ref}}})},
			}, nil
		}})
	assign(assignment.Request{VN: vnCodex, ServiceURL: "http://127.0.0.1:8087", App: "codex", Project: f.codexProj,
		Label: "cx", SessionMode: "exclusive", Ring: "codex", StateDir: f.external,
		PlanFor: func(a assignment.Assignment) ([]assignment.Fragment, error) {
			ref := a.ID + ":1"
			return []assignment.Fragment{
				{Kind: assignment.KindTOMLTable, Path: f.codexTOML, Key: []string{"mcp_servers", "vswitch"},
					Value: raw(t, map[string]any{"command": filepath.Join(bin, "vswitch-mcp"),
						"args": []string{"-state-dir", a.StateDir, "-assignment-root", f.old, "-assignment", ref}})},
				{Kind: assignment.KindJSONElement, Path: f.codexHooks, Key: []string{"hooks", "SessionStart"},
					Value: raw(t, map[string]any{"hooks": []any{map[string]any{"type": "command", "timeout": 3,
						"command": filepath.Join(bin, "vswitch-vn-hook") + " codex start -root " + f.old + " -assignment " + ref}}})},
			}, nil
		}})

	m, err := st.Load()
	if err != nil {
		t.Fatal(err)
	}
	claudeDir := m.Assignments[0].StateDir
	write(t, filepath.Join(claudeDir, "credential.json"), `{"secret":"claude"}`, 0600)
	write(t, filepath.Join(claudeDir, ".sessions.lock"), "", 0600)
	chat := filepath.Join(f.old, "chats", m.Assignments[0].ID+".1")
	write(t, filepath.Join(chat, "abc.json"), `{"root":"`+f.old+`","handle":{"Directory":"`+claudeDir+`","SessionID":"s1"},"host":"h"}`, 0600)
	write(t, filepath.Join(chat, "abc.lock"), "", 0600)
	write(t, filepath.Join(f.home, ".config", "vswitch-license", "signing-key.pem"), "KEY", 0600)

	varDir := filepath.Join(f.prefix, "var", "vswitch")
	db := filepath.Join(varDir, "admin.sqlite")
	reg, err := adminstore.Open(context.Background(), adminstore.Config{Backend: "sqlite", Path: db})
	if err != nil {
		t.Fatal(err)
	}
	if f.switchID, err = reg.AuthorityID(context.Background()); err != nil {
		t.Fatal(err)
	}
	reg.Close()
	write(t, db+".authority", `{"version":2,"switchId":"`+f.switchID+`"}`+"\n", 0600)
	write(t, db+".lock", "", 0600)
	write(t, filepath.Join(varDir, "logs", "call-1.jsonl"), "{}\n", 0600)
	write(t, filepath.Join(f.prefix, "etc", "vswitch", "license.json"), "{}", 0600)
	write(t, filepath.Join(f.prefix, "etc", "vswitch", "vswitch.json"), `{"address":"127.0.0.1:1","logDirectory":"`+varDir+`/logs",`+
		`"licenseFile":"`+f.prefix+`/etc/vswitch/license.json","administrativeStore":{"backend":"sqlite","path":"`+db+`"},"maxWaitMs":30000}`, 0644)
	return f
}

func (f fixture) options(apply bool) Options {
	return Options{Home: f.home, Prefix: f.prefix, Apply: apply,
		LaunchFiles: []string{filepath.Join(f.home, "Library", "LaunchAgents", "homebrew.mxcl.vswitch.plist")},
		Now:         func() time.Time { return time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC) }}
}

func newManifest(t *testing.T, f fixture) assignment.Manifest {
	t.Helper()
	st, err := assignment.Open(filepath.Join(f.home, ".5xb"))
	if err != nil {
		t.Fatal(err)
	}
	m, err := st.Load()
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestCheckChangesNothing(t *testing.T) {
	f := newFixture(t)
	before := read(t, f.claudeJSON) + read(t, f.claudeHooks) + read(t, f.codexTOML) + read(t, f.codexHooks)
	rep, err := Run(f.options(false))
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Reassign) != 0 {
		t.Fatalf("reassign %v", rep.Reassign)
	}
	if after := read(t, f.claudeJSON) + read(t, f.claudeHooks) + read(t, f.codexTOML) + read(t, f.codexHooks); after != before {
		t.Fatal("a check changed a project")
	}
	for _, p := range []string{filepath.Join(f.home, ".5xb"), filepath.Join(f.prefix, "var", "5xb"), filepath.Join(f.old, Marker)} {
		if exists(p) {
			t.Fatalf("a check made %s", p)
		}
	}
	if Pending(f.home, f.prefix) == "" {
		t.Fatal("unmigrated data is not reported as pending")
	}
}

func TestMigrateMovesEverything(t *testing.T) {
	f := newFixture(t)
	rep, err := Run(f.options(true))
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Reassign) != 0 {
		t.Fatalf("reassign %v", rep.Reassign)
	}
	if p := Pending(f.home, f.prefix); p != "" {
		t.Fatalf("still pending: %s", p)
	}
	newHome := filepath.Join(f.home, ".5xb")
	m := newManifest(t, f)
	claude, codex := m.Assignments[0], m.Assignments[1]
	if !strings.HasPrefix(claude.StateDir, newHome+"/") || codex.StateDir != f.external {
		t.Fatalf("state dirs %s %s", claude.StateDir, codex.StateDir)
	}
	for _, a := range m.Assignments {
		for _, fr := range a.Fragments {
			if strings.Contains(string(fr.Value), "vswitch") || fr.Key[len(fr.Key)-1] == "vswitch" || fr.State != assignment.FragmentApplied {
				t.Fatalf("fragment not migrated: %v %s %s", fr.Key, fr.Value, fr.State)
			}
		}
	}
	if read(t, filepath.Join(claude.StateDir, "credential.json")) != `{"secret":"claude"}` {
		t.Fatal("credential not copied byte for byte")
	}
	if exists(filepath.Join(claude.StateDir, ".sessions.lock")) || exists(filepath.Join(newHome, "chats", claude.ID+".1", "abc.lock")) {
		t.Fatal("lock files were copied")
	}
	var reg map[string]any
	if err := json.Unmarshal([]byte(read(t, filepath.Join(newHome, "chats", claude.ID+".1", "abc.json"))), &reg); err != nil {
		t.Fatal(err)
	}
	if reg["root"] != newHome || reg["handle"].(map[string]any)["Directory"] != claude.StateDir || reg["host"] != "h" {
		t.Fatalf("chat registration %v", reg)
	}

	claudeJSON := read(t, f.claudeJSON)
	for _, want := range []string{`"5xb"`, "5xb-mcp", `"/elsewhere"`, `"theme"`, newHome} {
		if !strings.Contains(claudeJSON, want) {
			t.Fatalf(".claude.json lacks %s:\n%s", want, claudeJSON)
		}
	}
	for _, p := range []string{f.claudeJSON, f.claudeHooks, f.codexTOML, f.codexHooks} {
		if s := read(t, p); strings.Contains(s, "vswitch-") || strings.Contains(s, f.old+" ") || strings.Contains(s, `"`+f.old+`"`) {
			t.Fatalf("%s still names the old programs or folder:\n%s", p, s)
		}
	}
	if s := read(t, f.codexTOML); !strings.Contains(s, "model = \"gpt\"") || !strings.Contains(s, "[mcp_servers.5xb]") || !strings.Contains(s, "# BEGIN vSwitch ") {
		t.Fatalf("config.toml:\n%s", s)
	}
	if s := read(t, f.codexHooks); !strings.Contains(s, "'"+filepath.Join(f.prefix, "bin", "5xb-vn-hook")+"'") && !strings.Contains(s, filepath.Join(f.prefix, "bin", "5xb-vn-hook")) {
		t.Fatalf("hooks.json:\n%s", s)
	}

	cfg := read(t, filepath.Join(f.prefix, "etc", "5xb", "5xb.json"))
	newVar := filepath.Join(f.prefix, "var", "5xb")
	if strings.Contains(cfg, "vswitch") || !strings.Contains(cfg, newVar+"/admin.sqlite") || !strings.Contains(cfg, f.prefix+"/etc/5xb/license.json") {
		t.Fatalf("5xb.json:\n%s", cfg)
	}
	if id, err := switchID(filepath.Join(newVar, "admin.sqlite")); err != nil || id != f.switchID {
		t.Fatalf("switch ID %q %v", id, err)
	}
	if !exists(filepath.Join(newVar, "logs", "call-1.jsonl")) || read(t, filepath.Join(f.home, ".config", "5xb-license", "signing-key.pem")) != "KEY" {
		t.Fatal("logs or license key not copied")
	}
	for _, old := range []string{f.old, filepath.Join(f.prefix, "var", "vswitch"), filepath.Join(f.prefix, "etc", "vswitch")} {
		if !exists(filepath.Join(old, Marker)) {
			t.Fatalf("%s not marked", old)
		}
	}
	if !exists(filepath.Join(f.prefix, "etc", "vswitch", "vswitch.json")) || !exists(filepath.Join(f.old, "assignments.json")) {
		t.Fatal("the old data was not kept")
	}

	rep, err = Run(f.options(true))
	if err != nil || !strings.Contains(strings.Join(rep.Lines, "\n"), "Nothing to migrate") {
		t.Fatalf("second run: %v %v", rep.Lines, err)
	}
}

func refused(t *testing.T, f fixture, want string) {
	t.Helper()
	_, err := Run(f.options(true))
	var r *Refusal
	if !errors.As(err, &r) || !strings.Contains(err.Error(), want) {
		t.Fatalf("want refusal %q, got %v", want, err)
	}
	if exists(filepath.Join(f.home, ".5xb")) || exists(filepath.Join(f.home, ".5xb.staging")) || exists(filepath.Join(f.old, Marker)) {
		t.Fatal("a refused run changed something")
	}
}

func TestRefusesWhileRunning(t *testing.T) {
	f := newFixture(t)
	m, _ := assignment.Open(f.old)
	man, _ := m.Load()
	lock, err := os.Open(filepath.Join(f.old, "chats", man.Assignments[0].ID+".1", "abc.lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	refused(t, f, "abc.lock")
}

func TestRefusesOldFormulaAndService(t *testing.T) {
	f := newFixture(t)
	write(t, filepath.Join(f.prefix, "opt", "vswitch", "bin", "x"), "", 0600)
	write(t, filepath.Join(f.home, "Library", "LaunchAgents", "homebrew.mxcl.vswitch.plist"), "", 0600)
	refused(t, f, "brew uninstall vswitch")
	refused(t, f, "brew services stop vswitch")
}

func TestRefusesPopulatedNewFolder(t *testing.T) {
	f := newFixture(t)
	write(t, filepath.Join(f.prefix, "var", "5xb", "admin.sqlite"), "x", 0600)
	_, err := Run(f.options(true))
	if err == nil || !strings.Contains(err.Error(), "already holds data") {
		t.Fatalf("got %v", err)
	}
}

func TestInstallerFoldersAreSetAside(t *testing.T) {
	f := newFixture(t)
	write(t, filepath.Join(f.prefix, "share", "number-five", "5xb.json"), `{"address":"127.0.0.1:8087","logDirectory":"@VAR@/5xb/logs"}`, 0644)
	write(t, filepath.Join(f.prefix, "etc", "5xb", "5xb.json"), `{"address":"127.0.0.1:8087","logDirectory":"`+f.prefix+`/var/5xb/logs"}`, 0644)
	if err := os.MkdirAll(filepath.Join(f.prefix, "var", "5xb", "logs"), 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := Run(f.options(true)); err != nil {
		t.Fatal(err)
	}
	if !exists(filepath.Join(f.prefix, "etc", "5xb.set-aside-20261206T120000Z", "5xb.json")) {
		t.Fatal("installer config was not kept aside")
	}
	if !strings.Contains(read(t, filepath.Join(f.prefix, "etc", "5xb", "5xb.json")), "maxWaitMs") {
		t.Fatal("the migrated config did not replace the installer default")
	}
}

func TestEditedProjectIsLeftAndListed(t *testing.T) {
	f := newFixture(t)
	hooks := strings.Replace(read(t, f.claudeHooks), "claude start", "claude start -verbose", 1)
	write(t, f.claudeHooks, hooks, 0600)
	rep, err := Run(f.options(true))
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Reassign) != 1 || rep.Reassign[0] != f.claudeProj {
		t.Fatalf("reassign %v", rep.Reassign)
	}
	if read(t, f.claudeHooks) != hooks {
		t.Fatal("an edited hook was changed")
	}
	m := newManifest(t, f)
	for _, fr := range m.Assignments[0].Fragments {
		if fr.Kind == assignment.KindJSONElement && !strings.Contains(string(fr.Value), "vswitch-vn-hook") {
			t.Fatal("the record of an unchanged hook was rewritten")
		}
	}
}

func TestRerunAfterUnfinishedMigration(t *testing.T) {
	f := newFixture(t)
	if _, err := Run(f.options(true)); err != nil {
		t.Fatal(err)
	}
	// As if it had stopped before marking: projects already rewritten,
	// new folders in place, old folders unmarked.
	for _, r := range DefaultRoots(f.home, f.prefix) {
		os.Remove(filepath.Join(r.Old, Marker))
	}
	if Pending(f.home, f.prefix) == "" {
		t.Fatal("an unfinished migration is not pending")
	}
	o := f.options(true)
	o.Now = func() time.Time { return time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC) }
	rep, err := Run(o)
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Reassign) != 0 {
		t.Fatalf("already-rewritten projects listed: %v", rep.Reassign)
	}
	if !exists(filepath.Join(f.home, ".5xb.set-aside-20261207T000000Z")) || Pending(f.home, f.prefix) != "" {
		t.Fatal("the unfinished copy was not set aside and redone")
	}
	newManifest(t, f)
}

func TestLinksAreRefused(t *testing.T) {
	f := newFixture(t)
	if err := os.Symlink("/etc/hosts", filepath.Join(f.old, "link")); err != nil {
		t.Fatal(err)
	}
	if _, err := Run(f.options(true)); err == nil || !strings.Contains(err.Error(), "link or special file") {
		t.Fatalf("got %v", err)
	}
	if Pending(f.home, f.prefix) == "" || exists(filepath.Join(f.home, ".5xb")) {
		t.Fatal("a failed copy was published")
	}
	os.Remove(filepath.Join(f.old, "link"))
	if _, err := Run(f.options(true)); err != nil {
		t.Fatalf("retry after fixing: %v", err)
	}
}

func TestMapperBoundaries(t *testing.T) {
	m := mapper{DefaultRoots("/h", "/b")}
	for in, want := range map[string]string{
		"/h/.vswitch":                 "/h/.5xb",
		"/h/.vswitch/a":               "/h/.5xb/a",
		"/h/.vswitchx":                "/h/.vswitchx",
		"/b/etc/vswitch/vswitch.json": "/b/etc/5xb/5xb.json",
		"/b/etc/vswitch/license.json": "/b/etc/5xb/license.json",
		"/x/h/.vswitch":               "/x/h/.vswitch",
		"/b/var/vswitch-old/x":        "/b/var/vswitch-old/x",
	} {
		if got, _ := m.path(in); got != want {
			t.Errorf("path(%s) = %s, want %s", in, got, want)
		}
	}
	for in, want := range map[string]string{
		"hook -root /h/.vswitch -a 1":         "hook -root /h/.5xb -a 1",
		"hook -root '/h/.vswitch' -a 1":       "hook -root '/h/.5xb' -a 1",
		"x /h/.vswitchy /x/h/.vswitch":        "x /h/.vswitchy /x/h/.vswitch",
		"-config=/b/etc/vswitch/vswitch.json": "-config=/b/etc/5xb/5xb.json",
	} {
		if got := m.text(in); got != want {
			t.Errorf("text(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestDatabaseCopyIncludesWriteAheadLog(t *testing.T) {
	f := newFixture(t)
	db, err := openDB(filepath.Join(f.prefix, "var", "vswitch", "admin.sqlite"), "rw")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, q := range []string{"PRAGMA journal_mode=WAL", "PRAGMA wal_autocheckpoint=0", "CREATE TABLE extra(x)", "INSERT INTO extra VALUES (1)"} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if !exists(filepath.Join(f.prefix, "var", "vswitch", "admin.sqlite-wal")) {
		t.Fatal("fixture has no write-ahead log")
	}
	if _, err := Run(f.options(true)); err != nil {
		t.Fatal(err)
	}
	copied, err := openDB(filepath.Join(f.prefix, "var", "5xb", "admin.sqlite"), "ro")
	if err != nil {
		t.Fatal(err)
	}
	defer copied.Close()
	var n int
	if err := copied.QueryRow("SELECT count(*) FROM extra").Scan(&n); err != nil || n != 1 {
		t.Fatalf("rows only in the write-ahead log were lost: %d %v", n, err)
	}
}

// Codex review of #169: completion records must name a real copy, a
// customized new configuration is never replaced, and the copied database
// must carry the authority marker the switch requires.
func TestMissingPublishedDestinationIsPending(t *testing.T) {
	f := newFixture(t)
	if _, err := Run(f.options(true)); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(f.home, ".5xb")
	if err := os.Rename(dst, dst+".away"); err != nil {
		t.Fatal(err)
	}
	if Pending(f.home, f.prefix) == "" {
		t.Error("startup allowed although the marked migration's home copy is absent")
	}
	if _, err := Run(f.options(true)); err == nil {
		t.Error("migration reports success despite the missing copy")
	}
}

func TestMalformedMarkersArePending(t *testing.T) {
	f := newFixture(t)
	for _, r := range DefaultRoots(f.home, f.prefix) {
		write(t, filepath.Join(r.Old, Marker), "not a migration record", 0600)
	}
	if Pending(f.home, f.prefix) == "" {
		t.Error("startup allowed with invalid markers and no copies")
	}
	if _, err := Run(f.options(true)); err == nil {
		t.Error("migration reports success with invalid markers")
	}
}

func TestCustomizedNewConfigurationIsKept(t *testing.T) {
	f := newFixture(t)
	dst := filepath.Join(f.prefix, "etc", "5xb", "5xb.json")
	original := `{"address":"127.0.0.1:9999","maxWaitMs":12345}`
	write(t, filepath.Join(f.prefix, "share", "number-five", "5xb.json"), `{"address":"127.0.0.1:8087"}`, 0644)
	write(t, dst, original, 0600)
	if _, err := Run(f.options(true)); err == nil || !strings.Contains(err.Error(), "already holds data") {
		t.Errorf("a customized configuration was accepted as the installer's: %v", err)
	}
	if read(t, dst) != original {
		t.Error("the customized configuration was replaced")
	}
}

func TestDatabaseAuthorityMustBeValid(t *testing.T) {
	for name, content := range map[string]string{"missing": "", "unsupported version": `{"version":999,"switchId":"%s"}`,
		"other switch": `{"version":2,"switchId":"zzzzzzzzzzzzz"}`, "extra field": `{"version":2,"switchId":"%s","x":1}`,
		"trailing value": `{"version":2,"switchId":"%s"}{}`} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			p := filepath.Join(f.prefix, "var", "vswitch", "admin.sqlite.authority")
			if content == "" {
				os.Remove(p)
			} else {
				write(t, p, strings.ReplaceAll(content, "%s", f.switchID), 0600)
			}
			if _, err := Run(f.options(true)); err == nil || !strings.Contains(err.Error(), "authority marker") {
				t.Fatalf("got %v", err)
			}
			if Pending(f.home, f.prefix) == "" || exists(filepath.Join(f.home, ".5xb")) {
				t.Fatal("a refused copy was published")
			}
		})
	}
}

func TestTrailingDataInAMarkerIsPending(t *testing.T) {
	f := newFixture(t)
	if _, err := Run(f.options(true)); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(f.old, Marker)
	if err := os.WriteFile(marker, append([]byte(read(t, marker)), "{}\n"...), 0600); err != nil {
		t.Fatal(err)
	}
	if Pending(f.home, f.prefix) == "" {
		t.Error("a marker with trailing data was accepted")
	}
	write(t, marker, strings.TrimSuffix(read(t, marker), "{}\n")+"\n\n", 0600)
	if p := Pending(f.home, f.prefix); p != "" {
		t.Errorf("trailing whitespace refused: %s", p)
	}
}

func TestCurrentHomebrewServiceNameRefuses(t *testing.T) {
	f := newFixture(t)
	o := f.options(true)
	plist := filepath.Join(f.home, "Library", "LaunchAgents", "sh.brew.vswitch.plist")
	o.LaunchFiles = append(o.LaunchFiles, plist)
	write(t, plist, "", 0600)
	_, err := Run(o)
	var r *Refusal
	if !errors.As(err, &r) || !strings.Contains(err.Error(), "brew services stop vswitch") {
		t.Fatalf("a registered sh.brew service was not refused: %v", err)
	}
}

func TestNothingToMigrateIsNotPending(t *testing.T) {
	f := newFixture(t)
	if rep, err := Run(f.options(false)); err != nil || !rep.Pending {
		t.Fatalf("unmigrated install not pending: %v %v", rep.Pending, err)
	}
	if _, err := Run(f.options(true)); err != nil {
		t.Fatal(err)
	}
	if rep, err := Run(f.options(false)); err != nil || rep.Pending {
		t.Fatalf("a migrated install is still pending: %v %v", rep.Pending, err)
	}
}
