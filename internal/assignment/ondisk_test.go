package assignment

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// anyCase makes a folder and returns it as the disk spells it and as someone
// might type it, skipping on a volume where those are different folders.
func anyCase(t *testing.T) (disk, typed string) {
	t.Helper()
	parent, err := CanonicalProject(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	disk, typed = filepath.Join(parent, "FieldWork"), filepath.Join(parent, "fieldwork")
	if err := os.MkdirAll(filepath.Join(disk, "Sub"), 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(typed); err != nil {
		t.Skip("this volume is case-sensitive")
	}
	return disk, typed
}

func TestAProjectIsRecordedAsTheDiskSpellsIt(t *testing.T) {
	disk, typed := anyCase(t)
	for in, want := range map[string]string{disk: disk, typed: disk, filepath.Join(typed, "sub"): filepath.Join(disk, "Sub")} {
		if got, err := CanonicalProject(in); err != nil || got != want {
			t.Errorf("CanonicalProject(%s) = %s, %v", in, got, err)
		}
	}
	link := filepath.Join(filepath.Dir(disk), "link")
	if err := os.Symlink(typed, link); err != nil {
		t.Fatal(err)
	}
	if got, err := CanonicalProject(link); err != nil || got != disk {
		t.Errorf("through a link: %s, %v", got, err)
	}
	s, _ := setup(t)
	if _, err := s.Begin(request(vnA, typed)); err == nil {
		t.Error("a project in another spelling was recorded")
	}
	a := assign(t, s, request(vnA, disk))
	for _, dir := range []string{disk, typed, filepath.Join(typed, "SUB")} {
		if err := s.InScope(a.ID, dir); err != nil {
			t.Errorf("%s: %v", dir, err)
		}
	}
}

// A record made before projects were spelled as on disk keeps working.
func TestAnEarlierSpellingStillCoversItsFolder(t *testing.T) {
	disk, typed := anyCase(t)
	s, _ := setup(t)
	a := assign(t, s, request(vnA, disk))
	err := s.locked(func(m *Manifest) error {
		m.find(a.ID).Project = typed
		return s.save(*m)
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.Get(a.ID)
	if err != nil || got.Project != typed {
		t.Fatalf("setup: %+v %v", got, err)
	}
	for _, dir := range []string{disk, typed, filepath.Join(disk, "Sub")} {
		if err := s.InScope(a.ID, dir); err != nil {
			t.Errorf("%s: %v", dir, err)
		}
		if found, err := s.ForFolder("claude", dir, ""); err != nil || found.ID != a.ID {
			t.Errorf("ForFolder(%s): %v", dir, err)
		}
	}
	if !got.For(disk) || got.For(filepath.Join(disk, "Sub")) {
		t.Error("For does not match exactly its own folder")
	}
	if err := s.InScope(a.ID, filepath.Dir(disk)); err != ErrOutOfScope {
		t.Errorf("parent folder: %v", err)
	}
	// Another folder put in its place by a link is not it.
	moved := filepath.Join(filepath.Dir(disk), "elsewhere")
	if err := os.Rename(disk, moved); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(moved, disk); err != nil {
		t.Fatal(err)
	}
	if err := s.InScope(a.ID, moved); err != ErrOutOfScope {
		t.Errorf("replaced by a link: %v", err)
	}
	if err := errors.Join(os.Remove(disk), os.Rename(moved, disk)); err != nil {
		t.Fatal(err)
	}
	// A nested project of the same app still takes precedence.
	if _, err := s.Begin(request(vnB, filepath.Join(disk, "Sub"))); err != nil {
		t.Fatal(err)
	}
	m, err := s.Load()
	if err != nil {
		t.Fatal(err)
	}
	nested := m.Assignments[len(m.Assignments)-1]
	if err := s.Apply(nested.ID, nested.Generation); err != nil {
		t.Fatal(err)
	}
	if err := s.Activate(nested.ID, nested.Generation); err != nil {
		t.Fatal(err)
	}
	if err := s.InScope(a.ID, filepath.Join(disk, "Sub")); err != ErrOutOfScope {
		t.Errorf("nested project: %v", err)
	}
}

// Where case matters, two folders can differ only in case, so a link from one
// to the other must not move the assignment.
func TestALinkToAFolderInAnotherCaseIsNotFollowed(t *testing.T) {
	parent, err := CanonicalProject(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, level := range []string{"", "Inner"} {
		base := filepath.Join(parent, "base"+level)
		project, other := filepath.Join(base, "Project", level), filepath.Join(base, "project", level)
		if err := os.MkdirAll(project, 0700); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(other); err == nil {
			t.Skip("this volume is not case-sensitive")
		}
		if err := os.MkdirAll(other, 0700); err != nil {
			t.Fatal(err)
		}
		s, _ := setup(t)
		a := assign(t, s, request(vnA, project))
		if err := errors.Join(os.RemoveAll(filepath.Join(base, "Project")), os.Symlink(filepath.Join(base, "project"), filepath.Join(base, "Project"))); err != nil {
			t.Fatal(err)
		}
		if err := s.InScope(a.ID, other); err != ErrOutOfScope {
			t.Errorf("level %q: %v", level, err)
		}
	}
}
