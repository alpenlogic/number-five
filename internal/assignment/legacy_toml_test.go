package assignment

import (
	"bytes"
	"os"
	"testing"
)

func TestCodexBlockFromEarlierReleasesIsRemoved(t *testing.T) {
	s, project := setup(t)
	f := tomlFragment(project)
	a := assign(t, s, request(vnA, project, f))
	raw, err := os.ReadFile(f.Path)
	if err != nil {
		t.Fatal(err)
	}
	raw = bytes.ReplaceAll(raw, []byte("# BEGIN 5XB "), []byte("# BEGIN vSwitch "))
	raw = bytes.ReplaceAll(raw, []byte("# END 5XB "), []byte("# END vSwitch "))
	if err := os.WriteFile(f.Path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	result, err := s.Unassign(a.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(result) != 1 || result[0].Result != FragmentRemoved {
		t.Fatalf("unchanged legacy managed table was not removed: %+v", result)
	}
}
