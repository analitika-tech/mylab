package notes

import "time"

// SetClock sets the service's clock.
func (s *Service) SetClock(now func() time.Time) { s.now = now }
