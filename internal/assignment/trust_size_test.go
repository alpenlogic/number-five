package assignment

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCodexTrustUpdateRemainsReadableAtSizeBoundary(t *testing.T) {
	s, project := setup(t)
	assign(t, s, request(vnA, project))
	f := TrustFile{Version: version, Names: map[string]string{}}
	for i := 0; i < 34000; i++ {
		f.Names[fmt.Sprintf("d7q2m9x4d1f8a:%08x-0000-4000-8000-000000000000", i)] = strings.Repeat("n", 64)
	}
	b, err := json.Marshal(f)
	if err != nil {
		t.Fatal(err)
	}
	if len(b) >= 4<<20 {
		t.Fatalf("fixture exceeds input limit: %d", len(b))
	}
	path := filepath.Join(s.Root(), trustFile)
	if err := os.WriteFile(path, b, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.LoadTrust(); err != nil {
		t.Fatalf("valid starting file: %v", err)
	}
	err = s.SetOwnNumbers(true)
	if _, readErr := s.LoadTrust(); readErr != nil {
		t.Fatalf("updating a valid trust file made it unreadable: write error %v, read error %v", err, readErr)
	}
	if err != nil {
		after, readErr := os.ReadFile(path)
		if readErr != nil || string(after) != string(b) {
			t.Fatal("a refused oversized update must preserve the original")
		}
	}
}
