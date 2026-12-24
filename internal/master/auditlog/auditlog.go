// Package auditlog is the audit log as users read it (DESIGN §6.5): its
// events, filtered and newest first, for those allowed to read them. A user
// who holds audit.read_all reads the whole log, and one who holds
// audit.read in a project reads the project's events. Package audit records
// the events, and keeps them.
package auditlog

import (
	"context"

	"github.com/analitika-tech/mylab/internal/master/apperr"
	"github.com/analitika-tech/mylab/internal/master/audit"
	"github.com/analitika-tech/mylab/internal/master/rbac"
)

// Service lists the events of the audit log for the users allowed to read
// them. It's safe for concurrent use.
type Service struct {
	audit *audit.Recorder
	rbac  *rbac.Service
}

// New returns a Service of the events that recorder records, which
// authorizes with roles.
func New(recorder *audit.Recorder, roles *rbac.Service) *Service {
	return &Service{audit: recorder, rbac: roles}
}

// errEmptyRange is a filter whose time range holds no time.
var errEmptyRange = apperr.New(apperr.Validation, "validation_failed", "the time range is empty").
	WithDetails(apperr.Detail{Location: "query.until", Message: "must be later than since"})

// List returns up to limit of the events that f selects, of every project
// and of none, newest first: from the newest when after is "", and
// otherwise from the one after the event with that ID, the last of the
// previous page. The caller needs audit.read_all. A filter whose Until
// isn't later than its Since is a validation error.
func (s *Service) List(ctx context.Context, f audit.Filter, after string, limit int) ([]audit.Entry, error) {
	if err := s.rbac.CheckPlatform(ctx, rbac.AuditReadAll); err != nil {
		return nil, err
	}
	return s.list(ctx, f, after, limit)
}

// ListProject is List for the events of the project with the ID, whatever
// f.ProjectID is. The caller needs audit.read in the project.
func (s *Service) ListProject(ctx context.Context, projectID string, f audit.Filter, after string, limit int) ([]audit.Entry, error) {
	if err := s.rbac.CheckProject(ctx, rbac.AuditRead, projectID); err != nil {
		return nil, err
	}
	f.ProjectID = projectID
	return s.list(ctx, f, after, limit)
}

// list is List, once the caller is checked.
func (s *Service) list(ctx context.Context, f audit.Filter, after string, limit int) ([]audit.Entry, error) {
	if !f.Since.IsZero() && !f.Until.IsZero() && !f.Until.After(f.Since) {
		return nil, errEmptyRange
	}
	return s.audit.List(ctx, f, after, limit)
}
