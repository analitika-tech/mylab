package jobs

import (
	"context"
	"time"
)

// SetNow makes s take the time from now.
func SetNow(s *Service, now func() time.Time) {
	s.now = now
}

// FireDue fires the jobs that are due, as a tick of the loop does.
func FireDue(ctx context.Context, s *Service) {
	s.fireDue(ctx)
}
