package assignment

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/alpenlogic/number-five/internal/address"
)

// The trust list (§11 Names and trust) is a separate file beside the
// manifest, written under the same lock. Keeping it out of the manifest means
// an unreadable trust list only withholds text; it never fences an
// assignment, and older processes reading the manifest are unaffected.
const (
	trustFile    = "trust.json"
	maxTrustSize = 4 << 20 // readers refuse anything larger; writers never produce it
)

// TrustFile is the holder's trust and naming record.
type TrustFile struct {
	Version int `json:"version"`
	// OwnNumbers lets the holder's own numbers trust each other. Off by default.
	OwnNumbers  bool                    `json:"ownNumbers"`
	Names       map[string]string       `json:"names,omitempty"`
	Assignments map[string]TrustEntries `json:"assignments,omitempty"`
}

// TrustEntries is one assignment's list. Distrusted records explicit removals,
// which outrank the own-numbers opt-in.
type TrustEntries struct {
	Trusted    []string `json:"trusted,omitempty"`
	Distrusted []string `json:"distrusted,omitempty"`
}

var errTrustFile = errors.New("invalid trust list; nothing is trusted until it is fixed")

// ValidName reports whether a holder-written name can be shown to an agent:
// 1 to 64 characters, no control characters or markup.
func ValidName(s string) bool {
	if s == "" || utf8.RuneCountInString(s) > 64 || !utf8.ValidString(s) || strings.TrimSpace(s) != s {
		return false
	}
	return strings.IndexFunc(s, func(r rune) bool {
		return !unicode.IsPrint(r) || strings.ContainsRune(`<>"&`, r)
	}) < 0
}

func (t TrustFile) check() error {
	if t.Version != version {
		return errTrustFile
	}
	for vn, name := range t.Names {
		if !address.ValidVN(vn) || !ValidName(name) {
			return errTrustFile
		}
	}
	for id, e := range t.Assignments {
		if !address.ValidSubscriber(id) {
			return errTrustFile
		}
		for _, vn := range append(slices.Clone(e.Trusted), e.Distrusted...) {
			if !address.ValidVN(vn) {
				return errTrustFile
			}
		}
	}
	return nil
}

// LoadTrust reads the trust list without locking (writers replace it
// atomically). A missing file is an empty list.
func (s *Store) LoadTrust() (TrustFile, error) {
	path := filepath.Join(s.root, trustFile)
	st, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return TrustFile{Version: version}, nil
	}
	if err != nil {
		return TrustFile{}, err
	}
	dir, err := os.Lstat(s.root)
	if err != nil || !dir.IsDir() || !private(dir) || !st.Mode().IsRegular() || !private(st) || st.Size() > maxTrustSize {
		return TrustFile{}, errors.New("the trust list or its directory is not private to this user")
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return TrustFile{}, err
	}
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	var t TrustFile
	if d.Decode(&t) != nil || d.Decode(&struct{}{}) != io.EOF {
		return TrustFile{}, errTrustFile
	}
	if err := t.check(); err != nil {
		return TrustFile{}, err
	}
	return t, nil
}

// Trust is one assignment's view: who is trusted and what each number is called.
type Trust struct {
	self    string
	file    TrustFile
	entries TrustEntries
	own     map[string]bool
	labels  map[string]string
}

// TrustFor reads the trust list for assignment id as it stands now. On error
// the caller must treat every number as untrusted.
func (s *Store) TrustFor(id string) (Trust, error) {
	m, err := s.Load()
	if err != nil {
		return Trust{}, err
	}
	a := m.find(id)
	if a == nil {
		return Trust{}, ErrNotFound
	}
	t, err := s.LoadTrust()
	if err != nil {
		return Trust{}, err
	}
	return s.view(m, t, *a), nil
}

func (s *Store) view(m Manifest, t TrustFile, a Assignment) Trust {
	v := Trust{self: a.VN, file: t, entries: t.Assignments[a.ID], own: s.ownNumbers(m), labels: map[string]string{}}
	for _, b := range m.Assignments {
		if b.live() {
			v.labels[b.VN] = b.Label
		}
	}
	return v
}

// ownNumbers is every number the holder has assigned or keeps enrolled in
// the store. Only directory names are read, never credentials.
func (s *Store) ownNumbers(m Manifest) map[string]bool {
	own := map[string]bool{}
	for _, a := range m.Assignments {
		own[a.VN] = true
	}
	switches, _ := os.ReadDir(filepath.Join(s.root, "numbers"))
	for _, sw := range switches {
		subs, _ := os.ReadDir(filepath.Join(s.root, "numbers", sw.Name()))
		for _, sub := range subs {
			if vn := sw.Name() + ":" + sub.Name(); sub.IsDir() && address.ValidVN(vn) {
				own[vn] = true
			}
		}
	}
	return own
}

// Trusted reports whether vn's text may be pushed to the agent: an explicit
// removal wins, then an explicit trust, then the own-numbers opt-in.
func (t Trust) Trusted(vn string) bool {
	switch {
	case vn == "" || vn == t.self || slices.Contains(t.entries.Distrusted, vn):
		return false
	case slices.Contains(t.entries.Trusted, vn):
		return true
	}
	return t.file.OwnNumbers && t.own[vn]
}

// Name is the holder-written name for vn, or "": a name given with
// 5xb-vn-trust, else the label of the holder's own assignment.
func (t Trust) Name(vn string) string {
	if n := t.file.Names[vn]; n != "" {
		return n
	}
	return t.labels[vn]
}

// Display shows vn as "Name (VN)", or the VN alone when it has no name.
func (t Trust) Display(vn string) string {
	if n := t.Name(vn); n != "" {
		return n + " (" + vn + ")"
	}
	return vn
}

// OwnNumbers reports whether the holder-wide opt-in is on.
func (t Trust) OwnNumbers() bool { return t.file.OwnNumbers }

// List is every number Trusted accepts, sorted.
func (t Trust) List() []string {
	set := map[string]bool{}
	for _, vn := range t.entries.Trusted {
		set[vn] = true
	}
	if t.file.OwnNumbers {
		for vn := range t.own {
			set[vn] = true
		}
	}
	var out []string
	for vn := range set {
		if t.Trusted(vn) {
			out = append(out, vn)
		}
	}
	sort.Strings(out)
	return out
}

// TrustedSet is what a ring or waiter reads before each announcement:
// TrustFor(id).List() as a set, and every holder-written name by VN.
func (s *Store) TrustedSet(id string) (map[string]bool, map[string]string, error) {
	t, err := s.TrustFor(id)
	if err != nil {
		return nil, nil, err
	}
	set := map[string]bool{}
	for _, vn := range t.List() {
		set[vn] = true
	}
	names := map[string]string{}
	for vn := range t.labels {
		names[vn] = t.Name(vn)
	}
	for vn := range t.file.Names {
		names[vn] = t.Name(vn)
	}
	return set, names, nil
}

// Explicit reports whether vn was trusted by name rather than by the opt-in.
func (t Trust) Explicit(vn string) bool { return slices.Contains(t.entries.Trusted, vn) }

// updateTrust changes the trust list under the assignment lock.
func (s *Store) updateTrust(fn func(m *Manifest, t *TrustFile) error) error {
	return s.locked(func(m *Manifest) error {
		t, err := s.LoadTrust()
		if err != nil {
			return err
		}
		if err := fn(m, &t); err != nil {
			return err
		}
		if err := t.check(); err != nil {
			return err
		}
		b, err := json.MarshalIndent(t, "", "  ")
		if err != nil {
			return err
		}
		if b = append(b, '\n'); len(b) > maxTrustSize {
			return errors.New("the trust list would be too large to read back; nothing was changed")
		}
		_, err = writeAtomic(filepath.Join(s.root, trustFile), b, 0600)
		return err
	})
}

func liveAssignment(m *Manifest, id string) (*Assignment, error) {
	a := m.find(id)
	if a == nil || !a.live() {
		return nil, ErrNotFound
	}
	return a, nil
}

// AddTrust trusts vn for assignment id from the next ring on, cancelling any
// earlier removal, and names it when name is not empty.
func (s *Store) AddTrust(id, vn, name string) error {
	if !address.ValidVN(vn) {
		return errors.New("not a canonical VN")
	}
	if name != "" && !ValidName(name) {
		return errors.New("a name is 1 to 64 printable characters, without < > \" or &, and no leading or trailing spaces")
	}
	return s.updateTrust(func(m *Manifest, t *TrustFile) error {
		a, err := liveAssignment(m, id)
		if err != nil {
			return err
		}
		if vn == a.VN {
			return errors.New("a number does not need to trust itself")
		}
		if t.Assignments == nil {
			t.Assignments = map[string]TrustEntries{}
		}
		e := t.Assignments[id]
		e.Distrusted = slices.DeleteFunc(e.Distrusted, func(v string) bool { return v == vn })
		if !slices.Contains(e.Trusted, vn) {
			e.Trusted = append(e.Trusted, vn)
		}
		t.Assignments[id] = e
		if name != "" {
			if t.Names == nil {
				t.Names = map[string]string{}
			}
			t.Names[vn] = name
		}
		return nil
	})
}

// RemoveTrust un-trusts vn for assignment id from the next ring on. The
// removal is recorded, so it stays in force while the own-numbers opt-in is
// on. Text already delivered cannot be recalled.
func (s *Store) RemoveTrust(id, vn string) error {
	if !address.ValidVN(vn) {
		return errors.New("not a canonical VN")
	}
	return s.updateTrust(func(m *Manifest, t *TrustFile) error {
		if _, err := liveAssignment(m, id); err != nil {
			return err
		}
		if t.Assignments == nil {
			t.Assignments = map[string]TrustEntries{}
		}
		e := t.Assignments[id]
		e.Trusted = slices.DeleteFunc(e.Trusted, func(v string) bool { return v == vn })
		if !slices.Contains(e.Distrusted, vn) {
			e.Distrusted = append(e.Distrusted, vn)
		}
		t.Assignments[id] = e
		return nil
	})
}

// SetOwnNumbers turns the holder-wide own-numbers opt-in on or off.
func (s *Store) SetOwnNumbers(on bool) error {
	return s.updateTrust(func(_ *Manifest, t *TrustFile) error {
		t.OwnNumbers = on
		return nil
	})
}
