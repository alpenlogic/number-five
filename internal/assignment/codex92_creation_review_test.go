package assignment

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCodex92CreationEvidenceMustComeFromActualCreation(t *testing.T) {
	s, project := setup(t)
	fragment := hookFragment(project)
	a, err := s.Begin(request(vnA, project, fragment))
	if err != nil {
		t.Fatal(err)
	}
	original := syncDir
	injected := false
	syncDir = func(d *os.File) error {
		if !injected {
			m, e := s.Load()
			if e == nil && m.find(a.ID).Fragments[0].State == FragmentApplying {
				injected = true
				// Another writer creates an empty user configuration after 5XB's
				// absent check, but before 5XB actually creates/opens the file.
				if e = os.MkdirAll(filepath.Dir(fragment.Path), 0700); e != nil {
					t.Fatal(e)
				}
				if e = os.WriteFile(fragment.Path, []byte("{}\n"), 0600); e != nil {
					t.Fatal(e)
				}
			}
		}
		return original(d)
	}
	defer func() { syncDir = original }()
	if err = s.Apply(a.ID, a.Generation); err != nil {
		t.Fatal(err)
	}
	syncDir = original
	if !injected {
		t.Fatal("fixture missed applying intent")
	}
	if err = s.Activate(a.ID, a.Generation); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Unassign(a.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(fragment.Path); err != nil {
		t.Fatalf("deleted the file created by the other writer: %v", err)
	}
}
