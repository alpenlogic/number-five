package agentsession

import (
	"encoding/json"
	"errors"
	"io/fs"
	"path/filepath"
)

type PositionKind string

const (
	Processed PositionKind = "processed"
	Notified  PositionKind = "notified"
)

// ConnectionPosition keeps a replay cursor tied to its connection. A later
// invitation into the same call must not inherit a prior connection's cursor.
type ConnectionPosition struct {
	CallID       string `json:"callId"`
	ConnectionID string `json:"connectionId"`
	After        uint64 `json:"after"`
	HistoryFloor uint64 `json:"historyFloor"`
}

// Positions contains metadata only. Processed and Notified are separate files;
// writing a notification never acknowledges agent processing.
type Positions struct {
	InboxAfter  uint64                        `json:"inboxAfter"`
	Connections map[string]ConnectionPosition `json:"connections,omitempty"`
	Invitations []string                      `json:"invitations,omitempty"`
}

func ConnectionKey(callID, connectionID string) string { return Key(callID, connectionID) }

func validatePositions(p Positions) error {
	if len(p.Connections) > 1024 || len(p.Invitations) > 1024 {
		return ErrLimit
	}
	for key, c := range p.Connections {
		if !validText(c.CallID, 128) || !validText(c.ConnectionID, 128) || key != ConnectionKey(c.CallID, c.ConnectionID) || c.After < c.HistoryFloor {
			return ErrInvalid
		}
	}
	seen := map[string]bool{}
	for _, id := range p.Invitations {
		if !validText(id, 256) || seen[id] {
			return ErrInvalid
		}
		seen[id] = true
	}
	return nil
}

func validKind(kind PositionKind) bool { return kind == Processed || kind == Notified }

func loadPositions(dir string, kind PositionKind) (Positions, error) {
	var p Positions
	err := readJSON(filepath.Join(dir, string(kind)+".json"), &p)
	if errors.Is(err, fs.ErrNotExist) {
		return Positions{}, nil
	}
	if err != nil {
		return p, err
	}
	if validatePositions(p) != nil {
		return p, ErrState
	}
	return p, nil
}

func (s *Store) ReadPositions(h Handle, kind PositionKind) (Positions, error) {
	if !validKind(kind) {
		return Positions{}, ErrInvalid
	}
	var p Positions
	err := s.locked(func() error {
		if _, err := s.check(h, false); err != nil {
			return err
		}
		var err error
		p, err = loadPositions(h.Directory, kind)
		return err
	})
	return p, err
}

// WritePositions merges monotonic cursors, preserving connections omitted by a
// concurrent component. Invitations are the caller's current bounded set.
func (s *Store) WritePositions(h Handle, kind PositionKind, p Positions) error {
	if !validKind(kind) || validatePositions(p) != nil {
		return ErrInvalid
	}
	// Copy before taking locks, so this Store never retains caller-owned maps.
	b, err := json.Marshal(p)
	if err != nil {
		return ErrInvalid
	}
	var next Positions
	if json.Unmarshal(b, &next) != nil {
		return ErrInvalid
	}
	return s.locked(func() error {
		if _, err := s.check(h, false); err != nil {
			return err
		}
		prev, err := loadPositions(h.Directory, kind)
		if err != nil {
			return err
		}
		if next.InboxAfter < prev.InboxAfter {
			return ErrRegression
		}
		if next.Connections == nil {
			next.Connections = map[string]ConnectionPosition{}
		}
		for key, old := range prev.Connections {
			if item, ok := next.Connections[key]; ok {
				if item.After < old.After || item.HistoryFloor != old.HistoryFloor {
					return ErrRegression
				}
			} else {
				next.Connections[key] = old
			}
		}
		if err := validatePositions(next); err != nil {
			return err
		}
		return writeJSON(filepath.Join(h.Directory, string(kind)+".json"), next)
	})
}

// ForgetConnection removes only private cursor metadata, never a switch call.
// The host adapter should use this after observing the connection is gone.
func (s *Store) ForgetConnection(h Handle, kind PositionKind, callID, connectionID string) error {
	if !validKind(kind) || !validText(callID, 128) || !validText(connectionID, 128) {
		return ErrInvalid
	}
	return s.locked(func() error {
		if _, err := s.check(h, false); err != nil {
			return err
		}
		p, err := loadPositions(h.Directory, kind)
		if err != nil {
			return err
		}
		delete(p.Connections, ConnectionKey(callID, connectionID))
		return writeJSON(filepath.Join(h.Directory, string(kind)+".json"), p)
	})
}
