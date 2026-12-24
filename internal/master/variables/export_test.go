package variables

import (
	"context"
	"strings"
	"time"

	"github.com/analitika-tech/myLab/internal/platform/redact"
)

// SetNow makes s take the time from now.
func SetNow(s *Service, now func() time.Time) {
	s.now = now
}

// MaskSetThen returns the mask set of the project with the ID as MaskSet
// does, and runs then once the set is built, before it's cached: then can
// commit a change meanwhile.
func MaskSetThen(ctx context.Context, s *Service, projectID string, then func()) (*redact.Set, error) {
	return s.maskSet(ctx, projectID, func(ctx context.Context, projectID string) (*redact.Set, error) {
		set, err := s.buildMaskSet(ctx, projectID)
		then()
		return set, err
	})
}

// OnInvalidate makes s run f after each Invalidate, with the project's ID,
// and after each InvalidateAll, with "".
// It's set before s is in use.
func OnInvalidate(s *Service, f func(projectID string)) {
	s.invalidated = f
}

// Cached reports whether s caches the mask set of the project with the ID.
func Cached(s *Service, projectID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.masks[projectID]
	return ok && e.set != nil
}

// Entries returns the number of projects of which s keeps a mask set entry.
func Entries(s *Service) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.masks)
}

// Chosen runs choose on rows, each "name project", "name every_project" or
// "name platform_playbooks", in their order, for r, and returns the rows
// that it chose.
func Chosen(rows []string, r Reach) []string {
	return choose(rows, r, func(row string) candidate {
		name, kind, _ := strings.Cut(row, " ")
		if kind == "project" {
			return candidate{name: name}
		}
		return candidate{name: name, platform: true, scope: PlatformScope(kind)}
	})
}
