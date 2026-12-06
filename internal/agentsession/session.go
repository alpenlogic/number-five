package agentsession

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type Availability string

const (
	Attached Availability = "attached"
	Unknown  Availability = "unknown"
	Ended    Availability = "ended"
)

type Registration struct {
	Version      int          `json:"version"`
	Binding      Binding      `json:"binding"`
	SessionID    string       `json:"sessionId"`
	Generation   uint64       `json:"registrationGeneration"`
	Attachment   uint64       `json:"attachment"`
	Retired      bool         `json:"retired"`
	Availability Availability `json:"availability"`
	AttachedAt   time.Time    `json:"attachedAt"`
	EndedAt      *time.Time   `json:"endedAt,omitempty"`
}

// Handle is a local expected registration, not a bearer credential. Attachment
// correlates host events; it is deliberately ignored for ongoing component
// checks so an idempotent resume does not strand running components.
type Handle struct {
	Binding    Binding
	SessionID  string
	Generation uint64
	Attachment uint64
	Directory  string
}

func (s *Store) handle(r Registration) Handle {
	return Handle{s.cfg.Binding, r.SessionID, r.Generation, r.Attachment, s.incarnation(r.SessionID, r.Generation)}
}

func (s *Store) readRecord(id string) (Registration, error) {
	var r Registration
	if err := privateDir(s.base(), false); err != nil {
		return r, err
	}
	if err := privateDir(s.sessionDir(id), false); err != nil {
		return r, err
	}
	if err := readJSON(filepath.Join(s.sessionDir(id), "registration.json"), &r); err != nil {
		return r, err
	}
	if r.Version != 1 || r.Binding != s.cfg.Binding || r.SessionID != id || r.Generation == 0 || r.Attachment == 0 ||
		(r.Availability != Attached && r.Availability != Unknown && r.Availability != Ended) {
		return r, ErrState
	}
	return r, nil
}

type issuance struct {
	Version   int     `json:"version"`
	Binding   Binding `json:"binding"`
	SessionID string  `json:"sessionId"`
}

// This immutable witness distinguishes an interrupted first prepare from
// loss of a previously issued registration. It is not an assignment authority.
func (s *Store) issued(id string) (bool, error) {
	var v issuance
	err := readJSON(filepath.Join(s.sessionDir(id), "issued.json"), &v)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if v.Version != 1 || v.Binding != s.cfg.Binding || v.SessionID != id {
		return false, ErrState
	}
	return true, nil
}

func (s *Store) readRegistration(id string) (Registration, error) {
	r, err := s.readRecord(id)
	if err != nil {
		return r, err
	}
	ok, err := s.issued(id)
	if err != nil {
		return r, err
	}
	if !ok {
		return r, ErrState
	}
	return r, nil
}

func (s *Store) publish(r Registration) error {
	if err := writeJSON(filepath.Join(s.sessionDir(r.SessionID), "registration.json"), r); err != nil {
		return err
	}
	ok, err := s.issued(r.SessionID)
	if err != nil {
		return err
	}
	if !ok {
		if err = writeJSON(filepath.Join(s.sessionDir(r.SessionID), "issued.json"), issuance{1, s.cfg.Binding, r.SessionID}); err != nil {
			return err
		}
	}
	return s.repairHeldLease(r)
}

func privateTemporary(path string) error {
	f, err := openPrivate(path, os.O_RDONLY)
	if err != nil {
		return err
	}
	return f.Close()
}

// Only an empty first-incarnation preparation is retryable without a record.
// Unknown files and previously issued state remain untouched and fail closed.
func unpublishedPreparation(dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return ErrState
	}
	for _, entry := range entries {
		path := filepath.Join(dir, entry.Name())
		if strings.HasPrefix(entry.Name(), ".session-write-") {
			if err := privateTemporary(path); err != nil {
				return err
			}
			continue
		}
		if entry.Name() != "incarnations" {
			return ErrState
		}
		if err := privateDir(path, false); err != nil {
			return err
		}
		inc, err := os.ReadDir(path)
		if err != nil {
			return ErrState
		}
		for _, item := range inc {
			if item.Name() != "1" {
				return ErrState
			}
			p := filepath.Join(path, item.Name())
			if err := privateDir(p, false); err != nil {
				return err
			}
			contents, err := os.ReadDir(p)
			if err != nil || len(contents) != 0 {
				return ErrState
			}
		}
	}
	return nil
}

func (s *Store) check(h Handle, correlate bool) (Registration, error) {
	if h.Binding != s.cfg.Binding || !validText(h.SessionID, 256) || h.Generation == 0 || h.Attachment == 0 ||
		h.Directory != s.incarnation(h.SessionID, h.Generation) {
		return Registration{}, ErrStale
	}
	r, err := s.readRegistration(h.SessionID)
	if err != nil {
		return r, err
	}
	if r.Generation != h.Generation || r.Retired || r.Availability == Ended || (correlate && r.Attachment != h.Attachment) {
		return r, ErrStale
	}
	if err := privateDir(filepath.Join(s.sessionDir(h.SessionID), "incarnations"), false); err != nil {
		return r, err
	}
	if err := privateDir(h.Directory, false); err != nil {
		return r, err
	}
	return r, nil
}

func (s *Store) Check(h Handle) error {
	return s.locked(func() error { _, err := s.check(h, false); return err })
}

func (s *Store) CheckDelivery(h Handle) error {
	return s.locked(func() error {
		r, err := s.check(h, false)
		if err == nil && r.Availability != Attached {
			return ErrUnavailable
		}
		return err
	})
}

// Attach must be called for actual host-attributed attachment, never for a
// waiter poll/heartbeat. It does not automatically take an exclusive lease.
func (s *Store) Attach(sessionID string) (Handle, error) {
	if !validText(sessionID, 256) {
		return Handle{}, ErrInvalid
	}
	var result Handle
	err := s.locked(func() error {
		if err := privateDir(s.base(), true); err != nil {
			return err
		}
		dir := s.sessionDir(sessionID)
		_, statErr := os.Lstat(dir)
		fresh := errors.Is(statErr, fs.ErrNotExist)
		if statErr != nil && !fresh {
			return ErrState
		}
		wasIssued := false
		if !fresh {
			if err := privateDir(dir, false); err != nil {
				return err
			}
			var err error
			wasIssued, err = s.issued(sessionID)
			if err != nil {
				return err
			}
			if _, err = os.Lstat(filepath.Join(dir, "registration.json")); errors.Is(err, fs.ErrNotExist) {
				if wasIssued {
					return ErrState
				}
				if err := unpublishedPreparation(dir); err != nil {
					return err
				}
				fresh = true
			} else if err != nil {
				return ErrState
			}
		}
		if fresh || !wasIssued {
			regs, err := s.list()
			if err != nil {
				return err
			}
			active := 0
			for _, r := range regs {
				if !r.Retired && r.Availability != Ended {
					active++
				}
			}
			if active >= s.cfg.MaxSessions {
				return ErrLimit
			}
			if err := privateDir(dir, true); err != nil {
				return err
			}
		}
		var r Registration
		if fresh {
			r = Registration{Version: 1, Binding: s.cfg.Binding, SessionID: sessionID}
		} else {
			var err error
			r, err = s.readRecord(sessionID)
			if err != nil {
				return err
			}
			if r.Retired || r.Availability == Ended {
				regs, err := s.list()
				if err != nil {
					return err
				}
				active := 0
				for _, item := range regs {
					if !item.Retired && item.Availability != Ended {
						active++
					}
				}
				if active >= s.cfg.MaxSessions {
					return ErrLimit
				}
			}
		}
		var err error
		if fresh || r.Retired || r.Availability == Ended {
			if err = s.replaceState(&r); err != nil {
				return err
			}
		}
		r.Attachment, err = next(r.Attachment)
		if err != nil {
			return err
		}
		r.Retired, r.Availability, r.EndedAt = false, Attached, nil
		r.AttachedAt = s.cfg.Now().UTC()
		if err = s.publish(r); err != nil {
			return err
		}
		result = s.handle(r)
		return nil
	})
	return result, err
}

// replaceState prepares a different incarnation before committing registration.
// Old handles remain fenced by the registration record after that commit.
func (s *Store) replaceState(r *Registration) error {
	previous := r.Generation
	g, err := next(previous)
	if err != nil {
		return err
	}
	parent := filepath.Join(s.sessionDir(r.SessionID), "incarnations")
	if err = privateDir(parent, true); err != nil {
		return err
	}
	dir := s.incarnation(r.SessionID, g)
	// A crash before the registration commit may have left this directory.
	// No valid handle could address it yet; never overwrite conflicting data.
	if err = privateDir(dir, true); err != nil {
		return err
	}
	if previous > 0 {
		if err := privateDir(s.incarnation(r.SessionID, previous), false); err != nil {
			return err
		}
		for _, kind := range []PositionKind{Processed, Notified} {
			var p Positions
			err = readJSON(filepath.Join(s.incarnation(r.SessionID, previous), string(kind)+".json"), &p)
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			if err != nil || validatePositions(p) != nil {
				return ErrState
			}
			if err = writeJSON(filepath.Join(dir, string(kind)+".json"), p); err != nil {
				return err
			}
		}
	}
	r.Generation = g
	return nil
}

func (s *Store) Replace(h Handle) (Handle, error) {
	var result Handle
	err := s.locked(func() error {
		r, err := s.check(h, true)
		if err != nil {
			return err
		}
		if err = s.replaceState(&r); err != nil {
			return err
		}
		r.Attachment, err = next(r.Attachment)
		if err != nil {
			return err
		}
		r.AttachedAt = s.cfg.Now().UTC()
		if err = s.publish(r); err != nil {
			return err
		}
		result = s.handle(r)
		return nil
	})
	return result, err
}

// Retire requires the correlated attachment returned to the source host event.
// Reading the latest handle and treating it as an old end event is not valid.
func (s *Store) Retire(h Handle) error {
	return s.locked(func() error {
		r, err := s.check(h, true)
		if err != nil {
			if errors.Is(err, ErrStale) && r.Retired && r.Availability == Ended && r.Generation == h.Generation && r.Attachment == h.Attachment {
				return nil
			}
			return err
		}
		now := s.cfg.Now().UTC()
		r.Retired, r.Availability, r.EndedAt = true, Ended, &now
		return writeJSON(filepath.Join(s.sessionDir(r.SessionID), "registration.json"), r)
	})
}

// MarkUnknown is host metadata, not component liveness. It never releases a
// lease or deletes a registration, and cannot retire a later attach.
func (s *Store) MarkUnknown(h Handle) error {
	return s.locked(func() error {
		r, err := s.check(h, true)
		if err != nil {
			return err
		}
		r.Availability = Unknown
		return writeJSON(filepath.Join(s.sessionDir(r.SessionID), "registration.json"), r)
	})
}

func (s *Store) list() ([]Registration, error) {
	if _, err := os.Lstat(s.base()); errors.Is(err, fs.ErrNotExist) {
		return []Registration{}, nil
	}
	if err := privateDir(s.base(), false); err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(s.base())
	if errors.Is(err, fs.ErrNotExist) {
		return []Registration{}, nil
	}
	if err != nil {
		return nil, ErrState
	}
	result := []Registration{}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".session-write-") {
			if err := privateTemporary(filepath.Join(s.base(), entry.Name())); err != nil {
				return nil, err
			}
			continue
		}
		if entry.Name() == "lease.json" {
			if _, err := s.readLease(); err != nil {
				return nil, err
			}
			continue
		}
		if !entry.IsDir() || !validKey(entry.Name()) {
			return nil, ErrUnsafe
		}
		if err := privateDir(filepath.Join(s.base(), entry.Name()), false); err != nil {
			return nil, err
		}
		var r Registration
		dir := filepath.Join(s.base(), entry.Name())
		if err := readJSON(filepath.Join(dir, "registration.json"), &r); err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				if _, issuedErr := os.Lstat(filepath.Join(dir, "issued.json")); !errors.Is(issuedErr, fs.ErrNotExist) {
					return nil, ErrState
				}
				if err := unpublishedPreparation(dir); err != nil {
					return nil, err
				}
				continue
			}
			return nil, err
		}
		if r.Version != 1 || r.Binding != s.cfg.Binding || !validText(r.SessionID, 256) ||
			Key(r.Binding.App, r.SessionID) != entry.Name() || r.Generation == 0 || r.Attachment == 0 ||
			(r.Availability != Attached && r.Availability != Unknown && r.Availability != Ended) {
			return nil, ErrState
		}
		ok, err := s.issued(r.SessionID)
		if err != nil {
			return nil, err
		}
		if !ok {
			continue
		}
		result = append(result, r)
	}
	return result, nil
}

// List is read-only and intentionally allows the owner to inspect this
// binding's history after revocation. It does not authorize any agent operation.
func (s *Store) List() ([]Registration, error) {
	if err := privateDir(s.cfg.Directory, false); err != nil {
		return nil, err
	}
	if err := privateDir(filepath.Join(s.cfg.Directory, "sessions"), false); err != nil {
		return nil, err
	}
	// Registration files are replaced atomically. This observational listing
	// does not need a manager lock or create lock files in an unused store.
	return s.list()
}
