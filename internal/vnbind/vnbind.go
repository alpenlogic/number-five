// Package vnbind connects one running component (a host hook, 5xb-wait
// or 5xb-mcp) to an assignment and its chat registration. The manifest
// stays the only assignment authority: every guard re-reads it, then checks
// the chat's registration and, for an exclusive number, its lease.
package vnbind

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"github.com/alpenlogic/number-five/internal/agentsession"
	"github.com/alpenlogic/number-five/internal/assignment"
)

// ErrNotRegistered means this chat has no registration for the assignment
// yet, usually because its start hook has not run.
var ErrNotRegistered = errors.New("this chat is not registered for the number (its start hook has not run)")

// ErrNotHolder means another chat holds this exclusive number.
var ErrNotHolder = errors.New("another chat holds this exclusive number")

// Binding is an open assignment with its session store.
type Binding struct {
	Assignments *assignment.Store
	Record      assignment.Assignment
	Sessions    *agentsession.Store
}

func (b *Binding) expected() agentsession.Binding {
	r := b.Record
	return agentsession.Binding{AssignmentID: r.ID, Generation: r.Generation, VN: r.VN, ServiceURL: r.ServiceURL, App: r.App, Project: r.Project}
}

// Open loads assignment id at generation gen from root, which must be
// active, and opens its session store under the number's state directory.
func Open(root, id string, gen uint64) (*Binding, error) {
	st, err := assignment.Open(root)
	if err != nil {
		return nil, err
	}
	rec, err := st.Get(id)
	if err != nil {
		return nil, err
	}
	if err := st.Authorize(id, gen, rec.VN, rec.ServiceURL, rec.App, rec.Project); err != nil {
		return nil, err
	}
	b := &Binding{Assignments: st, Record: rec}
	b.Sessions, err = agentsession.Open(agentsession.Config{Directory: rec.StateDir, Binding: b.expected(),
		Authorize: func(x agentsession.Binding) error {
			return st.Authorize(x.AssignmentID, x.Generation, x.VN, x.ServiceURL, x.App, x.Project)
		}})
	if err != nil {
		return nil, err
	}
	return b, nil
}

// Exclusive reports whether one chat at a time may hold the number.
func (b *Binding) Exclusive() bool { return b.Record.SessionMode == "exclusive" }

// Registration is what a start hook records for its chat, so the end hook
// and the chat's components can name the same incarnation later.
type Registration struct {
	Root   string              `json:"root"`
	Handle agentsession.Handle `json:"handle"`
	Lease  uint64              `json:"lease,omitempty"`
	// Host identifies the host process whose start hook made this
	// registration. Ambiguous is set for good once the chat has started more
	// than once (a resume, a replacement or a failed start) or any end has
	// arrived: from then on no end can be tied to one start, so ends retire
	// nothing and 5xb-vn-release frees the number.
	Host      string `json:"host,omitempty"`
	Ambiguous bool   `json:"ambiguous,omitempty"`
}

// CountStart makes r, whose Handle is already set, the registration of a
// start from host. Any earlier registration of the chat makes it ambiguous,
// as does a handle the session store issued before (a later attachment or
// generation), even if a crashed hook never saved that earlier copy.
func (r *Registration) CountStart(prev Registration, host string) {
	r.Host = host
	r.Ambiguous = prev.Ambiguous || prev.Host != "" || prev.Handle.SessionID != "" ||
		r.Handle.Attachment > 1 || r.Handle.Generation > 1
}

// CountEnd records an end from host and reports whether it is correlated to
// r: the chat's only start was host's and no end came before. Every end
// leaves r ambiguous, so a repeated or stale end never matches later.
func (r *Registration) CountEnd(host string) bool {
	correlated := !r.Ambiguous && host != "" && r.Host == host
	r.Ambiguous = true
	return correlated
}

// Locked runs fn while holding the chat's registration lock, so a start
// hook's attach and save, or an end hook's load and retire, are not
// interleaved with another hook for the same chat.
func (b *Binding) Locked(sessionID string, fn func() error) error {
	dir, err := b.chatDir(true)
	if err != nil {
		return err
	}
	f, err := openPrivate(filepath.Join(dir, agentsession.Key(b.Record.App, sessionID)+".lock"), syscall.O_RDWR|syscall.O_CREAT)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	defer syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	return fn()
}

// chatDir returns the chat registrations directory for this assignment
// generation, each level created private and refused if it is a link, shared,
// or someone else's. The root itself is checked by the assignment store.
func (b *Binding) chatDir(create bool) (string, error) {
	dir := b.Assignments.Root()
	for _, name := range []string{"chats", b.Record.ID + "." + strconv.FormatUint(b.Record.Generation, 10)} {
		dir = filepath.Join(dir, name)
		if err := privateDir(dir, create); err != nil {
			return "", err
		}
	}
	return dir, nil
}

func privateDir(path string, create bool) error {
	st, err := os.Lstat(path)
	if os.IsNotExist(err) && create {
		if err = os.Mkdir(path, 0700); err != nil && !os.IsExist(err) {
			return err
		}
		st, err = os.Lstat(path)
	}
	if err != nil {
		return err
	}
	if sys, ok := st.Sys().(*syscall.Stat_t); !st.IsDir() || st.Mode()&os.ModeSymlink != 0 || st.Mode().Perm()&0077 != 0 || !ok || int(sys.Uid) != os.Getuid() {
		return fmt.Errorf("%s is not a private directory of this user", path)
	}
	return nil
}

// openPrivate opens a file without following a link and refuses one that is
// not a regular file private to this user.
func openPrivate(path string, flags int) (*os.File, error) {
	fd, err := syscall.Open(path, flags|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0600)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	f := os.NewFile(uintptr(fd), path)
	st, err := f.Stat()
	if err == nil {
		if sys, ok := st.Sys().(*syscall.Stat_t); !st.Mode().IsRegular() || st.Mode().Perm()&0077 != 0 || !ok || int(sys.Uid) != os.Getuid() {
			err = fmt.Errorf("%s is not a private file of this user", path)
		}
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

// Save records the chat's registration privately (0600 under 0700
// directories it has checked), replacing the previous one atomically.
func (b *Binding) Save(r Registration) error {
	dir, err := b.chatDir(true)
	if err != nil {
		return err
	}
	data, err := json.Marshal(r)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".chat-write-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	if err = errors.Join(err, f.Sync(), f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), filepath.Join(dir, agentsession.Key(b.Record.App, r.Handle.SessionID)+".json"))
}

const maxRegistration = 1 << 16

// Load reads the registration a start hook saved for sessionID, strictly: one
// bounded JSON document with no unknown fields, from a private file.
func (b *Binding) Load(sessionID string) (Registration, error) {
	var r Registration
	dir, err := b.chatDir(false)
	if os.IsNotExist(err) {
		return r, ErrNotRegistered
	}
	if err != nil {
		return r, err
	}
	r, err = b.read(filepath.Join(dir, agentsession.Key(b.Record.App, sessionID)+".json"))
	if errors.Is(err, fs.ErrNotExist) {
		return r, ErrNotRegistered
	}
	if err == nil && r.Handle.SessionID != sessionID {
		return Registration{}, errors.New("unreadable chat registration")
	}
	return r, err
}

func (b *Binding) read(path string) (Registration, error) {
	var r Registration
	f, err := openPrivate(path, syscall.O_RDONLY)
	if err != nil {
		return r, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxRegistration+1))
	if err != nil {
		return r, err
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if len(data) > maxRegistration || d.Decode(&r) != nil || d.Decode(&struct{}{}) != io.EOF || r.Handle.Binding != b.expected() {
		return Registration{}, errors.New("unreadable chat registration")
	}
	return r, nil
}

// Registrations lists every saved chat registration for this assignment
// generation, with the same checks as Load.
func (b *Binding) Registrations() ([]Registration, error) {
	dir, err := b.chatDir(false)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var out []Registration
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".json") || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		r, err := b.read(filepath.Join(dir, e.Name()))
		if err != nil {
			return nil, err
		}
		if agentsession.Key(b.Record.App, r.Handle.SessionID)+".json" != e.Name() {
			return nil, errors.New("unreadable chat registration")
		}
		out = append(out, r)
	}
	return out, nil
}

// Guard admits new work for this chat only while the assignment is active at
// its generation, cwd is inside the project, the chat's registration is
// current and, for an exclusive number, the chat still holds the lease.
func (b *Binding) Guard(r Registration, cwd string) error {
	if b.Record.App == "codex" {
		if err := b.Assignments.Authorize(b.Record.ID, b.Record.Generation, b.Record.VN, b.Record.ServiceURL, b.Record.App, b.Record.Project); err != nil {
			return err
		}
		return errors.New("Codex exact-chat attribution is unverified; this adapter does not authorize tools, polling or delivery")
	}
	return b.guard(r, cwd)
}

// GuardBoundThread is Guard for the experimental Codex runtime (§11), whose
// caller registered r for the exact host thread every admitted request names.
// Only that runtime, built in on purpose, may call it.
func (b *Binding) GuardBoundThread(r Registration, cwd string) error {
	if b.Record.App != "codex" {
		return errors.New("the assignment belongs to another app")
	}
	return b.guard(r, cwd)
}

func (b *Binding) guard(r Registration, cwd string) error {
	rec := b.Record
	if err := b.Assignments.Authorize(rec.ID, rec.Generation, rec.VN, rec.ServiceURL, rec.App, rec.Project); err != nil {
		return err
	}
	if err := b.Assignments.InScope(rec.ID, cwd); err != nil {
		return err
	}
	if err := b.Sessions.Check(r.Handle); err != nil {
		return err
	}
	if b.Exclusive() {
		if r.Lease == 0 {
			return ErrNotHolder
		}
		if err := b.Sessions.CheckLease(r.Handle, r.Lease); err != nil {
			return fmt.Errorf("%w: %v", ErrNotHolder, err)
		}
	}
	return nil
}

// Token encodes a registration for a component's command line. It holds
// identifiers and paths only, never a credential.
func Token(r Registration) (string, error) {
	data, err := json.Marshal(r)
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(data), nil
}

func ParseToken(s string) (Registration, error) {
	var r Registration
	data, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil || json.Unmarshal(data, &r) != nil || r.Root == "" {
		return r, errors.New("invalid session token")
	}
	return r, nil
}

// Ref names a registration briefly for a command line, as
// ASSIGNMENT.GENERATION.REGISTRATION.LEASE:SESSION; the registration itself
// is read back from the assignment directory. Like a token it is pinned to
// one registration generation and lease, so a reference from an earlier
// start never adopts a replacement; unlike a token it never holds a path.
func Ref(r Registration) string {
	b := r.Handle.Binding
	return fmt.Sprintf("%s.%d.%d.%d:%s", b.AssignmentID, b.Generation, r.Handle.Generation, r.Lease, r.Handle.SessionID)
}

type ref struct {
	id                string
	gen, registration uint64
	lease             uint64
	session           string
}

// parseRef splits a Ref. A token never parses as one: its alphabet has no
// '.' or ':'.
func parseRef(s string) (ref, error) {
	var r ref
	head, session, ok := strings.Cut(s, ":")
	parts := strings.Split(head, ".")
	if !ok || session == "" || len(parts) != 4 || parts[0] == "" {
		return r, errors.New("invalid session reference")
	}
	nums := make([]uint64, 3)
	for i, p := range parts[1:] {
		n, err := strconv.ParseUint(p, 10, 64)
		if err != nil {
			return r, errors.New("invalid session reference")
		}
		nums[i] = n
	}
	if nums[0] == 0 || nums[1] == 0 {
		return r, errors.New("invalid session reference")
	}
	return ref{parts[0], nums[0], nums[1], nums[2], session}, nil
}

// ParseRef reports the session a Ref names.
func ParseRef(s string) (session string, err error) {
	r, err := parseRef(s)
	return r.session, err
}

// ErrReplaced means a reference names a registration or lease the chat no
// longer has: it started again or took the number again since.
var ErrReplaced = errors.New("this chat registration has been replaced")

// OpenSession opens the binding and saved registration a Ref names under
// root, or, for a token from an earlier start hook, what the token names.
func OpenSession(root, s string) (*Binding, Registration, error) {
	ref, err := parseRef(s)
	if err != nil {
		return OpenToken(s)
	}
	b, err := Open(root, ref.id, ref.gen)
	if err != nil {
		return nil, Registration{}, err
	}
	r, err := b.Load(ref.session)
	if err != nil {
		return nil, r, err
	}
	if r.Handle.Generation != ref.registration || r.Lease != ref.lease {
		return nil, Registration{}, ErrReplaced
	}
	return b, r, nil
}

// OpenToken opens the binding a token names.
func OpenToken(token string) (*Binding, Registration, error) {
	r, err := ParseToken(token)
	if err != nil {
		return nil, r, err
	}
	b, err := Open(r.Root, r.Handle.Binding.AssignmentID, r.Handle.Binding.Generation)
	if err != nil {
		return nil, r, err
	}
	if r.Handle.Binding != b.expected() {
		return nil, r, assignment.ErrMismatch
	}
	return b, r, nil
}
