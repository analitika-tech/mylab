package projects

import (
	"context"
	"time"

	"github.com/analitika-tech/mylab/internal/master/store/queries"
)

// AfterKey makes s call fn in the transaction of each Create, once the
// project's DEK exists: an error from fn fails the creation there.
func AfterKey(s *Service, fn func(ctx context.Context, q *queries.Queries, projectID string) error) {
	s.afterKey = fn
}

// SetNow makes s take the time from now.
func SetNow(s *Service, now func() time.Time) {
	s.now = now
}
