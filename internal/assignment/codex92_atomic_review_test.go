package assignment

import (
	"encoding/json"
	"os"
	"testing"
)

func TestCodex92InterruptedCreationMustNotExposeInvalidConfiguration(t *testing.T) {
	// Crash points around creation: after the folder step, and after the
	// file's publication but before "applied" is recorded.
	for _, crash := range []string{"folder", "published"} {
		s, project := setup(t)
		f := hookFragment(project)
		a, err := s.Begin(request(vnA, project, f))
		if err != nil {
			t.Fatal(err)
		}
		m, err := s.Load()
		if err != nil {
			t.Fatal(err)
		}
		m.find(a.ID).Fragments[0].State = FragmentApplying
		if err = s.save(m); err != nil {
			t.Fatal(err)
		}
		if _, err = makeDir(f.Path); err != nil {
			t.Fatal(err)
		}
		if crash == "published" {
			if _, created, err := applyFragment(f); err != nil || !created {
				t.Fatalf("publish: created %v, %v", created, err)
			}
		}
		if _, err = s.Recover(); err != nil {
			t.Fatal(err)
		}
		raw, err := os.ReadFile(f.Path)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		if !json.Valid(raw) {
			t.Fatalf("%s: interrupted install left invalid visible settings: %q", crash, raw)
		}
	}
}

func TestPublishNewNeverReplacesAndLeavesNoTemporaryFile(t *testing.T) {
	dir := t.TempDir()
	path := dir + "/settings.local.json"
	if created, err := publishNew(path, []byte("{\"a\":1}\n"), 0600); err != nil || !created {
		t.Fatalf("first publish: %v %v", created, err)
	}
	if created, err := publishNew(path, []byte("{}\n"), 0600); err != nil || created {
		t.Fatalf("second publish claimed or failed: %v %v", created, err)
	}
	if raw, _ := os.ReadFile(path); string(raw) != "{\"a\":1}\n" {
		t.Fatalf("existing file replaced: %q", raw)
	}
	link := dir + "/link.json"
	os.Symlink(dir+"/missing.json", link)
	if created, err := publishNew(link, []byte("{}\n"), 0600); err != nil || created {
		t.Fatalf("published over a link: %v %v", created, err)
	}
	if _, err := os.Lstat(dir + "/missing.json"); !os.IsNotExist(err) {
		t.Fatal("followed the link")
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 2 {
		t.Fatalf("temporary files left: %v", entries)
	}
}
