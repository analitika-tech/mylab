package invites

import "time"

// SetClock makes s take the time from now.
func SetClock(s *Service, now func() time.Time) {
	s.now = now
}

// AfterChecks makes Create call f between its checks and its write
// transaction.
func AfterChecks(s *Service, f func()) {
	s.afterChecks = f
}
