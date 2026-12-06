package main

import "testing"

func TestTheSwitchMustClassifyItself(t *testing.T) {
	for _, c := range []struct {
		configured  string
		development bool
		want        string
		ok          bool
	}{
		{"private", false, "private", true},
		{"public", false, "public", true},
		{"public", true, "public", true},
		{"", true, "private", true}, // a developer build records transcripts
		{"", false, "", false},      // production must be told
		{"Public", true, "", false},
		{"corporate", false, "", false},
	} {
		got, err := classify(c.configured, c.development)
		if got != c.want || (err == nil) != c.ok {
			t.Fatalf("classify(%q, %v) = %q, %v", c.configured, c.development, got, err)
		}
	}
}
