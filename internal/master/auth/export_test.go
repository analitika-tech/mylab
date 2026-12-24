package auth

import "time"

// SetClock makes s take the time from now.
func SetClock(s *Service, now func() time.Time) {
	s.now = now
}

// OnTouch makes s call touched after each write of a session's
// last_seen_at.
func OnTouch(s *Service, touched func(sessionID string)) {
	s.touched = touched
}

// SetUserCodes makes d take its user codes, without their hyphens, from
// next.
func SetUserCodes(d *DeviceLogins, next func() string) {
	d.newUserCode = next
}
