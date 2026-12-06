package main

import (
	"path/filepath"
	"testing"
)

func TestLaunchFilesCoverBothHomebrewNames(t *testing.T) {
	seen := map[string]bool{}
	for _, f := range launchFiles("/h") {
		seen[filepath.Base(f)] = true
	}
	for _, want := range []string{"vswitch", "number-five"} {
		if !seen["homebrew.mxcl."+want+".plist"] && !seen["homebrew."+want+".service"] {
			t.Errorf("no older service name for %s", want)
		}
		if !seen["sh.brew."+want+".plist"] && !seen["sh.brew."+want+".service"] {
			t.Errorf("no current service name for %s", want)
		}
	}
}
