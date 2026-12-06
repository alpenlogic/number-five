package main

import "testing"

func TestLoginLineFromEarlierReleasesIsRemoved(t *testing.T) {
	legacy := "/opt/example/bin/vswitch-start -background -quiet -config /example/vswitch.json # added by vswitch-start -at-login\n"
	if got := withoutLine(legacy); got != "" {
		t.Fatal("legacy owned login line is not recognized for removal")
	}
}
