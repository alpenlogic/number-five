// Package migration moves a vSwitch installation's data to the Number Five
// names: ~/.vswitch to ~/.5xb, the Homebrew var and etc folders, and the
// license key folder, and points each assigned project's hooks and MCP
// entries at the new names. It is run by hand, once, with everything
// stopped (5xb-migrate); it copies and never deletes, and leaves the old
// folders as a backup marked MOVED-TO-5XB.
package migration

import (
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/alpenlogic/number-five/internal/dataroot"
)

// Marker is the file written in each old folder once the whole migration
// is complete. Until every old folder has it, 5XB programs refuse to start.
const Marker = dataroot.Marker

// stamp, inside a new folder, names the migration that made it.
const stamp = dataroot.Stamp

// Root is one folder that moves.
type Root struct {
	Name     string // home, license, var, etc
	Old, New string
	// Files renames single files inside the folder (vswitch.json -> 5xb.json).
	Files map[string]string
}

// DefaultRoots are the folders 5xb-migrate moves for this user. prefix is the
// Homebrew prefix, or "" when the switch is not a Homebrew install.
func DefaultRoots(home, prefix string) []Root {
	roots := []Root{
		{Name: "home", Old: dataroot.OldHome(home), New: dataroot.Home(home)},
		{Name: "license", Old: dataroot.OldLicense(home), New: dataroot.License(home)},
	}
	if prefix != "" {
		roots = append(roots,
			Root{Name: "var", Old: dataroot.OldSwitchVar(prefix), New: dataroot.SwitchVar(prefix)},
			Root{Name: "etc", Old: dataroot.OldSwitchEtc(prefix), New: dataroot.SwitchEtc(prefix),
				Files: map[string]string{"vswitch.json": "5xb.json"}})
	}
	return roots
}

// Pending is the first old folder whose data has not been migrated, or "".
func Pending(home, prefix string) string {
	err := dataroot.CheckHome(home)
	if err == nil && prefix != "" {
		err = dataroot.CheckSwitch(prefix)
	}
	var p *dataroot.PendingError
	if errors.As(err, &p) {
		return p.Old
	}
	return ""
}

// mapper rewrites paths from old roots to new ones, only on a path
// component boundary, so ~/.vswitch-old or ~/.vswitchx never match.
type mapper struct{ roots []Root }

// path maps an absolute path; ok is false when it is under no old root.
func (m mapper) path(p string) (string, bool) {
	for _, r := range m.roots {
		if p == r.Old {
			return r.New, true
		}
		if rest, ok := strings.CutPrefix(p, r.Old+"/"); ok {
			if to, ok := r.Files[rest]; ok {
				rest = to
			}
			return filepath.Join(r.New, rest), true
		}
	}
	return p, false
}

// text maps every old-root path inside s that ends at a boundary: the end,
// a slash, whitespace or a quote.
func (m mapper) text(s string) string {
	for _, r := range m.roots {
		var b strings.Builder
		rest := s
		for {
			i := strings.Index(rest, r.Old)
			if i < 0 {
				b.WriteString(rest)
				break
			}
			end := i + len(r.Old)
			startOK := i == 0 || strings.ContainsRune(" \t'\"=", rune(rest[i-1]))
			endOK := end == len(rest) || strings.ContainsRune("/ \t'\"", rune(rest[end]))
			if startOK && endOK {
				b.WriteString(rest[:i])
				tail := rest[end:]
				mapped := r.New
				if strings.HasPrefix(tail, "/") {
					for from, to := range r.Files {
						if f, ok := strings.CutPrefix(tail, "/"+from); ok && (f == "" || strings.ContainsRune(" \t'\"", rune(f[0]))) {
							mapped, tail = r.New+"/"+to, f
						}
					}
				}
				b.WriteString(mapped)
				rest = tail
				continue
			}
			b.WriteString(rest[:end])
			rest = rest[end:]
		}
		s = b.String()
	}
	return s
}

func dirExists(p string) bool {
	st, err := os.Lstat(p)
	return err == nil && st.IsDir()
}

func fileExists(p string) bool {
	st, err := os.Lstat(p)
	return err == nil && st.Mode().IsRegular()
}
