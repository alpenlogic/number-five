package assignment

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func tomlFragment(project string) Fragment {
	return Fragment{Kind: KindTOMLTable, Path: filepath.Join(project, ".codex", "config.toml"), Key: []string{"mcp_servers", "v.switch"},
		Value: json.RawMessage(`{"command":"/bin/my tool","args":["-assignment","unique:1"]}`)}
}

func TestTOMLPreservesBytesAndSymlinkRoundTrip(t *testing.T) {
	s, project := setup(t)
	f := tomlFragment(project)
	os.MkdirAll(filepath.Dir(f.Path), 0700)
	backing := filepath.Join(project, "backing.toml")
	original := "# my comment\r\nmodel = 'example' # keep\r\n[mcp_servers]\r\n[mcp_servers.mine]\r\ncommand='mine'\r\n"
	os.WriteFile(backing, []byte(original), 0640)
	os.Symlink(backing, f.Path)
	a := assign(t, s, request(vnA, project, f))
	raw, _ := os.ReadFile(backing)
	if !bytes.HasPrefix(raw, []byte(original)) {
		t.Fatal("existing bytes changed")
	}
	if value, err := tomlValue(raw, f.Key); err != nil || value == nil {
		t.Fatalf("managed table missing: %v", err)
	}
	// A new independent table added by the user survives removal too.
	extra := "\n[other]\nvalue = 'after assignment'\n"
	os.WriteFile(backing, append(raw, extra...), 0640)
	out, err := s.Unassign(a.ID)
	if err != nil || out[0].Result != FragmentRemoved {
		t.Fatalf("unassign: %+v %v", out, err)
	}
	raw, _ = os.ReadFile(backing)
	if string(raw) != original+extra {
		t.Fatalf("user bytes were not preserved: %q", raw)
	}
	if st, _ := os.Lstat(f.Path); st.Mode()&os.ModeSymlink == 0 {
		t.Fatal("replaced symlink")
	}
	if st, _ := os.Stat(backing); st.Mode().Perm() != 0640 {
		t.Fatal("changed permissions")
	}
}

func TestTOMLCollisionsAndInvalidInputNeverRewrite(t *testing.T) {
	for _, original := range []string{
		"[mcp_servers.'v.switch']\ncommand='mine'\n",
		"mcp_servers = { 'v.switch' = { command='mine' } }\n",
		"mcp_servers.'v.switch'.command = 'mine'\n",
		"mcp_servers = 'not a table'\n",
		"model = 'PRIVATE-CANARY' invalid\n",
		"mcp_servers = {}\n", // cannot extend a sealed inline table
	} {
		t.Run(original, func(t *testing.T) {
			s, project := setup(t)
			f := tomlFragment(project)
			os.MkdirAll(filepath.Dir(f.Path), 0700)
			os.WriteFile(f.Path, []byte(original), 0600)
			a, err := s.Begin(request(vnA, project, f))
			if err != nil {
				t.Fatal(err)
			}
			if err := s.Apply(a.ID, a.Generation); err == nil || strings.Contains(err.Error(), "PRIVATE-CANARY") {
				t.Fatalf("unsafe apply: %v", err)
			}
			raw, _ := os.ReadFile(f.Path)
			if string(raw) != original {
				t.Fatal("rewrote collision or malformed configuration")
			}
		})
	}
}

func TestTOMLEditsAndInterruptedOwnershipArePreserved(t *testing.T) {
	for _, interrupted := range []bool{false, true} {
		s, project := setup(t)
		f := tomlFragment(project)
		a := assign(t, s, request(vnA, project, f))
		raw, _ := os.ReadFile(f.Path)
		want := FragmentEdited
		if interrupted {
			want = FragmentUncertain
			if err := s.locked(func(m *Manifest) error {
				m.find(a.ID).Fragments[0].State = FragmentApplying
				return s.save(*m)
			}); err != nil {
				t.Fatal(err)
			}
		} else {
			raw = bytes.ReplaceAll(raw, []byte("unique:1"), []byte("user edit"))
			os.WriteFile(f.Path, raw, 0600)
		}
		out, err := s.Unassign(a.ID)
		if err != nil || out[0].Result != want {
			t.Fatalf("remove: %+v %v", out, err)
		}
		got, _ := os.ReadFile(f.Path)
		if !bytes.Equal(got, raw) {
			t.Fatal("removed edited or uncertain fragment")
		}
	}
}

func TestTOMLCreatedFileAndDirectoryAreCleaned(t *testing.T) {
	s, project := setup(t)
	f := tomlFragment(project)
	a := assign(t, s, request(vnA, project, f))
	if _, err := s.Unassign(a.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Dir(f.Path)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("created directory remains: %v", err)
	}
}
