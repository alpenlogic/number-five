package vnbind

import "testing"

func TestCodexRepeatedOldEndDoesNotAuthorizeRetirement(t *testing.T) {
	var first Registration
	first.CountStart(Registration{}, "A")
	var replacement Registration
	replacement.CountStart(first, "A")
	if replacement.CountEnd("A") {
		t.Fatal("first old end already retired replacement")
	}
	// This is the same stale end delivered twice, not the replacement ending.
	if replacement.CountEnd("A") {
		t.Fatal("repeated old end was inferred to belong to replacement")
	}
}
