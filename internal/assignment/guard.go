package assignment

import (
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
)

var (
	ErrNotFound   = errors.New("no such assignment")
	ErrRevoked    = errors.New("the assignment was revoked or moved")
	ErrGeneration = errors.New("the assignment changed generation")
	ErrMismatch   = errors.New("the assignment does not match this number, service, app or project")
	ErrOutOfScope = errors.New("this folder is outside the assigned project")
)

// Authorize admits new work for the expected assignment only while the
// manifest holds it active at exactly that generation with the same number,
// service, app and project. It re-reads the manifest on every call, so a
// revocation committed by another process takes effect at the next check;
// work already admitted may finish.
func (s *Store) Authorize(id string, gen uint64, vn, serviceURL, app, project string) error {
	m, err := s.Load()
	if err != nil {
		return err
	}
	if serviceURL, err = ServiceOrigin(serviceURL); err != nil {
		return ErrMismatch
	}
	a := m.find(id)
	switch {
	case a == nil:
		return ErrNotFound
	case a.State != Active:
		return ErrRevoked
	case a.Generation != gen:
		return ErrGeneration
	case a.VN != vn || a.ServiceURL != serviceURL || a.App != app || a.Project != project:
		return ErrMismatch
	}
	return nil
}

// within reports whether path is root or inside it; both are canonical.
func within(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

// InScope checks a component's working directory against an active
// assignment's project: the resolved directory must be the root or inside it,
// and a nearer nested project assigned to the same app takes precedence.
func (s *Store) InScope(id, cwd string) error {
	m, err := s.Load()
	if err != nil {
		return err
	}
	a := m.find(id)
	if a == nil {
		return ErrNotFound
	}
	if a.State != Active {
		return ErrRevoked
	}
	dir, err := CanonicalProject(cwd)
	if err != nil {
		return err
	}
	root := a.root()
	if !within(root, dir) {
		return ErrOutOfScope
	}
	for _, o := range m.Assignments {
		if o.ID == a.ID || o.State != Active || o.App != a.App {
			continue
		}
		if nested := o.root(); nested != root && within(root, nested) && within(nested, dir) {
			return ErrOutOfScope
		}
	}
	return nil
}

// ForFolder returns the active assignment for app whose project covers cwd,
// as InScope decides, narrowed to label when it is set. It fails when none
// does, or when more than one does and no label picks between them.
func (s *Store) ForFolder(app, cwd, label string) (Assignment, error) {
	m, err := s.Load()
	if err != nil {
		return Assignment{}, err
	}
	var found []Assignment
	for _, a := range m.Assignments {
		if a.State != Active || a.App != app || (label != "" && a.Label != label) {
			continue
		}
		if s.InScope(a.ID, cwd) == nil {
			found = append(found, a)
		}
	}
	switch len(found) {
	case 0:
		if label != "" {
			return Assignment{}, fmt.Errorf("no %s number labeled %q is assigned to this folder", app, label)
		}
		return Assignment{}, fmt.Errorf("no %s number is assigned to this folder", app)
	case 1:
		return found[0], nil
	}
	labels := make([]string, len(found))
	for i, a := range found {
		labels[i] = strconv.Quote(a.Label)
	}
	return Assignment{}, fmt.Errorf("%d numbers are assigned to this folder (%s); pick one with -label", len(found), strings.Join(labels, ", "))
}

// Get returns one assignment record as the manifest holds it now.
func (s *Store) Get(id string) (Assignment, error) {
	m, err := s.Load()
	if err != nil {
		return Assignment{}, err
	}
	a := m.find(id)
	if a == nil {
		return Assignment{}, ErrNotFound
	}
	return *a, nil
}

// Root is the assignment directory this store reads.
func (s *Store) Root() string { return s.root }
