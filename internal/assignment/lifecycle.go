package assignment

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/alpenlogic/number-five/internal/address"
)

// ErrRecoveryNeeded means an earlier assign or unassign was interrupted; the
// caller shows RecoveryPlan to the user and runs Recover before new changes.
var ErrRecoveryNeeded = errors.New("an earlier assignment change was interrupted; recover it first")

// Request is what the holder chose for a new assignment.
type Request struct {
	VN          string
	ServiceURL  string
	App         string
	Project     string
	Label       string
	SessionMode string
	Ring        string
	Plan        []Fragment
	// PlanFor, if set, adds fragments that name the new assignment (its ID,
	// generation and state directory). It runs under the assignment lock.
	PlanFor func(Assignment) ([]Fragment, error)
	// StateDir uses an existing number directory (for example one made by
	// 5xb-account enroll) instead of ~/.5xb/numbers/<switch>/<uuid>.
	StateDir string
}

// numberDirFor validates an existing private number directory whose saved
// identity is vn. Only the number is read from identity.json; the credential
// beside it is never decoded.
func numberDirFor(dir, vn string) (string, error) {
	if !filepath.IsAbs(dir) {
		return "", errors.New("the number's state directory must be absolute")
	}
	st, err := os.Lstat(dir)
	if err != nil || !st.IsDir() || st.Mode()&os.ModeSymlink != 0 || !private(st) {
		return "", errors.New("the number's state directory must be an existing private directory")
	}
	b, err := os.ReadFile(filepath.Join(dir, "identity.json"))
	if err != nil {
		return "", errors.New("the number's state directory has no saved identity")
	}
	var id struct {
		VN string `json:"vn"`
	}
	if json.Unmarshal(b, &id) != nil || id.VN != vn {
		return "", errors.New("the state directory holds a different number")
	}
	return filepath.Clean(dir), nil
}

func prepare(f Fragment) (Fragment, error) {
	var err error
	if !fragmentKind(f.Kind) {
		return f, fmt.Errorf("unknown fragment kind %q", f.Kind)
	}
	if !filepath.IsAbs(f.Path) || len(f.Key) == 0 {
		return f, errors.New("a fragment needs an absolute path and a key")
	}
	if f.Kind == KindTOMLTable {
		if _, err := tomlBlock(f); err != nil {
			return f, err
		}
	}
	if f.SHA256, err = canonical(f.Value); err != nil {
		return f, err
	}
	f.Key = append([]string(nil), f.Key...)
	f.State = FragmentPlanned
	return f, nil
}

// CanonicalProject resolves a project folder to the real path assignments
// record and compare, spelled as it is on disk.
func CanonicalProject(dir string) (string, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	real, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", err
	}
	if st, err := os.Stat(real); err != nil || !st.IsDir() {
		return "", errors.New("project must be an existing folder")
	}
	// A folder that cannot be opened keeps the spelling it was given.
	if disk, err := onDisk(real); err == nil && sameFolder(disk, real) {
		return disk, nil
	}
	return real, nil
}

func sameFolder(a, b string) bool {
	x, err := os.Stat(a)
	if err != nil {
		return false
	}
	y, err := os.Stat(b)
	return err == nil && os.SameFile(x, y)
}

// For reports whether a's project is the canonical folder project.
func (a Assignment) For(project string) bool { return project != "" && a.root() == project }

// root is a's project in canonical form. A record made before projects were
// spelled as on disk may differ from it in case. A folder replaced by a link,
// at any level, is not followed: it may lead to another folder, even one whose
// name differs only in case.
func (a Assignment) root() string {
	if real, err := filepath.EvalSymlinks(a.Project); err != nil || real != a.Project {
		return a.Project
	}
	if p, err := CanonicalProject(a.Project); err == nil && strings.EqualFold(p, a.Project) {
		return p
	}
	return a.Project
}

// ServiceOrigin normalizes a switch URL to the origin form recorded in the
// manifest: HTTPS, or plain HTTP on loopback only, with no credentials, query,
// fragment or path (the same rule as onboarding and agentsession).
func ServiceOrigin(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" ||
		(u.Path != "" && u.Path != "/") || u.Opaque != "" {
		return "", errors.New("service URL must be an HTTP(S) origin without credentials, query, fragment or path")
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", errors.New("service URL must be http or https")
	}
	host := strings.ToLower(u.Hostname())
	if scheme == "http" && host != "localhost" {
		if ip := net.ParseIP(host); ip == nil || !ip.IsLoopback() {
			return "", errors.New("plain HTTP is supported only on loopback")
		}
	}
	origin := url.URL{Scheme: scheme, Host: strings.ToLower(u.Host)}
	return origin.String(), nil
}

func validate(r Request) error {
	if _, err := ServiceOrigin(r.ServiceURL); err != nil {
		return err
	}
	switch {
	case !address.ValidVN(r.VN):
		return errors.New("not a canonical VN")
	case !apps[r.App]:
		return fmt.Errorf("unknown app %q", r.App)
	case !modes[r.SessionMode]:
		return fmt.Errorf("session mode must be exclusive or shared, not %q", r.SessionMode)
	case !rings[r.Ring]:
		return fmt.Errorf("unknown ring %q", r.Ring)
	case !labels(r.Label):
		return errors.New("label must be 1-64 letters, digits, '-', '_' or '.'")
	}
	return nil
}

// Begin records a pending assignment and its planned fragments. Nothing is
// written to any host configuration yet, and a pending record authorizes
// nothing.
func (s *Store) Begin(r Request) (Assignment, error) {
	if err := validate(r); err != nil {
		return Assignment{}, err
	}
	r.ServiceURL, _ = ServiceOrigin(r.ServiceURL)
	project, err := CanonicalProject(r.Project)
	if err != nil {
		return Assignment{}, err
	}
	if project != r.Project {
		return Assignment{}, errors.New("project must already be canonical (see CanonicalProject)")
	}
	plan := make([]Fragment, len(r.Plan))
	for i, f := range r.Plan {
		if plan[i], err = prepare(f); err != nil {
			return Assignment{}, err
		}
	}
	dir, err := s.NumberDir(r.VN)
	if err != nil {
		return Assignment{}, err
	}
	if r.StateDir != "" {
		if dir, err = numberDirFor(r.StateDir, r.VN); err != nil {
			return Assignment{}, err
		}
	}
	id, err := address.NewSubscriber()
	if err != nil {
		return Assignment{}, err
	}
	var out Assignment
	err = s.locked(func(m *Manifest) error {
		for _, a := range m.Assignments {
			if a.State == Pending || a.State == Revoking {
				return ErrRecoveryNeeded
			}
			if a.live() && a.VN == r.VN {
				return fmt.Errorf("%s is already assigned (%s in %s)", r.VN, a.App, a.Project)
			}
		}
		now := s.now().UTC()
		out = Assignment{ID: id, Generation: 1, VN: r.VN, ServiceURL: r.ServiceURL, App: r.App, Project: project,
			StateDir: dir, Label: r.Label, SessionMode: r.SessionMode, Ring: r.Ring, State: Pending,
			Fragments: plan, CreatedAt: now, UpdatedAt: now}
		if r.PlanFor != nil {
			more, err := r.PlanFor(out)
			if err != nil {
				return err
			}
			for _, f := range more {
				f, err := prepare(f)
				if err != nil {
					return err
				}
				out.Fragments = append(out.Fragments, f)
			}
		}
		m.Assignments = append(m.Assignments, out)
		return s.save(*m)
	})
	return out, err
}

// Apply writes each planned fragment, recording "applying" before and
// "applied" after each write so an interruption leaves an exact record.
func (s *Store) Apply(id string, gen uint64) error {
	return s.locked(func(m *Manifest) error {
		a := m.find(id)
		if a == nil || a.State != Pending || a.Generation != gen {
			return errors.New("only the current pending assignment can be applied")
		}
		for i := range a.Fragments {
			f := &a.Fragments[i]
			if f.State != FragmentPlanned {
				continue
			}
			// Check before recording any intent, so a collision never
			// becomes an "applying" record over someone else's content.
			created, err := checkTarget(*f)
			if err != nil {
				return err
			}
			f.Created = created
			f.State = FragmentApplying
			if err := s.save(*m); err != nil {
				return err
			}
			// Only exclusive creates made after recording intent count as
			// 5XB creating the folder or file; they are recorded with
			// "applied", so an interruption leaves both unclaimed.
			dir, err := makeDir(f.Path)
			if err != nil {
				f.State = FragmentPlanned
				return errors.Join(err, s.save(*m))
			}
			committed, file, err := applyFragment(*f)
			if err != nil {
				if !committed {
					// Definitely nothing written: back to planned.
					if dir {
						os.Remove(filepath.Dir(f.Path)) // only while empty
					}
					f.State = FragmentPlanned
				}
				// Otherwise it stays "applying": installed or not, unknown.
				return errors.Join(err, s.save(*m))
			}
			f.State = FragmentApplied
			f.CreatedFile, f.CreatedDir = file, dir
			a.UpdatedAt = s.now().UTC()
			if err := s.save(*m); err != nil {
				return err
			}
		}
		return nil
	})
}

// Activate commits a fully applied pending assignment: from this single write
// on, Authorize admits it.
func (s *Store) Activate(id string, gen uint64) error {
	return s.locked(func(m *Manifest) error {
		a := m.find(id)
		if a == nil || a.State != Pending || a.Generation != gen {
			return errors.New("only the current pending assignment can be activated")
		}
		for _, f := range a.Fragments {
			if f.State != FragmentApplied {
				return errors.New("not every fragment is applied")
			}
		}
		a.State = Active
		a.UpdatedAt = s.now().UTC()
		return s.save(*m)
	})
}

// Outcome reports what removal did with one fragment.
type Outcome struct {
	AssignmentID string
	Fragment     Fragment
	Result       string
}

// Unassign revokes first (one write; Authorize refuses this assignment from
// then on), then removes only unchanged owned fragments, then records the
// assignment as removed. Number identity, cursors and session history stay.
func (s *Store) Unassign(id string) ([]Outcome, error) {
	var out []Outcome
	err := s.locked(func(m *Manifest) error {
		a := m.find(id)
		if a == nil || !a.live() {
			return errors.New("no such live assignment")
		}
		if a.State == Pending || a.State == Active {
			if err := s.revoke(m, a); err != nil {
				return err
			}
		}
		var err error
		out, err = s.finish(m, a)
		return err
	})
	return out, err
}

func (s *Store) revoke(m *Manifest, a *Assignment) error {
	a.State = Revoking
	a.Generation++
	a.UpdatedAt = s.now().UTC()
	return s.save(*m)
}

func (s *Store) finish(m *Manifest, a *Assignment) ([]Outcome, error) {
	var out []Outcome
	var removed []Fragment
	for i := range a.Fragments {
		f := &a.Fragments[i]
		switch f.State {
		case FragmentApplying:
			// Matching content is not proof 5XB wrote it: the user may
			// have had an identical entry. Leave it and report it.
			f.State = FragmentUncertain
			out = append(out, Outcome{a.ID, *f, FragmentUncertain})
			if err := s.save(*m); err != nil {
				return out, err
			}
		case FragmentApplied:
			result, err := removeFragment(*f)
			if err != nil {
				return out, err
			}
			f.State = result
			if result == FragmentRemoved {
				removed = append(removed, *f)
			}
			out = append(out, Outcome{a.ID, *f, result})
			if err := s.save(*m); err != nil {
				return out, err
			}
		case FragmentPlanned:
			f.State = FragmentRemoved
		}
	}
	// Only fragments this pass took out may prune: a planned one never
	// created anything.
	for i := len(removed) - 1; i >= 0; i-- {
		if err := pruneCreated(removed[i]); err != nil {
			return out, err
		}
	}
	for _, f := range removed {
		if err := removeCreated(f); err != nil {
			return out, err
		}
	}
	a.State = Removed
	a.UpdatedAt = s.now().UTC()
	return out, s.save(*m)
}

// RecoveryPlan lists interrupted assignments without changing anything:
// pending ones will be rolled back, revoking ones finished.
func (s *Store) RecoveryPlan() ([]Assignment, error) {
	m, err := s.Load()
	if err != nil {
		return nil, err
	}
	var out []Assignment
	for _, a := range m.Assignments {
		if a.State == Pending || a.State == Revoking {
			out = append(out, a)
		}
	}
	return out, nil
}

// Recover rolls back interrupted pending assignments and finishes revoking
// ones, idempotently, preserving fragments the user has edited.
func (s *Store) Recover() ([]Outcome, error) {
	var out []Outcome
	err := s.locked(func(m *Manifest) error {
		for i := range m.Assignments {
			a := &m.Assignments[i]
			if a.State == Pending {
				if err := s.revoke(m, a); err != nil {
					return err
				}
			}
			if a.State == Revoking {
				o, err := s.finish(m, a)
				out = append(out, o...)
				if err != nil {
					return err
				}
			}
		}
		return nil
	})
	return out, err
}
