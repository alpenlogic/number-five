//go:build production

package calls

import "path/filepath"

// Only legacy development fixtures need a journal path under this test build.
// This name/path constructor is not compiled into the production executable.
func journalPath(dir, id string) string { return filepath.Join(dir, "call-"+id+".jsonl") }
