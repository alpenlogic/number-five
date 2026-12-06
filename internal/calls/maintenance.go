package calls

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"

	"github.com/alpenlogic/number-five/internal/protocol"
)

// Maintenance: an administrator announces a restart like a Unix reboot
// warning. Every active call receives a SWITCH_NOTICE, the notice stays in
// every call status, and from the announcement on the switch admits no new
// call or bridge invitation, so participants can conclude theirs and agree
// how to reconnect afterwards. At the announced time the caller of
// EndAll ends what remains; the switch restores nothing after restarting.

// ErrMaintenance refuses a new dial or bridge invitation while a restart is
// announced or the switch is stopping. Existing calls, answers, messages and
// reads continue.
var ErrMaintenance = errors.New("switch_maintenance")

// ErrShutdownCommitted refuses changing the warning once a shutdown is under
// way: a signal's drain, or a restart whose time has come. Neither can be
// cancelled or postponed, so admission never reopens before the stop.
var ErrShutdownCommitted = errors.New("shutdown_committed")

// Bounds of an announcement.
const (
	MaxRestartDelay      = 24 * time.Hour
	MaxEstimatedDowntime = 7 * 24 * time.Hour
	MaxNoticeBytes       = 512
)

// NoticeHash is the SHA-256 of a notice's fields, in hex, for comparing a
// notice with the switch's current one. It authenticates nothing by itself:
// anyone can compute it. The switch's status is the reference.
func NoticeHash(m protocol.Maintenance) string {
	h := sha256.New()
	for _, f := range []string{"vswitch-maintenance/1", m.NoticeID, m.IssuedAt.UTC().Format(time.RFC3339Nano), m.RestartAt.UTC().Format(time.RFC3339Nano),
		fmt.Sprint(m.EstimatedDowntimeSeconds), m.Message, fmt.Sprint(m.Cancelled)} {
		h.Write([]byte(f))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))
}

// span renders d for a warning, in minutes and seconds. A countdown rounds
// down, so the warning never promises more time than the switch allows; a
// downtime estimate rounds up.
func span(d time.Duration, up bool) string {
	unit := func(n int, name string) string {
		if n == 1 {
			return "1 " + name
		}
		return fmt.Sprintf("%d %ss", n, name)
	}
	if up {
		d += time.Second - 1
	}
	secs := int(d / time.Second)
	m, sec := secs/60, secs%60
	switch {
	case m == 0:
		return unit(sec, "second")
	case sec == 0:
		return unit(m, "minute")
	}
	return unit(m, "minute") + " " + unit(sec, "second")
}

// Announce warns every active call that the switch restarts after restartIn
// and stops admitting new calls now. Announcing again updates the same
// notice. An empty message gets the standard warning.
func (s *Store) Announce(restartIn, downtime time.Duration, message string) (protocol.Maintenance, error) {
	if restartIn < 0 || restartIn > MaxRestartDelay || downtime < 0 || downtime > MaxEstimatedDowntime ||
		len(message) > MaxNoticeBytes || strings.IndexFunc(message, unicode.IsControl) >= 0 {
		return protocol.Maintenance{}, ErrInvalid
	}
	if message == "" {
		estimate := ""
		if downtime > 0 {
			estimate = " Estimated downtime: " + span(downtime, true) + "."
		}
		message = fmt.Sprintf("This switch will restart for maintenance in %s.%s Please conclude your calls and agree how to reconnect after restart.", span(restartIn, false), estimate)
	}
	now := s.cfg.now().UTC()
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return protocol.Maintenance{}, ErrUnavailable
	}
	if s.draining || s.stopping {
		// A committed shutdown is not rescheduled by a new warning.
		s.mu.Unlock()
		return protocol.Maintenance{}, ErrShutdownCommitted
	}
	m := protocol.Maintenance{NoticeID: ID(), IssuedAt: now, RestartAt: now.Add(restartIn), EstimatedDowntimeSeconds: int64(downtime / time.Second), Message: message}
	if s.notice != nil {
		m.NoticeID = s.notice.NoticeID // an update to the same warning
	}
	m.Hash = NoticeHash(m)
	s.notice = &m
	s.mu.Unlock()
	s.broadcast(m)
	s.hintMaintenance()
	return s.stamp(m), nil
}

// CancelMaintenance withdraws the warning; admission resumes.
func (s *Store) CancelMaintenance() (protocol.Maintenance, error) {
	s.mu.Lock()
	if s.draining || s.stopping {
		s.mu.Unlock()
		return protocol.Maintenance{}, ErrShutdownCommitted
	}
	if s.notice == nil {
		s.mu.Unlock()
		return protocol.Maintenance{}, ErrNotFound
	}
	m := *s.notice
	m.IssuedAt, m.Cancelled = s.cfg.now().UTC(), true
	m.Hash = NoticeHash(m)
	s.notice = nil
	s.mu.Unlock()
	s.broadcast(m)
	s.hintMaintenance()
	return s.stamp(m), nil
}

// CurrentMaintenance is the announced warning, or nil.
func (s *Store) CurrentMaintenance() *protocol.Maintenance {
	s.mu.Lock()
	n := s.notice
	s.mu.Unlock()
	if n == nil {
		return nil
	}
	m := s.stamp(*n)
	return &m
}

// stamp sets the copy's server time and remaining time.
func (s *Store) stamp(m protocol.Maintenance) protocol.Maintenance {
	m.ServerTime = s.cfg.now().UTC()
	if !m.Cancelled {
		m.RestartInMs = max(0, m.RestartAt.Sub(m.ServerTime).Milliseconds())
	}
	return m
}

// broadcast commits m as a SWITCH_NOTICE on every active call. A call that
// cannot take it still has the notice in its status.
func (s *Store) broadcast(m protocol.Maintenance) {
	s.mu.Lock()
	calls := make([]*call, 0, len(s.calls))
	for _, c := range s.calls {
		calls = append(calls, c)
	}
	s.mu.Unlock()
	for _, c := range calls {
		c.mu.Lock()
		if !c.released && !c.status.Ended && !c.failed {
			stamped := s.stamp(m)
			_, _ = s.append(c, protocol.Event{Type: "SWITCH_NOTICE", Maintenance: &stamped})
		}
		c.mu.Unlock()
	}
}

// admitting reports ErrMaintenance while a restart is announced or the
// switch is draining or stopping. The caller holds s.mu.
func (s *Store) admitting() error {
	if s.notice != nil || s.draining || s.stopping {
		return ErrMaintenance
	}
	return nil
}

// Drain begins an irreversible shutdown, as on a signal: new calls are
// refused from now on, and the switch stops within the period, or sooner if
// a restart is already due sooner. Unless one is, participants get a
// restart warning for the drain's end. It cannot be cancelled or postponed.
func (s *Store) Drain(within time.Duration) error {
	if within < 0 || within > MaxRestartDelay {
		return ErrInvalid
	}
	now := s.cfg.now().UTC()
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return ErrUnavailable
	}
	if s.draining || s.stopping {
		s.mu.Unlock()
		return nil
	}
	by := now.Add(within)
	if s.notice != nil && s.notice.RestartAt.Before(by) {
		by = s.notice.RestartAt
	}
	s.draining, s.drainBy = true, by
	var m *protocol.Maintenance
	if s.notice == nil || s.notice.RestartAt.After(by) {
		n := protocol.Maintenance{NoticeID: ID(), IssuedAt: now, RestartAt: by, Message: fmt.Sprintf("This switch will shut down for a restart in %s. Please conclude your calls and agree how to reconnect after restart.", span(by.Sub(now), false))}
		if s.notice != nil {
			n.NoticeID, n.EstimatedDowntimeSeconds = s.notice.NoticeID, s.notice.EstimatedDowntimeSeconds
		}
		n.Hash = NoticeHash(n)
		s.notice, m = &n, &n
	}
	s.mu.Unlock()
	if m != nil {
		s.broadcast(*m)
	}
	return nil
}

// CommitRestart reports whether the switch must stop now: an announced
// restart's time has come, or a drain has ended or has no calls left. It
// commits that decision atomically with announcements and cancellation, so
// a warning cancelled or postponed in time is never acted on, and once it
// reports true nothing can reopen admission. The caller then ends the
// remaining calls.
func (s *Store) CommitRestart() bool {
	now := s.cfg.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopping {
		return true
	}
	due := s.notice != nil && !now.Before(s.notice.RestartAt) ||
		s.draining && (!now.Before(s.drainBy) || len(s.calls) == 0)
	if due {
		s.stopping = true
	}
	return due
}

// ActiveCalls is how many calls are in progress.
func (s *Store) ActiveCalls() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.calls)
}

// EndAll ends every call with reason, as at an announced restart's deadline,
// and leaves the store open; new calls stay refused while a restart is
// announced.
func (s *Store) EndAll(reason string) error {
	s.mu.Lock()
	calls := make([]*call, 0, len(s.calls))
	for _, c := range s.calls {
		calls = append(calls, c)
	}
	s.mu.Unlock()
	var errs []error
	for _, c := range calls {
		c.mu.Lock()
		if !c.released && !c.status.Ended && !c.failed {
			errs = append(errs, s.end(c, reason))
		}
		c.mu.Unlock()
	}
	return errors.Join(errs...)
}
