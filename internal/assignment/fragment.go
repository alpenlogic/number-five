package assignment

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// Fragment kinds. A fragment is one piece of a host's JSON configuration
// that an assignment owns: never a whole file.
const (
	// KindJSONMember is an object member at Key (for example
	// ["mcpServers", "5xb"]).
	KindJSONMember = "json-member"
	// KindJSONElement is one element appended to the array at Key (for
	// example ["hooks", "SessionStart"]), identified later by its content.
	KindJSONElement = "json-element"
	// KindTOMLTable owns one marked MCP table, leaving all other TOML bytes
	// (including comments and formatting) unchanged.
	KindTOMLTable = "toml-table"
)

// Fragment progress, recorded in the manifest before and after each write so
// an interrupted run knows what may be on disk.
const (
	FragmentPlanned  = "planned"
	FragmentApplying = "applying"
	FragmentApplied  = "applied"
	FragmentRemoved  = "removed"
	// FragmentEdited was left in place at removal because its content no
	// longer matches what 5XB wrote.
	FragmentEdited = "edited"
	// FragmentMissing was already gone at removal.
	FragmentMissing = "missing"
	// FragmentUncertain was left in place: an interrupted or partly failed
	// write may or may not have installed it, and matching content is not
	// proof that 5XB wrote it.
	FragmentUncertain = "uncertain"
)

type Fragment struct {
	Kind   string          `json:"kind"`
	Path   string          `json:"path"`
	Key    []string        `json:"key"`
	Value  json.RawMessage `json:"value"`
	SHA256 string          `json:"sha256"`
	State  string          `json:"state"`
	// Created counts the trailing keys of Key that did not exist before the
	// fragment was applied (a member counts itself). Removal prunes only those
	// containers, and only when empty, so the file returns to its old shape.
	Created int `json:"created,omitempty"`
	// CreatedFile and CreatedDir record that this fragment's write created
	// its file, or the file's directory. Removal deletes them only if they
	// are then empty, so a project's .claude folder 5XB made goes too.
	CreatedFile bool `json:"createdFile,omitempty"`
	CreatedDir  bool `json:"createdDir,omitempty"`
}

// ErrCollision means the target already holds content 5XB did not write;
// the user decides (another name, or cancel).
var ErrCollision = errors.New("the configuration already has an entry there that 5XB did not install")

// canonical hashes a JSON value independent of formatting and key order.
func canonical(raw []byte) (string, error) {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	var v any
	if err := d.Decode(&v); err != nil {
		return "", errors.New("fragment value is not valid JSON")
	}
	if _, err := d.Token(); err != io.EOF {
		return "", errors.New("fragment value has trailing data")
	}
	b, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), nil
}

// member keeps an object's keys in their original order with untouched values.
type member struct {
	key string
	val json.RawMessage
}

func parseObject(raw []byte) ([]member, error) {
	d := json.NewDecoder(bytes.NewReader(raw))
	if t, err := d.Token(); err != nil || t != json.Delim('{') {
		return nil, errors.New("expected a JSON object")
	}
	var ms []member
	for d.More() {
		t, err := d.Token()
		if err != nil {
			return nil, err
		}
		key, ok := t.(string)
		if !ok {
			return nil, errors.New("invalid JSON object key")
		}
		if find(ms, key) >= 0 {
			// A host parser may honor either copy; editing one is unsafe.
			return nil, fmt.Errorf("duplicate JSON key %q", key)
		}
		var v json.RawMessage
		if err := d.Decode(&v); err != nil {
			return nil, err
		}
		ms = append(ms, member{key, v})
	}
	if _, err := d.Token(); err != nil {
		return nil, err
	}
	if _, err := d.Token(); err != io.EOF {
		return nil, errors.New("trailing data after JSON object")
	}
	return ms, nil
}

func encodeObject(ms []member) []byte {
	var b bytes.Buffer
	b.WriteByte('{')
	for i, m := range ms {
		if i > 0 {
			b.WriteByte(',')
		}
		k, _ := json.Marshal(m.key)
		b.Write(k)
		b.WriteByte(':')
		b.Write(m.val)
	}
	b.WriteByte('}')
	return b.Bytes()
}

func find(ms []member, key string) int {
	for i, m := range ms {
		if m.key == key {
			return i
		}
	}
	return -1
}

// edit applies fn to the value at key inside raw, creating missing parent
// objects only when create is set. fn receives nil for an absent value and
// returns the new value, or nil to delete it.
func edit(raw []byte, key []string, create bool, fn func(json.RawMessage) (json.RawMessage, error)) ([]byte, error) {
	ms, err := parseObject(raw)
	if err != nil {
		return nil, err
	}
	i := find(ms, key[0])
	var cur json.RawMessage
	if i >= 0 {
		cur = ms[i].val
	}
	var next json.RawMessage
	if len(key) == 1 {
		if next, err = fn(cur); err != nil {
			return nil, err
		}
	} else {
		if cur == nil {
			if !create {
				return nil, errNotFound
			}
			cur = json.RawMessage("{}")
		}
		if next, err = edit(cur, key[1:], create, fn); err != nil {
			return nil, err
		}
	}
	switch {
	case next == nil && i >= 0:
		ms = append(ms[:i], ms[i+1:]...)
	case next != nil && i >= 0:
		ms[i].val = next
	case next != nil:
		ms = append(ms, member{key[0], next})
	}
	return encodeObject(ms), nil
}

var errNotFound = errors.New("not found")

// target resolves a symlinked configuration file to the file it names, so
// rewriting it keeps the user's link.
func target(path string) (string, error) {
	if !filepath.IsAbs(path) {
		return "", errors.New("fragment path must be absolute")
	}
	resolved, err := filepath.EvalSymlinks(path)
	if os.IsNotExist(err) {
		return path, nil
	}
	return resolved, err
}

func readConfig(path string) ([]byte, os.FileMode, error) {
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return []byte("{}"), 0600, nil
	}
	if err != nil {
		return nil, 0, err
	}
	st, err := os.Stat(path)
	if err != nil {
		return nil, 0, err
	}
	if len(bytes.TrimSpace(b)) == 0 {
		b = []byte("{}")
	}
	return b, st.Mode().Perm(), nil
}

func format(raw []byte) ([]byte, error) {
	var out bytes.Buffer
	if err := json.Indent(&out, raw, "", "  "); err != nil {
		return nil, err
	}
	out.WriteByte('\n')
	return out.Bytes(), nil
}

func writeConfig(path string, raw []byte, mode os.FileMode) (committed bool, err error) {
	out, err := format(raw)
	if err != nil {
		return false, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return false, err
	}
	return writeAtomic(path, out, mode)
}

// checkTarget reports ErrCollision if f's place is already taken, without
// writing, and how many trailing keys applying it would create. Apply runs it
// before recording any intent to write.
func checkTarget(f Fragment) (created int, err error) {
	if f.Kind == KindTOMLTable {
		_, _, _, err := tomlInsertion(f)
		return 0, err
	}
	path, err := target(f.Path)
	if err != nil {
		return 0, err
	}
	raw, _, err := readConfig(path)
	if err != nil {
		return 0, err
	}
	if _, err = edit(raw, f.Key, true, placeFragment(f)); err != nil {
		return 0, err
	}
	for i := len(f.Key); i > 0; i-- {
		if _, err := edit(raw, f.Key[:i], false, func(cur json.RawMessage) (json.RawMessage, error) {
			if cur == nil {
				return nil, errNotFound
			}
			return cur, nil
		}); err == nil {
			break
		}
		created++
	}
	return created, nil
}

// prune deletes the containers a fragment created, deepest first, stopping at
// the first one that still holds something. A level that is already gone (a
// sibling fragment's prune removed it) is passed over.
func prune(raw []byte, f Fragment) ([]byte, error) {
	deepest := len(f.Key) - 1 // an element's array
	if f.Kind == KindJSONMember {
		deepest-- // the member itself is already gone
	}
	for i := deepest; i >= len(f.Key)-f.Created && i >= 0; i-- {
		empty, absent := false, false
		out, err := edit(raw, f.Key[:i+1], false, func(cur json.RawMessage) (json.RawMessage, error) {
			if cur == nil {
				absent = true
				return nil, nil
			}
			t := bytes.TrimSpace(cur)
			if string(t) == "{}" || string(t) == "[]" {
				empty = true
				return nil, nil
			}
			if ms, err := parseObject(t); err == nil && len(ms) == 0 {
				empty = true
				return nil, nil
			}
			var arr []json.RawMessage
			if json.Unmarshal(t, &arr) == nil && len(arr) == 0 {
				empty = true
				return nil, nil
			}
			return cur, nil
		})
		if errors.Is(err, errNotFound) || absent {
			continue
		}
		if err != nil || !empty {
			break
		}
		raw = out
	}
	return raw, nil
}

// makeDir makes path's folder if it does not exist, with an exclusive
// create, and reports whether it did. A folder that appears meanwhile, or a
// link in its place, is someone else's and is never claimed.
func makeDir(path string) (bool, error) {
	parent := filepath.Dir(path)
	if err := os.MkdirAll(filepath.Dir(parent), 0700); err != nil {
		return false, err
	}
	if err := os.Mkdir(parent, 0700); err != nil {
		if os.IsExist(err) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

// removeCreated deletes the file a removed fragment created if nothing but
// an empty object is left in it, then its directory if the fragment created
// that and it is empty. Links and anything with content stay.
func removeCreated(f Fragment) error {
	if !f.CreatedFile {
		return nil
	}
	st, err := os.Lstat(f.Path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil || !st.Mode().IsRegular() {
		return err
	}
	raw, err := os.ReadFile(f.Path)
	if err != nil {
		return err
	}
	if f.Kind == KindTOMLTable {
		if len(bytes.TrimSpace(raw)) != 0 {
			return nil
		}
	} else {
		if ms, err := parseObject(bytes.TrimSpace(raw)); err != nil || len(ms) != 0 {
			return nil
		}
	}
	if err := os.Remove(f.Path); err != nil {
		return err
	}
	if f.CreatedDir {
		dir := filepath.Dir(f.Path)
		if st, err := os.Lstat(dir); err == nil && st.IsDir() {
			if entries, err := os.ReadDir(dir); err == nil && len(entries) == 0 {
				return os.Remove(dir)
			}
		}
	}
	return nil
}

// pruneCreated runs prune again for a removed fragment, after its siblings
// are gone, so a container two fragments created together does not outlive
// both. It changes nothing a user still has content in.
func pruneCreated(f Fragment) error {
	if f.Created == 0 {
		return nil
	}
	path, err := target(f.Path)
	if err != nil {
		return err
	}
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	st, err := os.Stat(path)
	if err != nil {
		return err
	}
	out, err := prune(raw, f)
	if err != nil || bytes.Equal(out, raw) {
		return err
	}
	_, err = writeConfig(path, out, st.Mode().Perm())
	return err
}

// applyFragment writes f into its file, refusing to overwrite or adopt content
// that 5XB did not write. committed reports whether the file may have been
// replaced, even when err is set (the rename can succeed before a sync fails).
// A missing file is published complete and never over another's (publishNew);
// created reports that 5XB's write made it. If another writer creates it
// first, f is applied to that file like any existing one, unclaimed.
func applyFragment(f Fragment) (committed, created bool, err error) {
	if f.Kind == KindTOMLTable {
		return applyTOML(f)
	}
	path, err := target(f.Path)
	if err != nil {
		return false, false, err
	}
	_, statErr := os.Lstat(path)
	raw, mode, err := readConfig(path)
	if err != nil {
		return false, false, err
	}
	out, err := edit(raw, f.Key, true, placeFragment(f))
	if err != nil {
		return false, false, err
	}
	if os.IsNotExist(statErr) {
		data, err := format(out)
		if err != nil {
			return false, false, err
		}
		if created, err := publishNew(path, data, mode); created || err != nil {
			return created, created, err
		}
		if raw, mode, err = readConfig(path); err != nil {
			return false, false, err
		}
		if out, err = edit(raw, f.Key, true, placeFragment(f)); err != nil {
			return false, false, err
		}
	}
	committed, err = writeConfig(path, out, mode)
	return committed, false, err
}

func placeFragment(f Fragment) func(json.RawMessage) (json.RawMessage, error) {
	return func(cur json.RawMessage) (json.RawMessage, error) {
		switch f.Kind {
		case KindJSONMember:
			if cur != nil {
				return nil, fmt.Errorf("%w: %s %v", ErrCollision, f.Path, f.Key)
			}
			return f.Value, nil
		case KindJSONElement:
			var arr []json.RawMessage
			if cur != nil {
				if err := json.Unmarshal(cur, &arr); err != nil {
					return nil, fmt.Errorf("%s %v is not an array", f.Path, f.Key)
				}
			}
			for _, el := range arr {
				if h, err := canonical(el); err == nil && h == f.SHA256 {
					return nil, fmt.Errorf("%w: %s %v", ErrCollision, f.Path, f.Key)
				}
			}
			return json.Marshal(append(arr, f.Value))
		}
		return nil, fmt.Errorf("unknown fragment kind %q", f.Kind)
	}
}

// removeFragment deletes f only where its content still matches, reporting
// FragmentRemoved, FragmentEdited or FragmentMissing.
func removeFragment(f Fragment) (string, error) {
	if f.Kind == KindTOMLTable {
		return removeTOML(f)
	}
	path, err := target(f.Path)
	if err != nil {
		return "", err
	}
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return FragmentMissing, nil
	}
	if err != nil {
		return "", err
	}
	st, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	outcome := FragmentMissing
	out, err := edit(raw, f.Key, false, func(cur json.RawMessage) (json.RawMessage, error) {
		if cur == nil {
			return nil, nil
		}
		switch f.Kind {
		case KindJSONMember:
			if h, err := canonical(cur); err == nil && h == f.SHA256 {
				outcome = FragmentRemoved
				return nil, nil
			}
			outcome = FragmentEdited
			return cur, nil
		case KindJSONElement:
			var arr []json.RawMessage
			if json.Unmarshal(cur, &arr) != nil {
				outcome = FragmentEdited
				return cur, nil
			}
			for i, el := range arr {
				if h, err := canonical(el); err == nil && h == f.SHA256 {
					outcome = FragmentRemoved
					return json.Marshal(append(arr[:i], arr[i+1:]...))
				}
			}
			return cur, nil
		}
		return nil, fmt.Errorf("unknown fragment kind %q", f.Kind)
	})
	if errors.Is(err, errNotFound) {
		return FragmentMissing, nil
	}
	if err != nil {
		return "", err
	}
	if outcome != FragmentRemoved {
		return outcome, nil
	}
	if out, err = prune(out, f); err != nil {
		return "", err
	}
	if _, err := writeConfig(path, out, st.Mode().Perm()); err != nil {
		return "", err
	}
	return outcome, nil
}
