// Package agentsession stores private, host-side registration and position
// metadata. It never reads number credentials, calls a switch, invokes a model,
// or treats a helper process as evidence that a chat is available. The one
// inference it makes from processes runs the other way: a holder none of whose
// component locks is held any more has hung up (ReclaimLease). Host adapters
// must supply authoritative assignment checks and actual session identity.
package agentsession

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/alpenlogic/number-five/internal/address"
)

var (
	ErrInvalid     = errors.New("invalid session metadata")
	ErrUnsafe      = errors.New("unsafe private session state")
	ErrState       = errors.New("session state unavailable or corrupt")
	ErrStale       = errors.New("stale session registration")
	ErrInUse       = errors.New("session component or exclusive number in use")
	ErrLimit       = errors.New("session registration limit reached")
	ErrExpired     = errors.New("exclusive lease expired")
	ErrConflict    = errors.New("exclusive lease changed")
	ErrUnavailable = errors.New("host session availability unknown")
	ErrRegression  = errors.New("session positions cannot move backwards")
)

// Binding is an expected assignment, never an alternate assignment authority.
// Directory must come from that assignment's recorded number state directory.
type Binding struct {
	AssignmentID string `json:"assignmentId"`
	Generation   uint64 `json:"generation"`
	VN           string `json:"vn"`
	ServiceURL   string `json:"serviceURL"`
	App          string `json:"app"`
	Project      string `json:"project"`
}

type Config struct {
	Directory string
	Binding   Binding
	// Authorize must reread the authoritative manifest, require this exact
	// active assignment, and return an error on an outage. It must do no network
	// work. Session locks are held while it runs. It must not call this Store.
	Authorize   func(Binding) error
	Now         func() time.Time
	MaxSessions int // zero selects 8; a full registry refuses a new session
}

type Store struct{ cfg Config }

// Open prepares private session metadata below an existing private number
// directory. It neither reads nor rewrites identity.json or legacy cursors.
func Open(cfg Config) (*Store, error) {
	if cfg.Authorize == nil || !validBinding(cfg.Binding) || cfg.Directory == "" {
		return nil, ErrInvalid
	}
	abs, err := filepath.Abs(cfg.Directory)
	if err != nil || privateDir(abs, false) != nil {
		return nil, ErrUnsafe
	}
	cfg.Directory, err = filepath.EvalSymlinks(abs)
	if err != nil {
		return nil, ErrUnsafe
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.MaxSessions == 0 {
		cfg.MaxSessions = 8
	}
	if cfg.MaxSessions < 1 || cfg.MaxSessions > 1024 {
		return nil, ErrInvalid
	}
	if err := cfg.Authorize(cfg.Binding); err != nil {
		return nil, err
	}
	s := &Store{cfg: cfg}
	if err := privateDir(filepath.Join(cfg.Directory, "sessions"), true); err != nil {
		return nil, err
	}
	return s, nil
}

func validText(s string, max int) bool {
	if s == "" || len(s) > max || !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}

func validBinding(b Binding) bool {
	if !address.ValidSubscriber(b.AssignmentID) || b.Generation == 0 || !address.ValidVN(b.VN) ||
		(b.App != "claude" && b.App != "codex") || !filepath.IsAbs(b.Project) ||
		!validText(b.Project, 4096) || filepath.Clean(b.Project) != b.Project {
		return false
	}
	p, err := filepath.EvalSymlinks(b.Project)
	if err != nil || p != b.Project {
		return false
	}
	u, err := url.Parse(b.ServiceURL)
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery ||
		u.Fragment != "" || u.Path != "" || (u.Scheme != "http" && u.Scheme != "https") {
		return false
	}
	if u.Scheme == "http" && u.Hostname() != "localhost" {
		ip := net.ParseIP(u.Hostname())
		if ip == nil || !ip.IsLoopback() {
			return false
		}
	}
	return true
}

func (s *Store) base() string {
	return filepath.Join(s.cfg.Directory, "sessions", s.cfg.Binding.AssignmentID+"."+strconv.FormatUint(s.cfg.Binding.Generation, 10))
}

// Key uses length-delimited JSON, not an ambiguous app+ID concatenation.
func Key(app, sessionID string) string {
	b, _ := json.Marshal([2]string{app, sessionID})
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

func (s *Store) sessionDir(id string) string {
	return filepath.Join(s.base(), Key(s.cfg.Binding.App, id))
}
func (s *Store) incarnation(id string, gen uint64) string {
	return filepath.Join(s.sessionDir(id), "incarnations", strconv.FormatUint(gen, 10))
}

// locked serializes all admission, state changes and component-lock creation,
// including callers in separate processes. Lock inodes are never removed.
func (s *Store) locked(fn func() error) error {
	if err := privateDir(s.cfg.Directory, false); err != nil {
		return err
	}
	f, err := openPrivate(filepath.Join(s.cfg.Directory, ".sessions.lock"), syscall.O_RDWR|syscall.O_CREAT)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		return ErrState
	}
	defer syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	if err := s.cfg.Authorize(s.cfg.Binding); err != nil {
		return err
	}
	if err := privateDir(filepath.Join(s.cfg.Directory, "sessions"), false); err != nil {
		return err
	}
	return fn()
}

func privateDir(path string, create bool) error {
	st, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) && create {
		if err = os.Mkdir(path, 0700); err != nil && !errors.Is(err, fs.ErrExist) {
			return ErrState
		}
		st, err = os.Lstat(path)
	}
	if err != nil {
		return ErrState
	}
	stat, ok := st.Sys().(*syscall.Stat_t)
	if !st.IsDir() || st.Mode()&os.ModeSymlink != 0 || st.Mode().Perm()&0077 != 0 || !ok || int(stat.Uid) != os.Getuid() {
		return ErrUnsafe
	}
	return nil
}

func openPrivate(path string, flags int) (*os.File, error) {
	fd, err := syscall.Open(path, flags|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0600)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, fs.ErrNotExist
		}
		return nil, ErrUnsafe
	}
	f := os.NewFile(uintptr(fd), "private-session-state")
	st, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, ErrState
	}
	stat, ok := st.Sys().(*syscall.Stat_t)
	if !st.Mode().IsRegular() || st.Mode().Perm()&0077 != 0 || !ok || int(stat.Uid) != os.Getuid() {
		f.Close()
		return nil, ErrUnsafe
	}
	return f, nil
}

const maxStateBytes = 1 << 20

func readJSON(path string, out any) error {
	f, err := openPrivate(path, syscall.O_RDONLY)
	if err != nil {
		return err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxStateBytes+1))
	if err != nil || len(data) > maxStateBytes {
		return ErrState
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if d.Decode(out) != nil || d.Decode(&struct{}{}) != io.EOF {
		return ErrState
	}
	return nil
}

func writeJSON(path string, v any) error {
	if st, err := os.Lstat(path); err == nil {
		if !st.Mode().IsRegular() {
			return ErrUnsafe
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return ErrState
	}
	data, err := json.Marshal(v)
	if err != nil || len(data) > maxStateBytes {
		return ErrState
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".session-write-")
	if err != nil {
		return ErrState
	}
	defer os.Remove(f.Name())
	_, err = f.Write(append(data, '\n'))
	if err == nil {
		err = f.Sync()
	}
	err = errors.Join(err, f.Close())
	if err != nil || os.Rename(f.Name(), path) != nil {
		return ErrState
	}
	d, err := os.Open(filepath.Dir(path))
	if err != nil {
		return ErrState
	}
	err = errors.Join(d.Sync(), d.Close())
	if err != nil {
		return ErrState
	}
	return nil
}

// ComponentLock releases only its own open file description. Closing an old
// incarnation's lock cannot release a replacement component's lock.
type ComponentLock struct {
	file *os.File
	once sync.Once
	err  error
}

func (l *ComponentLock) Close() error {
	l.once.Do(func() { l.err = l.file.Close() })
	return l.err
}

func (s *Store) AcquireComponent(h Handle, component string) (*ComponentLock, error) {
	if component != "mcp" && component != "wait" && component != "adapter" {
		return nil, ErrInvalid
	}
	var result *ComponentLock
	err := s.locked(func() error {
		if _, err := s.check(h, false); err != nil {
			return err
		}
		f, err := openPrivate(filepath.Join(h.Directory, component+".lock"), syscall.O_RDWR|syscall.O_CREAT)
		if err != nil {
			return err
		}
		if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
			f.Close()
			return ErrInUse
		}
		result = &ComponentLock{file: f}
		return nil
	})
	return result, err
}

func next(n uint64) (uint64, error) {
	if n == ^uint64(0) {
		return 0, ErrState
	}
	return n + 1, nil
}

func validKey(s string) bool {
	if len(s) != 64 || s != strings.ToLower(s) {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}
