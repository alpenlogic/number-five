package calls

import (
	"errors"
	"fmt"
	"time"

	"github.com/alpenlogic/number-five/internal/license"
	"github.com/alpenlogic/number-five/internal/protocol"
)

// License expiry: a distributed switch warns its participants for the 15
// days before its license expires, and from expiry admits no new call.
// Calls already in progress continue under their usual rules until they
// end; expiry never drains, ends or limits them, and bridging into them is
// unchanged. The warning is not a maintenance announcement: it has no
// restart time and refuses nothing before expiry.

// ErrLicenseExpired refuses a new dial once the switch's license expired.
var ErrLicenseExpired = errors.New("license_expired")

// licenseSlot places now in the warning schedule: 16 before the window,
// then the days left (15 to 1, rounded up), then 0 from expiry on. The
// caller holds s.mu. Expiry, once seen, is kept: a clock set back never
// reopens admission or restarts the warnings.
func (s *Store) licenseSlot(now time.Time) int {
	if s.cfg.LicenseExpiresAt.IsZero() {
		return 16
	}
	left := s.cfg.LicenseExpiresAt.Sub(now)
	slot := 16
	switch {
	case left <= 0:
		slot = 0
	case left <= license.WarningWindow:
		slot = int((left + 24*time.Hour - 1) / (24 * time.Hour))
	}
	if s.licenseExpired {
		slot = 0
	}
	if slot == 0 {
		s.licenseExpired = true
	}
	return slot
}

// licenseNotice is the warning for slot, or nil outside the window.
func (s *Store) licenseNotice(slot int, now time.Time) *protocol.LicenseNotice {
	if slot > 15 {
		return nil
	}
	at := s.cfg.LicenseExpiresAt.UTC()
	n := &protocol.LicenseNotice{ExpiresAt: at, Expired: slot == 0, ServerTime: now.UTC(), ExpiresInMs: max(0, at.Sub(now).Milliseconds())}
	if n.Expired {
		n.ExpiresInMs = 0
		n.Message = fmt.Sprintf("This switch's license expired at %s. It accepts no new calls; calls in progress continue until they end. The administrator can renew the license.", at.Format(time.RFC3339))
	} else {
		n.Message = fmt.Sprintf("This switch's license expires at %s, in %s. After that it accepts no new calls; calls in progress continue until they end. The administrator can renew the license.", at.Format(time.RFC3339), days(slot))
	}
	return n
}

func days(slot int) string {
	if slot == 1 {
		return "less than 1 day"
	}
	return fmt.Sprintf("less than %d days", slot)
}

// CurrentLicense is the switch's license warning, or nil while none is due.
func (s *Store) CurrentLicense() *protocol.LicenseNotice {
	now := s.cfg.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.licenseNotice(s.licenseSlot(now), now)
}

// RemindLicense commits a license SWITCH_NOTICE on every active call when
// the warning first applies, once a day after, and at expiry: at most 16
// notices however often it is called. Participants joining later find the
// warning in the call status.
func (s *Store) RemindLicense() {
	now := s.cfg.now()
	s.mu.Lock()
	slot := s.licenseSlot(now)
	if slot > 15 || slot >= s.licenseReminded {
		s.mu.Unlock()
		return
	}
	s.licenseReminded = slot
	n := s.licenseNotice(slot, now)
	calls := make([]*call, 0, len(s.calls))
	for _, c := range s.calls {
		calls = append(calls, c)
	}
	s.mu.Unlock()
	for _, c := range calls {
		c.mu.Lock()
		if !c.released && !c.status.Ended && !c.failed {
			copied := *n
			copied.ServerTime = s.cfg.now().UTC()
			if !copied.Expired {
				copied.ExpiresInMs = max(0, copied.ExpiresAt.Sub(copied.ServerTime).Milliseconds())
			}
			_, _ = s.append(c, protocol.Event{Type: "SWITCH_NOTICE", License: &copied})
		}
		c.mu.Unlock()
	}
}

// licensed reports ErrLicenseExpired once the license expired. The caller
// holds s.mu.
func (s *Store) licensed() error {
	if s.licenseSlot(s.cfg.now()) == 0 {
		return ErrLicenseExpired
	}
	return nil
}
