// Package dataroot names 5XB's default data folders and refuses to let a
// program start fresh in them while an older vSwitch install's data has
// not been moved there by 5xb-migrate.
package dataroot

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// Marker is the file 5xb-migrate writes in each old folder once the whole
// migration is complete.
const Marker = "MOVED-TO-5XB"

// Home is the default assignment folder, ~/.5xb.
func Home(home string) string { return filepath.Join(home, ".5xb") }

// License is the default license key folder.
func License(home string) string { return filepath.Join(home, ".config", "5xb-license") }

// OldHome and OldLicense are the vSwitch names of the same folders.
func OldHome(home string) string    { return filepath.Join(home, ".vswitch") }
func OldLicense(home string) string { return filepath.Join(home, ".config", "vswitch-license") }

// SwitchVar and SwitchEtc are a Homebrew install's switch folders; Old*
// are their vSwitch names.
func SwitchVar(prefix string) string    { return filepath.Join(prefix, "var", "5xb") }
func SwitchEtc(prefix string) string    { return filepath.Join(prefix, "etc", "5xb") }
func OldSwitchVar(prefix string) string { return filepath.Join(prefix, "var", "vswitch") }
func OldSwitchEtc(prefix string) string { return filepath.Join(prefix, "etc", "vswitch") }

// SwitchConfig is a Homebrew install's switch configuration.
func SwitchConfig(prefix string) string { return filepath.Join(SwitchEtc(prefix), "5xb.json") }

// Stamp is the file inside each new folder naming the migration that made it.
const Stamp = ".5xb-migration"

// Record is a marker (in an old folder) or a stamp (in a new one).
type Record struct {
	Migration string `json:"migration"`
	From      string `json:"from,omitempty"`
	MovedTo   string `json:"movedTo,omitempty"`
	At        string `json:"at,omitempty"`
}

// ReadRecord reads a marker or stamp. A missing file is os.ErrNotExist; a
// file that is not a well-formed record is an error too.
func ReadRecord(path string) (Record, error) {
	var rec Record
	st, err := os.Lstat(path)
	if err != nil {
		return rec, err
	}
	b, err := os.ReadFile(path)
	if err != nil || !st.Mode().IsRegular() || st.Size() > 4096 {
		return rec, fmt.Errorf("%s is not a 5xb-migrate record", path)
	}
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if d.Decode(&rec) != nil || rec.Migration == "" || d.Decode(&struct{}{}) != io.EOF {
		return rec, fmt.Errorf("%s is not a 5xb-migrate record", path)
	}
	return rec, nil
}

// Completed reports whether old carries a valid marker whose new folder
// exists and was made by the same migration. No marker is (false, nil).
func Completed(old string) (bool, error) {
	rec, err := ReadRecord(filepath.Join(old, Marker))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if rec.MovedTo == "" || !filepath.IsAbs(rec.MovedTo) {
		return false, fmt.Errorf("%s does not say where the data went", filepath.Join(old, Marker))
	}
	stamp, err := ReadRecord(filepath.Join(rec.MovedTo, Stamp))
	if err != nil || stamp.Migration != rec.Migration || stamp.From != old {
		return false, fmt.Errorf("%s says the data moved to %s, which is missing or was not made by that migration", filepath.Join(old, Marker), rec.MovedTo)
	}
	return true, nil
}

// PendingError says data is still in an old folder, or its migration
// record is not trustworthy.
type PendingError struct {
	Old    string
	Reason error
}

func (e *PendingError) Error() string {
	if e.Reason != nil {
		return fmt.Sprintf("%v; nothing will start until this is resolved (run 5xb-migrate to see more)", e.Reason)
	}
	return fmt.Sprintf("your vSwitch data is still in %s: stop vSwitch, then run 5xb-migrate (it first shows what it will do)", e.Old)
}

func pending(dirs ...string) error {
	for _, d := range dirs {
		st, err := os.Lstat(d)
		if err != nil || !st.IsDir() {
			continue
		}
		done, err := Completed(d)
		if err != nil {
			return &PendingError{d, err}
		}
		if !done {
			return &PendingError{Old: d}
		}
	}
	return nil
}

// CheckHome refuses while ~/.vswitch or the old license folder holds data
// 5xb-migrate has not finished moving.
func CheckHome(home string) error { return pending(OldHome(home), OldLicense(home)) }

// CheckSwitch is CheckHome for a Homebrew switch's var and etc folders.
func CheckSwitch(prefix string) error { return pending(OldSwitchVar(prefix), OldSwitchEtc(prefix)) }

// CheckRoot refuses when root is the default assignment folder and the
// old one has not been migrated. A folder given explicitly is used as is.
func CheckRoot(root string) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil
	}
	abs, err := filepath.Abs(root)
	if err != nil || abs != Home(home) {
		return nil
	}
	return CheckHome(home)
}
