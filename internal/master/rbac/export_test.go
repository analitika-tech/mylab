package rbac

import (
	"context"
	"time"
)

// SetNow makes s take the time from now.
func SetNow(s *Service, now func() time.Time) {
	s.now = now
}

// AfterLoad makes s call fn after each load of a user's effective
// permissions reads the database, and before s caches what it read: what a
// change that commits during the load does.
func AfterLoad(s *Service, fn func()) {
	load := s.load
	s.load = func(ctx context.Context, userID string) (Effective, error) {
		e, err := load(ctx, userID)
		fn()
		return e, err
	}
}

// Deny denies p as a check does, in the project with the ID, or in the
// platform when projectID is "". It denies a principal whom no check
// resolves, such as one whose denial can't be recorded.
func Deny(ctx context.Context, s *Service, p Permission, projectID string) error {
	def, ok := Lookup(p)
	if !ok {
		panic("rbac: Deny of " + string(p) + ", which isn't in the catalog")
	}
	return s.deny(ctx, def, projectID)
}
