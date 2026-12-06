package auditlog

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

func TestConcurrentRecordsPersistAndRemainSeparate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "actions.jsonl")
	l, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := 0; i < 40; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			if err := l.Record(map[string]int{"id": i}); err != nil {
				t.Error(err)
			}
		}(i)
	}
	wg.Wait()
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(path)
	if err != nil || st.Mode().Perm() != 0600 {
		t.Fatal("metadata file permissions", err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	seen := map[int]bool{}
	scan := bufio.NewScanner(f)
	for scan.Scan() {
		var row struct {
			ID int `json:"id"`
		}
		if err := json.Unmarshal(scan.Bytes(), &row); err != nil {
			t.Fatal(err)
		}
		if seen[row.ID] {
			t.Fatal("duplicate record")
		}
		seen[row.ID] = true
	}
	if err := scan.Err(); err != nil {
		t.Fatal(err)
	}
	if len(seen) != 40 {
		t.Fatal("lost metadata records", len(seen))
	}
}

func TestWriteFailureIsReportedAndPoisonsLog(t *testing.T) {
	l, err := Open(filepath.Join(t.TempDir(), "actions.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if err = l.file.Close(); err != nil {
		t.Fatal(err)
	}
	if err = l.Record(map[string]int{"id": 1}); err == nil {
		t.Fatal("closed underlying file accepted metadata")
	}
	if err = l.Record(map[string]int{"id": 2}); err == nil {
		t.Fatal("poisoned logger accepted metadata")
	}
	if err = l.Close(); err == nil {
		t.Fatal("close hid metadata failure")
	}
}
