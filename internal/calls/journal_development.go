//go:build !production

package calls

import (
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/alpenlogic/number-five/internal/protocol"
)

// journal is one call's append-only, fsynced JSONL event log: the development
// call-content record. The engine never reads it back: replay serves only the
// in-memory window and calls do not survive a restart. Only the development
// transcript route reads it, so it stays a separable recorder.
type journal struct {
	file   *os.File
	size   int64 // bytes known complete; readers never look past it
	closed bool
}

func journalPath(dir, callID string) string {
	return filepath.Join(dir, "call-"+callID+".jsonl")
}

// createJournal makes a new, exclusive journal. The caller syncs the
// directory once the first events are durable.
func createJournal(dir, callID string) (*journal, error) {
	f, err := os.OpenFile(journalPath(dir, callID), os.O_CREATE|os.O_EXCL|os.O_RDWR|os.O_APPEND, 0600)
	if err != nil {
		return nil, err
	}
	return &journal{file: f}, nil
}

// append writes one encoded event line and fsyncs it.
func (j *journal) append(line []byte) error {
	n, err := j.file.Write(line)
	if err == nil && n != len(line) {
		err = io.ErrShortWrite
	}
	if err == nil {
		err = j.file.Sync()
	}
	if err == nil {
		j.size += int64(len(line))
	}
	return err
}

// reader returns the complete committed journal bytes.
func (j *journal) reader() (io.ReadCloser, error) {
	f, err := os.Open(j.file.Name())
	if err != nil {
		return nil, err
	}
	return &section{Reader: io.NewSectionReader(f, 0, j.size), Closer: f}, nil
}

type section struct {
	io.Reader
	io.Closer
}

// close is idempotent: an ended call closes its journal, and shutdown may
// close it again.
func (j *journal) close() error {
	if j.closed {
		return nil
	}
	j.closed = true
	return j.file.Close()
}

// DevelopmentTracing is a compile-time property, not a runtime privacy flag.
const DevelopmentTracing = true

func prepareJournalDirectory(dir string) error { return os.MkdirAll(dir, 0700) }

func (j *journal) syncDirectory(dir string) error {
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}

// Transcript is the development journal of the whole call, so only an
// original party on its original connection may read it, or the dialed
// party before answering. A bridged participant has no such access.
func (s *Store) Transcript(id, vn string) (io.ReadCloser, error) {
	c, err := s.lookup(id, vn)
	if err != nil {
		return nil, err
	}
	defer c.mu.Unlock()
	if m := c.members[vn]; !(m != nil && m.original || m == nil && vn == c.status.Callee && !c.established) {
		return nil, ErrForbidden
	}
	return c.journal.reader()
}

func (s *Store) traceEvent(c *call, e protocol.Event) {
	if s.cfg.Output != nil {
		destination := e.DestinationVN
		if e.Type == "MESSAGE" && len(c.members) == 2 {
			for vn := range c.members {
				if vn != e.SourceVN {
					destination = vn
				}
			}
		}
		route := e.SourceVN
		if destination != "" {
			route += " -> " + destination
		}
		content := ""
		if e.Message != "" {
			content = fmt.Sprintf(": %q", e.Message)
		}
		_, _ = fmt.Fprintf(s.cfg.Output, "%s call %s #%d %s %s%s\n", e.CommittedAt.Format("15:04:05.000Z"), e.CallID, e.Sequence, e.Type, route, content)
	}
}
