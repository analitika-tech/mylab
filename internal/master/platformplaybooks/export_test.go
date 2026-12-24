package platformplaybooks

import "time"

// SetNow makes s take the time from now.
func SetNow(s *Service, now func() time.Time) {
	s.now = now
}
