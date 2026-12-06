//go:build production

package calls

import (
	"github.com/alpenlogic/number-five/internal/protocol"
	"io"
)

// DevelopmentTracing is a compile-time property. Production has no journal
// file, archive reader, or call-content display implementation.
const DevelopmentTracing = false

type journal struct{ closed bool }

func prepareJournalDirectory(string) error           { return nil }
func createJournal(string, string) (*journal, error) { return &journal{}, nil }
func (j *journal) append([]byte) error {
	if j.closed {
		return ErrUnavailable
	}
	return nil
}
func (*journal) syncDirectory(string) error     { return nil }
func (j *journal) close() error                 { j.closed = true; return nil }
func (*Store) traceEvent(*call, protocol.Event) {}

// Transcript satisfies the internal interface, but cannot read or serialize
// content. Production does not register the HTTP archive route.
func (*Store) Transcript(string, string) (io.ReadCloser, error) { return nil, ErrNotFound }
