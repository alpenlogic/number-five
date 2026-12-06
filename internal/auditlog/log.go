// Package auditlog writes development metadata without buffering or queues.
package auditlog

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sync"
)

type Log struct {
	mu     sync.Mutex
	file   *os.File
	failed error
	closed bool
}

func Open(path string) (*Log, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return nil, err
	}
	return &Log{file: f}, nil
}

// Write serializes whole JSONL records. A failed/short append poisons the writer
// so subsequent records cannot be appended after a potentially truncated line.
// These diagnostic writes do not fsync each record; Close syncs the file.
func (l *Log) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return 0, os.ErrClosed
	}
	if l.failed != nil {
		return 0, l.failed
	}
	n, err := l.file.Write(p)
	if err == nil && n != len(p) {
		err = io.ErrShortWrite
	}
	if err != nil {
		l.failed = err
	}
	return n, err
}

func (l *Log) Record(value any) error {
	b, err := json.Marshal(value)
	if err != nil {
		return err
	}
	_, err = l.Write(append(b, '\n'))
	return err
}

func (l *Log) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return nil
	}
	l.closed = true
	return errors.Join(l.failed, l.file.Sync(), l.file.Close())
}
