// Package assignment ties an agent app in a project folder to a number. The
// manifest ~/.5xb/assignments.json is the only assignment authority: each
// change is one atomic replacement under the assignment lock, and every
// component asks Authorize before admitting new work. It holds no
// credentials and changes no number's identity or processed cursors.
package assignment

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/alpenlogic/number-five/internal/address"
	"github.com/alpenlogic/number-five/internal/dataroot"
)

// Lifecycle states. Only an active assignment authorizes anything.
const (
	Pending  = "pending"
	Active   = "active"
	Revoking = "revoking"
	Removed  = "removed"
)

const (
	manifestFile = "assignments.json"
	lockFile     = ".assign.lock"
	version      = 1
)

var (
	apps   = map[string]bool{"claude": true, "codex": true}
	modes  = map[string]bool{"exclusive": true, "shared": true}
	rings  = map[string]bool{"waiter": true, "channel": true, "codex": true, "none": true}
	labels = func(s string) bool {
		return s != "" && len(s) <= 64 && strings.IndexFunc(s, func(r rune) bool {
			return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' || r == '.')
		}) < 0
	}
)

type Assignment struct {
	ID          string     `json:"id"`
	Generation  uint64     `json:"generation"`
	VN          string     `json:"vn"`
	ServiceURL  string     `json:"serviceURL"`
	App         string     `json:"app"`
	Project     string     `json:"project"`
	StateDir    string     `json:"stateDir"`
	Label       string     `json:"label"`
	SessionMode string     `json:"sessionMode"`
	Ring        string     `json:"ring"`
	State       string     `json:"state"`
	Fragments   []Fragment `json:"fragments"`
	CreatedAt   time.Time  `json:"createdAt"`
	UpdatedAt   time.Time  `json:"updatedAt"`
}

// live assignments hold their number: one per VN.
func (a Assignment) live() bool { return a.State != Removed }

type Manifest struct {
	Version     int          `json:"version"`
	Assignments []Assignment `json:"assignments"`
}

func (m *Manifest) find(id string) *Assignment {
	for i := range m.Assignments {
		if m.Assignments[i].ID == id {
			return &m.Assignments[i]
		}
	}
	return nil
}

// Store is one holder's assignment directory, normally ~/.5xb.
type Store struct {
	root string
	now  func() time.Time
}

// Open names the directory without creating or changing anything, so a
// read-only caller (list, Authorize) leaves no trace.
func Open(root string) (*Store, error) {
	if root == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return nil, err
		}
		root = dataroot.Home(home)
	}
	root, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	if err := dataroot.CheckRoot(root); err != nil {
		return nil, err
	}
	return &Store{root: root, now: time.Now}, nil
}

// NumberDir is a number's private state directory, keyed by its full identity.
func (s *Store) NumberDir(vn string) (string, error) {
	sw, sub, ok := address.ParseVN(vn)
	if !ok {
		return "", errors.New("not a canonical VN")
	}
	return filepath.Join(s.root, "numbers", sw, sub), nil
}

var errManifest = errors.New("invalid assignments manifest; refusing to use or reset it")

// private reports whether path is ours and closed to other users.
func private(st os.FileInfo) bool {
	sys, ok := st.Sys().(*syscall.Stat_t)
	return ok && int(sys.Uid) == os.Getuid() && st.Mode().Perm()&0077 == 0
}

// Load reads the manifest without locking (writers replace it atomically) and
// checks that it is private and internally consistent before trusting it.
func (s *Store) Load() (Manifest, error) {
	path := filepath.Join(s.root, manifestFile)
	st, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return Manifest{Version: version}, nil
	}
	if err != nil {
		return Manifest{}, err
	}
	dir, err := os.Lstat(s.root)
	if err != nil || !dir.IsDir() || !private(dir) || !st.Mode().IsRegular() || !private(st) || st.Size() > 8<<20 {
		return Manifest{}, errors.New("the assignments manifest or its directory is not private to this user")
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return Manifest{}, err
	}
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	var m Manifest
	if d.Decode(&m) != nil || m.Version != version || d.Decode(&struct{}{}) != io.EOF {
		return Manifest{}, errManifest
	}
	if err := m.check(); err != nil {
		return Manifest{}, err
	}
	return m, nil
}

var (
	states         = map[string]bool{Pending: true, Active: true, Revoking: true, Removed: true}
	fragmentStates = map[string]bool{FragmentPlanned: true, FragmentApplying: true, FragmentApplied: true, FragmentRemoved: true,
		FragmentEdited: true, FragmentMissing: true, FragmentUncertain: true}
)

// check enforces the manifest invariants every writer maintains.
func (m Manifest) check() error {
	ids := map[string]bool{}
	live := map[string]bool{}
	for _, a := range m.Assignments {
		origin, err := ServiceOrigin(a.ServiceURL)
		if !address.ValidSubscriber(a.ID) || ids[a.ID] || a.Generation == 0 || !address.ValidVN(a.VN) || err != nil || origin != a.ServiceURL ||
			!apps[a.App] || !modes[a.SessionMode] || !rings[a.Ring] || !labels(a.Label) || !states[a.State] ||
			!filepath.IsAbs(a.Project) || filepath.Clean(a.Project) != a.Project || !filepath.IsAbs(a.StateDir) {
			return errManifest
		}
		ids[a.ID] = true
		if a.live() {
			if live[a.VN] {
				return errManifest
			}
			live[a.VN] = true
		}
		for _, f := range a.Fragments {
			if !fragmentKind(f.Kind) || !filepath.IsAbs(f.Path) || len(f.Key) == 0 ||
				len(f.SHA256) != 64 || !fragmentStates[f.State] || f.Created < 0 || f.Created > len(f.Key) {
				return errManifest
			}
			if h, err := canonical(f.Value); err != nil || h != f.SHA256 {
				return errManifest
			}
			if f.Kind == KindTOMLTable {
				if f.Created != 0 {
					return errManifest
				}
				if _, err := tomlBlock(f); err != nil {
					return errManifest
				}
			}
		}
	}
	return nil
}

func (s *Store) save(m Manifest) error {
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	_, err = writeAtomic(filepath.Join(s.root, manifestFile), append(b, '\n'), 0600)
	return err
}

// locked runs fn on the current manifest under the assignment lock.
func (s *Store) locked(fn func(*Manifest) error) error {
	// Validate the root itself before creating or chmodding anything, so a
	// symlinked or foreign root never has its target's mode changed.
	st, err := os.Lstat(s.root)
	if os.IsNotExist(err) {
		if err := os.MkdirAll(filepath.Dir(s.root), 0700); err != nil {
			return err
		}
		if err := os.Mkdir(s.root, 0700); err != nil && !os.IsExist(err) {
			return err
		}
		st, err = os.Lstat(s.root)
	}
	if err != nil {
		return err
	}
	if !st.IsDir() || st.Mode()&os.ModeSymlink != 0 {
		return errors.New("the assignment directory must be a real directory, not a symlink")
	}
	if sys, ok := st.Sys().(*syscall.Stat_t); !ok || int(sys.Uid) != os.Getuid() {
		return errors.New("the assignment directory belongs to another user")
	}
	if err := os.Chmod(s.root, 0700); err != nil {
		return err
	}
	fd, err := syscall.Open(filepath.Join(s.root, lockFile), syscall.O_CREAT|syscall.O_RDWR|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return errors.New("cannot open the assignment lock")
	}
	lock := os.NewFile(uintptr(fd), lockFile)
	defer lock.Close()
	if err := syscall.Flock(fd, syscall.LOCK_EX); err != nil {
		return err
	}
	m, err := s.Load()
	if err != nil {
		return err
	}
	return fn(&m)
}

// syncDir is replaced in tests to simulate a failure after the rename.
var syncDir = func(d *os.File) error { return d.Sync() }

// writeAtomic replaces path with data in one rename, synced, so a reader sees
// the old or the new file and never a partial one. committed reports whether
// the rename happened, so a later sync error is not mistaken for "no change".
func writeAtomic(path string, data []byte, mode os.FileMode) (committed bool, err error) {
	if st, err := os.Lstat(path); err == nil && !st.Mode().IsRegular() {
		return false, fmt.Errorf("%s is not a regular file", path)
	}
	dir := filepath.Dir(path)
	tmp, err := stage(dir, data, mode)
	if err != nil {
		return false, err
	}
	defer os.Remove(tmp)
	if err := os.Rename(tmp, path); err != nil {
		return false, err
	}
	return true, syncPath(dir)
}

// publishNew writes data as a new file at path and never replaces one: the
// complete file is prepared privately beside it and linked into place, so no
// reader sees it partial. created is false, with no error, when something is
// already there; committed semantics match writeAtomic.
func publishNew(path string, data []byte, mode os.FileMode) (created bool, err error) {
	dir := filepath.Dir(path)
	tmp, err := stage(dir, data, mode)
	if err != nil {
		return false, err
	}
	defer os.Remove(tmp)
	if err := os.Link(tmp, path); err != nil {
		if os.IsExist(err) {
			return false, nil
		}
		return false, err
	}
	return true, syncPath(dir)
}

// stage writes data, synced, to a new private file in dir and returns its name.
func stage(dir string, data []byte, mode os.FileMode) (string, error) {
	f, err := os.CreateTemp(dir, ".5xb-write-")
	if err != nil {
		return "", err
	}
	_, err = f.Write(data)
	if err == nil {
		err = f.Chmod(mode)
	}
	if err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err != nil {
		os.Remove(f.Name())
		return "", err
	}
	return f.Name(), nil
}

func syncPath(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	return errors.Join(syncDir(d), d.Close())
}
