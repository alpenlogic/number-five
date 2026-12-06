package agentsession

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// Lease is local adapter coordination, not a switch call or call-age limit.
// A future adapter must select shared/exclusive policy from the authoritative
// assignment and call CheckLease for exclusive operations. This package alone
// does not wire or enable either mode in an MCP host.
type Lease struct {
	Version      int           `json:"version"`
	Binding      Binding       `json:"binding"`
	SessionID    string        `json:"sessionId"`
	Registration uint64        `json:"registrationGeneration"`
	Generation   uint64        `json:"leaseGeneration"`
	Since        time.Time     `json:"since"`
	Term         time.Duration `json:"term"`
	ExpiresAt    *time.Time    `json:"expiresAt,omitempty"`
}

func (s *Store) leasePath() string { return filepath.Join(s.base(), "lease.json") }

func (s *Store) readLease() (Lease, error) {
	var l Lease
	err := readJSON(s.leasePath(), &l)
	if err != nil {
		return l, err
	}
	if l.Version != 1 || l.Binding != s.cfg.Binding || !validText(l.SessionID, 256) || l.Registration == 0 || l.Generation == 0 ||
		l.Term < 0 || (l.Term == 0) != (l.ExpiresAt == nil) {
		return l, ErrState
	}
	return l, nil
}

func (s *Store) expired(l Lease) bool { return l.ExpiresAt != nil && !s.cfg.Now().Before(*l.ExpiresAt) }

// Replacement retains the logical session's existing term and lease token.
// If a crash interrupts this update, the next attach/acquire repairs it;
// another session must never treat a registration mismatch as a free number.
func (s *Store) repairHeldLease(r Registration) error {
	l, err := s.readLease()
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if l.SessionID != r.SessionID || l.Registration == r.Generation {
		return nil
	}
	if l.Registration > r.Generation {
		return ErrState
	}
	l.Registration = r.Generation
	return writeJSON(s.leasePath(), l)
}

func (s *Store) makeLease(h Handle, oldGeneration uint64, term time.Duration) (Lease, error) {
	g, err := next(oldGeneration)
	if err != nil {
		return Lease{}, err
	}
	l := Lease{Version: 1, Binding: s.cfg.Binding, SessionID: h.SessionID, Registration: h.Generation, Generation: g, Since: s.cfg.Now().UTC(), Term: term}
	if term > 0 {
		until := l.Since.Add(term)
		l.ExpiresAt = &until
	}
	return l, writeJSON(s.leasePath(), l)
}

// AcquireLease does not evict an attached/unknown holder due to age, polling or
// lock state. Term zero disables expiry; nonzero expiry must be operator-chosen.
// Reusing a current lease does not renew it or change its configured term.
func (s *Store) AcquireLease(h Handle, term time.Duration) (Lease, error) {
	if term < 0 {
		return Lease{}, ErrInvalid
	}
	var result Lease
	err := s.locked(func() error {
		if _, err := s.check(h, false); err != nil {
			return err
		}
		l, err := s.readLease()
		if errors.Is(err, fs.ErrNotExist) {
			result, err = s.makeLease(h, 0, term)
			return err
		}
		if err != nil {
			return err
		}
		if l.SessionID == h.SessionID && !s.expired(l) {
			if l.Registration != h.Generation {
				r, err := s.readRegistration(h.SessionID)
				if err != nil {
					return err
				}
				if err = s.repairHeldLease(r); err != nil {
					return err
				}
				l, err = s.readLease()
				if err != nil {
					return err
				}
			}
			result = l
			return nil
		}
		old, err := s.readRegistration(l.SessionID)
		if err != nil {
			return err
		}
		if !s.expired(l) && !old.Retired && old.Availability != Ended {
			return ErrInUse
		}
		result, err = s.makeLease(h, l.Generation, term)
		return err
	})
	return result, err
}

// componentNames are the processes that may act for a chat on its number.
// Each holds its own lock file in the chat's incarnation directory for as long
// as it runs (AcquireComponent).
var componentNames = []string{"mcp", "wait", "adapter"}

// ReclaimLease is AcquireLease that may also take the number from a holder
// with no vPhone component left: the account holder's policy is that a chat whose 5XB processes have all exited has hung up, whether or
// not its window is still open. It reports whether it took the number that way.
//
// Only kernel locks count as evidence, never PIDs, clocks or ages. The holder
// must have activated, shown by its mcp.lock file existing: a holder whose MCP
// has not yet pinned it, or one from a release that never took that lock, is
// left alone. Every component lock the holder has must then be free. The locks
// are taken non-blocking and held, under the session lock, until the holder's
// registration is retired and the lease generation has moved on, so no
// component of the old holder can start or act in between. Anything else,
// including a lock file that is unsafe or cannot be locked, returns ErrInUse.
func (s *Store) ReclaimLease(h Handle, term time.Duration) (Lease, bool, error) {
	if term < 0 {
		return Lease{}, false, ErrInvalid
	}
	var result Lease
	reclaimed := false
	err := s.locked(func() error {
		if _, err := s.check(h, false); err != nil {
			return err
		}
		l, err := s.readLease()
		if err != nil || l.SessionID == h.SessionID || s.expired(l) {
			return ErrInUse // AcquireLease already decided these cases
		}
		old, err := s.readRegistration(l.SessionID)
		if err != nil || old.Retired || old.Availability == Ended || old.Generation != l.Registration {
			return ErrInUse
		}
		release, err := s.holdComponents(old.SessionID, old.Generation)
		if err != nil {
			return ErrInUse
		}
		defer release()
		now := s.cfg.Now().UTC()
		old.Retired, old.Availability, old.EndedAt = true, Ended, &now
		if err := writeJSON(filepath.Join(s.sessionDir(old.SessionID), "registration.json"), old); err != nil {
			return err
		}
		if result, err = s.makeLease(h, l.Generation, term); err != nil {
			return err
		}
		reclaimed = true
		return nil
	})
	return result, reclaimed, err
}

// holdComponents locks every component lock file in a chat incarnation's
// directory, non-blocking, and returns the function that releases them. It
// fails unless every directory from the number's session base down to the
// incarnation is private and not a link (so the files locked are the ones the
// holder's components lock), mcp.lock exists, and no lock is held elsewhere.
func (s *Store) holdComponents(sessionID string, gen uint64) (func(), error) {
	dir := s.incarnation(sessionID, gen)
	for _, d := range []string{s.base(), s.sessionDir(sessionID), filepath.Dir(dir), dir} {
		if err := privateDir(d, false); err != nil {
			return nil, err
		}
	}
	var held []*os.File
	release := func() {
		for _, f := range held {
			f.Close()
		}
	}
	for _, name := range componentNames {
		f, err := openPrivate(filepath.Join(dir, name+".lock"), syscall.O_RDWR)
		if errors.Is(err, fs.ErrNotExist) && name != "mcp" {
			continue
		}
		if err != nil {
			release()
			return nil, ErrInUse
		}
		held = append(held, f)
		if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
			release()
			return nil, ErrInUse
		}
	}
	return release, nil
}

func (s *Store) checkLease(h Handle, expected uint64) (Lease, error) {
	if _, err := s.check(h, false); err != nil {
		return Lease{}, err
	}
	l, err := s.readLease()
	if err != nil {
		return l, err
	}
	if l.Generation != expected || l.SessionID != h.SessionID || l.Registration != h.Generation {
		return l, ErrConflict
	}
	if s.expired(l) {
		return l, ErrExpired
	}
	return l, nil
}

// CurrentLease reads the number's lease, whoever holds it. It may name a chat
// that has since ended.
func (s *Store) CurrentLease() (l Lease, err error) {
	err = s.locked(func() error { l, err = s.readLease(); return err })
	return l, err
}

func (s *Store) CheckLease(h Handle, expected uint64) error {
	return s.locked(func() error { _, err := s.checkLease(h, expected); return err })
}

// Takeover is an explicit compare-and-swap primitive for a human-authorized
// caller. The package cannot infer user intent. A stale request cannot evict a
// lease granted after the owner reviewed the expected lease generation.
func (s *Store) Takeover(h Handle, expected uint64, term time.Duration) (Lease, error) {
	if expected == 0 || term < 0 {
		return Lease{}, ErrInvalid
	}
	var result Lease
	err := s.locked(func() error {
		if _, err := s.check(h, false); err != nil {
			return err
		}
		l, err := s.readLease()
		if err != nil {
			return err
		}
		if l.Generation != expected {
			return ErrConflict
		}
		result, err = s.makeLease(h, l.Generation, term)
		return err
	})
	return result, err
}

type Evidence string

const (
	HostStart  Evidence = "host-start"
	HostPrompt Evidence = "host-prompt"
	HostTool   Evidence = "host-attributed-tool"
)

// RenewLease requires host-attributed activity supplied by a verified adapter,
// not poller activity. It does not revive a lease that has already expired.
func (s *Store) RenewLease(h Handle, expected uint64, evidence Evidence) (Lease, error) {
	if evidence != HostStart && evidence != HostPrompt && evidence != HostTool {
		return Lease{}, ErrInvalid
	}
	var result Lease
	err := s.locked(func() error {
		l, err := s.checkLease(h, expected)
		if err != nil {
			return err
		}
		if l.Term > 0 {
			until := s.cfg.Now().UTC().Add(l.Term)
			l.ExpiresAt = &until
		}
		if err = writeJSON(s.leasePath(), l); err != nil {
			return err
		}
		result = l
		return nil
	})
	return result, err
}
