package users

import "time"

// SetClock makes s take the time from now.
func SetClock(s *Service, now func() time.Time) {
	s.now = now
}
