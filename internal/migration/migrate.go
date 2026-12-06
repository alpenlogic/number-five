package migration

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/alpenlogic/number-five/internal/assignment"
	"github.com/alpenlogic/number-five/internal/claudeadapter"
	"github.com/alpenlogic/number-five/internal/dataroot"
)

// Options says what to migrate and whether to change anything.
type Options struct {
	Home   string
	Prefix string // Homebrew prefix, or ""
	Apply  bool
	// LaunchFiles are service definitions (launchd plists, systemd units)
	// whose presence means a switch may be started behind our back.
	LaunchFiles []string
	Now         func() time.Time
}

// Report is what happened, or with Apply false what would happen.
type Report struct {
	Lines []string
	// Pending is set when some old folder still needs moving.
	Pending bool
	// Reassign lists projects whose hooks and MCP entries were left as they
	// were: run 5xb-vn-assign there again.
	Reassign []string
}

func (r *Report) say(format string, args ...any) {
	r.Lines = append(r.Lines, fmt.Sprintf(format, args...))
}

// Refusal is a reason not to start; nothing was changed.
type Refusal struct{ Reasons []string }

func (e *Refusal) Error() string {
	return "nothing was changed:\n  - " + strings.Join(e.Reasons, "\n  - ")
}

type record = dataroot.Record

func readRecord(path string) (record, bool) {
	rec, err := dataroot.ReadRecord(path)
	return rec, err == nil
}

func writeRecord(path string, rec record) error {
	b, _ := json.MarshalIndent(rec, "", "  ")
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0600)
	if err != nil {
		return err
	}
	_, werr := f.Write(append(b, '\n'))
	return errors.Join(werr, f.Sync(), f.Close())
}

// Run migrates, or with Apply false checks and reports.
func Run(o Options) (Report, error) {
	if o.Now == nil {
		o.Now = time.Now
	}
	var rep Report
	all := DefaultRoots(o.Home, o.Prefix)
	m := mapper{all}

	// Which roots still need moving, and whether an earlier run got as far
	// as marking some old folders (then only the marking is left).
	marked := map[string]bool{}
	var todo []Root
	for _, r := range all {
		switch {
		case !dirExists(r.Old):
		case exists(filepath.Join(r.Old, Marker)):
			done, err := dataroot.Completed(r.Old)
			if !done {
				return rep, &Refusal{[]string{fmt.Sprint(err)}}
			}
			rec, _ := readRecord(filepath.Join(r.Old, Marker))
			marked[rec.Migration] = true
			rep.say("%s: already moved to %s", r.Old, rec.MovedTo)
		default:
			todo = append(todo, r)
		}
	}
	if len(todo) == 0 {
		rep.say("Nothing to migrate.")
		return rep, nil
	}
	rep.Pending = true

	var refuse []string
	if o.Prefix != "" {
		if _, err := os.Lstat(filepath.Join(o.Prefix, "opt", "vswitch")); err == nil {
			refuse = append(refuse, "the old vswitch formula is still installed: run `brew uninstall vswitch` (your data stays)")
		}
	}
	for _, f := range o.LaunchFiles {
		if _, err := os.Lstat(f); err == nil {
			refuse = append(refuse, "a switch service is registered ("+filepath.Base(f)+"): stop it with `brew services stop "+serviceName(f)+"`")
		}
	}
	for _, r := range todo {
		if r.Name != "etc" {
			continue
		}
		if addr := configAddress(filepath.Join(r.Old, "vswitch.json")); addr != "" {
			if c, err := net.DialTimeout("tcp", addr, 300*time.Millisecond); err == nil {
				c.Close()
				refuse = append(refuse, "something is answering on "+addr+": stop the switch first")
			}
		}
	}

	// Every lock in the old folders, and in number state folders kept
	// elsewhere, must be free; they stay held until the end.
	lockDirs := []string{}
	for _, r := range todo {
		lockDirs = append(lockDirs, r.Old)
	}
	var old assignment.Manifest
	for _, r := range todo {
		if r.Name != "home" {
			continue
		}
		st, err := assignment.Open(r.Old)
		if err == nil {
			old, err = st.Load()
		}
		if err != nil {
			refuse = append(refuse, fmt.Sprintf("cannot read %s: %v", filepath.Join(r.Old, "assignments.json"), err))
		}
		for _, a := range old.Assignments {
			if _, under := m.path(a.StateDir); !under && dirExists(a.StateDir) && !slices.Contains(lockDirs, a.StateDir) {
				lockDirs = append(lockDirs, a.StateDir)
			}
		}
	}
	locks, held := lockAll(lockDirs)
	defer func() {
		for _, f := range locks {
			f.Close()
		}
	}()
	for _, h := range held {
		refuse = append(refuse, "in use (a vSwitch program is still running): "+h)
	}

	// The new folders must be absent, made empty by the installer, or left
	// by an earlier run of this command that did not finish.
	finishOnly := map[string]bool{}
	setAside := map[string]bool{}
	for _, r := range todo {
		if !exists(r.New) {
			continue
		}
		rec, ok := readRecord(filepath.Join(r.New, stamp))
		switch {
		case ok && rec.From == r.Old && marked[rec.Migration]:
			finishOnly[r.Name] = true
		case ok && rec.From == r.Old:
			setAside[r.Name] = true
			rep.say("%s is left from a migration that did not finish; it will be set aside unused", r.New)
		case installerDefault(r, o.Prefix):
			setAside[r.Name] = true
		default:
			refuse = append(refuse, r.New+" already holds data; move it away if it is not needed, then run 5xb-migrate again")
		}
	}
	if len(finishOnly) > 0 && len(finishOnly) != len(todo) {
		refuse = append(refuse, "an earlier migration stopped part way through marking the old folders; ask for help before going on")
	}
	if len(refuse) > 0 {
		return rep, &Refusal{refuse}
	}

	id := o.Now().UTC().Format("20060102T150405Z")
	if len(finishOnly) > 0 {
		for _, r := range todo {
			rec, _ := readRecord(filepath.Join(r.New, stamp))
			id = rec.Migration
		}
		if !o.Apply {
			rep.say("An earlier migration copied everything; -apply finishes marking the old folders.")
			return rep, nil
		}
		return rep, markOld(&rep, todo, id, o.Now())
	}

	// Projects: what would change, and which cannot be moved automatically.
	plans, reassign := planFragments(m, o.Prefix, old)
	rep.Reassign = reassign
	for _, r := range todo {
		rep.say("%s -> %s", r.Old, r.New)
	}
	for _, p := range plans {
		rep.say("project %s: %d hook/MCP entries to update", p.project, len(p.changes))
	}
	if !o.Apply {
		for _, p := range plans {
			for _, c := range p.changes {
				if _, outcome, err := assignment.ReplaceFragment(c.old, c.key, c.value, false); err != nil || outcome != assignment.FragmentApplied {
					rep.Reassign = appendOnce(rep.Reassign, p.project)
				}
			}
		}
		return rep, nil
	}

	// Copy each folder into a private staging folder beside its new place.
	staged := map[string]string{}
	for _, r := range todo {
		staging := r.New + ".staging"
		if exists(staging) {
			if rec, ok := readRecord(filepath.Join(staging, stamp)); !ok || rec.From != r.Old {
				return rep, &Refusal{[]string{staging + " exists and is not 5xb-migrate's; move it away"}}
			}
			if err := os.RemoveAll(staging); err != nil {
				return rep, err
			}
		}
		if err := os.MkdirAll(filepath.Dir(r.New), 0755); err != nil {
			return rep, err
		}
		if err := os.Mkdir(staging, 0700); err != nil {
			return rep, err
		}
		if err := writeRecord(filepath.Join(staging, stamp), record{Migration: id, From: r.Old}); err != nil {
			return rep, err
		}
		n, err := copyTree(r, staging)
		if err != nil {
			return rep, fmt.Errorf("copying %s: %w (the original is unchanged; run 5xb-migrate again)", r.Old, err)
		}
		staged[r.Name] = staging
		rep.say("copied %d files from %s", n, r.Old)
	}

	// Rewrite the paths the copies record, then check the copies load.
	if s, ok := staged["etc"]; ok {
		if err := rewriteConfig(m, filepath.Join(s, "5xb.json")); err != nil {
			return rep, err
		}
		if err := checkSwitch(m, staged, filepath.Join(s, "5xb.json")); err != nil {
			return rep, err
		}
	}
	var manifest assignment.Manifest
	if s, ok := staged["home"]; ok {
		if err := rewriteChats(m, filepath.Join(s, "chats")); err != nil {
			return rep, err
		}
		st, err := assignment.Open(s)
		if err == nil {
			manifest, err = st.Load()
		}
		if err != nil {
			return rep, fmt.Errorf("the copied assignments do not load: %w", err)
		}
		for i := range manifest.Assignments {
			manifest.Assignments[i].StateDir, _ = m.path(manifest.Assignments[i].StateDir)
		}
		if err := assignment.SaveManifest(s, manifest); err != nil {
			return rep, fmt.Errorf("the rewritten assignments do not check: %w", err)
		}
	}

	// Projects: replace each entry only where it is still what was installed.
	for _, p := range plans {
		replaced := map[int]assignment.Fragment{}
		for _, c := range p.changes {
			next, outcome, err := assignment.ReplaceFragment(c.old, c.key, c.value, true)
			if err != nil || outcome != assignment.FragmentApplied {
				rep.Reassign = appendOnce(rep.Reassign, p.project)
				continue
			}
			replaced[c.index] = next
		}
		if s, ok := staged["home"]; ok {
			a := &manifest.Assignments[p.assignment]
			for i, f := range replaced {
				a.Fragments[i] = f
			}
			if err := assignment.SaveManifest(s, manifest); err != nil {
				return rep, err
			}
		}
	}

	// Publish: each copy takes its new name. An installer-made or unfinished
	// folder there is set aside, never deleted.
	for _, r := range todo {
		if setAside[r.Name] {
			aside := r.New + ".set-aside-" + id
			if err := os.Rename(r.New, aside); err != nil {
				return rep, err
			}
			rep.say("set aside %s as %s", r.New, aside)
		}
		if err := os.Rename(staged[r.Name], r.New); err != nil {
			return rep, err
		}
		if err := syncDir(filepath.Dir(r.New)); err != nil {
			return rep, err
		}
	}
	return rep, markOld(&rep, todo, id, o.Now())
}

// markOld writes the marker in every old folder: the migration is complete.
func markOld(rep *Report, todo []Root, id string, now time.Time) error {
	for _, r := range todo {
		if err := writeRecord(filepath.Join(r.Old, Marker), record{Migration: id, MovedTo: r.New, At: now.UTC().Format(time.RFC3339)}); err != nil {
			return err
		}
		rep.say("kept %s as a backup (marked %s)", r.Old, Marker)
	}
	return nil
}

func serviceName(launchFile string) string {
	base := filepath.Base(launchFile)
	base = strings.TrimSuffix(strings.TrimSuffix(base, ".plist"), ".service")
	for _, prefix := range []string{"homebrew.mxcl.", "sh.brew.", "homebrew."} {
		base = strings.TrimPrefix(base, prefix)
	}
	return base
}

func configAddress(path string) string {
	var cfg struct {
		Address string `json:"address"`
	}
	b, err := os.ReadFile(path)
	if err != nil || json.Unmarshal(b, &cfg) != nil {
		return ""
	}
	return cfg.Address
}

func exists(p string) bool {
	_, err := os.Lstat(p)
	return err == nil
}

// installerDefault reports a new folder holding only what installing the
// Number Five formula makes: empty folders and, in etc, the packaged
// 5xb.json exactly as Homebrew renders it. Anything else is someone's data.
func installerDefault(r Root, prefix string) bool {
	if !dirExists(r.New) {
		return false
	}
	ok := true
	filepath.WalkDir(r.New, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			ok = false
			return err
		}
		if d.IsDir() {
			return nil
		}
		if r.Name == "etc" && p == filepath.Join(r.New, "5xb.json") && d.Type().IsRegular() && renderedDefault(p, prefix) {
			return nil
		}
		ok = false
		return fs.SkipAll
	})
	return ok
}

// renderedDefault reports that path holds the formula's packaged
// configuration with Homebrew's var and etc filled in.
func renderedDefault(path, prefix string) bool {
	if prefix == "" {
		return false
	}
	got, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	for _, name := range []string{"5xb.json", "vswitch.json"} {
		tmpl, err := os.ReadFile(filepath.Join(prefix, "share", "number-five", name))
		if err != nil {
			continue
		}
		want := bytes.ReplaceAll(tmpl, []byte("@VAR@"), []byte(filepath.Join(prefix, "var")))
		want = bytes.ReplaceAll(want, []byte("@ETC@"), []byte(filepath.Join(prefix, "etc")))
		if bytes.Equal(got, want) {
			return true
		}
	}
	return false
}

// lockAll takes every *.lock file under dirs without waiting, and returns
// the ones it holds (to keep until the end) and the paths another process
// holds.
func lockAll(dirs []string) (locks []*os.File, held []string) {
	for _, dir := range dirs {
		filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
			if err != nil || !d.Type().IsRegular() || !strings.HasSuffix(d.Name(), ".lock") {
				return nil
			}
			fd, err := syscall.Open(p, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
			if err != nil {
				return nil
			}
			if syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB) != nil {
				syscall.Close(fd)
				held = append(held, p)
				return nil
			}
			locks = append(locks, os.NewFile(uintptr(fd), p))
			return nil
		})
	}
	return locks, held
}

func syncDir(dir string) error {
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	return errors.Join(f.Sync(), f.Close())
}

func appendOnce(list []string, s string) []string {
	if slices.Contains(list, s) {
		return list
	}
	return append(list, s)
}

// rewriteConfig maps every path in the switch configuration.
func rewriteConfig(m mapper, path string) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("the switch configuration was not copied: %w", err)
	}
	v, err := decode(b)
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	v = walkStrings(v, func(_ string, s string) string {
		if filepath.IsAbs(s) {
			s, _ = m.path(s)
		}
		return s
	})
	return rewriteFile(path, v)
}

// checkSwitch checks the copied configuration names the copied database and
// that the database's switch ID is the one its authority marker records.
func checkSwitch(m mapper, staged map[string]string, config string) error {
	var cfg struct {
		Address string `json:"address"`
		Store   struct {
			Path string `json:"path"`
		} `json:"administrativeStore"`
	}
	b, err := os.ReadFile(config)
	if err != nil || json.Unmarshal(b, &cfg) != nil || cfg.Address == "" {
		return errors.New("the copied switch configuration does not load")
	}
	db := cfg.Store.Path
	for _, r := range m.roots {
		if s, ok := staged[r.Name]; ok {
			if rest, ok := strings.CutPrefix(db, r.New+"/"); ok {
				db = filepath.Join(s, rest)
			}
		}
	}
	if db == cfg.Store.Path {
		return nil // a database kept elsewhere is not moved
	}
	id, err := switchID(db)
	if err != nil {
		return fmt.Errorf("the copied database: %w", err)
	}
	// The switch refuses a database whose authority marker is missing or
	// not version 2 with this ID, so the copy must carry a valid one.
	b, err = os.ReadFile(db + ".authority")
	if err != nil {
		return errors.New("the copied database has no authority marker (admin.sqlite.authority)")
	}
	var authority struct {
		Version  int    `json:"version"`
		SwitchID string `json:"switchId"`
	}
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if d.Decode(&authority) != nil || authority.Version != 2 || authority.SwitchID != id || d.Decode(&struct{}{}) != io.EOF {
		return errors.New("the copied database's authority marker is not a version 2 marker for its switch ID")
	}
	return nil
}

// rewriteChats maps the folder paths in each chat registration.
func rewriteChats(m mapper, dir string) error {
	if !dirExists(dir) {
		return nil
	}
	return filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() || !strings.HasSuffix(d.Name(), ".json") {
			return err
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		v, err := decode(b)
		if err != nil {
			return nil // not a registration; copied as it is
		}
		obj, ok := v.(map[string]any)
		if !ok {
			return nil
		}
		if s, ok := obj["root"].(string); ok {
			obj["root"], _ = m.path(s)
		}
		if h, ok := obj["handle"].(map[string]any); ok {
			if s, ok := h["Directory"].(string); ok {
				h["Directory"], _ = m.path(s)
			}
		}
		return rewriteFile(p, obj)
	})
}

func decode(b []byte) (any, error) {
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	var v any
	if err := d.Decode(&v); err != nil {
		return nil, err
	}
	return v, nil
}

// walkStrings rebuilds v with fn applied to every string, which receives
// the key it is stored under ("" in arrays).
func walkStrings(v any, fn func(key, s string) string) any {
	var walk func(key string, v any) any
	walk = func(key string, v any) any {
		switch x := v.(type) {
		case map[string]any:
			for k, e := range x {
				x[k] = walk(k, e)
			}
			return x
		case []any:
			for i, e := range x {
				x[i] = walk("", e)
			}
			return x
		case string:
			return fn(key, x)
		}
		return v
	}
	return walk("", v)
}

// rewriteFile replaces a copied file's JSON, keeping its mode.
func rewriteFile(path string, v any) error {
	st, err := os.Stat(path)
	if err != nil {
		return err
	}
	out, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".rewrite"
	if err := os.WriteFile(tmp, append(out, '\n'), st.Mode().Perm()); err != nil {
		return err
	}
	if err := os.Chtimes(tmp, st.ModTime(), st.ModTime()); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

type change struct {
	index int
	old   assignment.Fragment
	key   []string
	value json.RawMessage
}

type projectPlan struct {
	project    string
	assignment int
	changes    []change
}

// planFragments works out each assignment's new hook and MCP entries. An
// assignment whose entries name a program that has no 5xb counterpart
// beside it is left alone and listed for reassignment.
func planFragments(m mapper, prefix string, old assignment.Manifest) ([]projectPlan, []string) {
	var plans []projectPlan
	var reassign []string
	for ai, a := range old.Assignments {
		if a.State == assignment.Removed {
			continue
		}
		p := projectPlan{project: a.Project, assignment: ai}
		ok := true
		for fi, f := range a.Fragments {
			if f.State != assignment.FragmentApplied {
				continue
			}
			key, value, err := m.fragment(f, prefix)
			if err != nil {
				ok = false
				break
			}
			if slices.Equal(key, f.Key) && bytes.Equal(value, f.Value) {
				continue
			}
			p.changes = append(p.changes, change{fi, f, key, value})
		}
		if !ok {
			reassign = appendOnce(reassign, a.Project)
			continue
		}
		if len(p.changes) > 0 {
			plans = append(plans, p)
		}
	}
	return plans, reassign
}

// fragment maps one installed fragment to the new names: the MCP server
// named vswitch becomes 5xb, each command's vswitch program becomes its 5xb
// counterpart, and paths into old folders move to the new ones.
func (m mapper) fragment(f assignment.Fragment, prefix string) ([]string, json.RawMessage, error) {
	key := slices.Clone(f.Key)
	if f.Kind != assignment.KindJSONElement && key[len(key)-1] == "vswitch" {
		key[len(key)-1] = "5xb"
	}
	v, err := decode(f.Value)
	if err != nil {
		return nil, nil, err
	}
	var failure error
	var fix func(any) any
	fix = func(v any) any {
		switch x := v.(type) {
		case map[string]any:
			_, exec := x["args"] // an MCP entry: command is a program path, not shell
			for k, e := range x {
				if s, ok := e.(string); ok && k == "command" {
					s, err := program(s, exec, prefix)
					if err != nil {
						failure = err
					}
					e = s
				}
				x[k] = fix(e)
			}
			return x
		case []any:
			for i, e := range x {
				x[i] = fix(e)
			}
			return x
		case string:
			return m.text(x)
		}
		return v
	}
	v = fix(v)
	if failure != nil {
		return nil, nil, failure
	}
	value, err := json.Marshal(v)
	return key, value, err
}

// program renames the program a command runs. exec says the command is a
// bare program path; otherwise it is a shell command whose first word is
// the program, possibly quoted.
func program(command string, exec bool, prefix string) (string, error) {
	path, rest := command, ""
	if !exec {
		if strings.HasPrefix(command, "'") {
			end := strings.Index(command[1:], "'")
			if end < 0 {
				return command, nil
			}
			path, rest = command[1:1+end], command[2+end:]
		} else if i := strings.IndexByte(command, ' '); i >= 0 {
			path, rest = command[:i], command[i:]
		}
	}
	base := filepath.Base(path)
	if base != "vswitch" && !strings.HasPrefix(base, "vswitch-") {
		return command, nil
	}
	dir := filepath.Dir(path)
	if prefix != "" && (dir == filepath.Join(prefix, "opt", "vswitch", "bin") ||
		strings.HasPrefix(dir, filepath.Join(prefix, "Cellar", "vswitch")+"/")) {
		dir = filepath.Join(prefix, "bin")
	}
	next := filepath.Join(dir, "5xb"+strings.TrimPrefix(base, "vswitch"))
	if st, err := os.Stat(next); err != nil || st.Mode()&0111 == 0 || st.IsDir() {
		return command, fmt.Errorf("%s has no %s", dir, filepath.Base(next))
	}
	if exec {
		return next, nil
	}
	return claudeadapter.Quote(next) + rest, nil
}
