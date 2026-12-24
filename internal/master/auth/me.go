package auth

import (
	"context"

	"github.com/analitika-tech/mylab/internal/master/audit"
	"github.com/analitika-tech/mylab/internal/master/store/queries"
	"github.com/analitika-tech/mylab/internal/master/users"
)

// CurrentUser returns the user who makes the request that ctx carries.
func (s *Service) CurrentUser(ctx context.Context) (users.User, error) {
	p, err := caller(ctx)
	if err != nil {
		return users.User{}, err
	}
	return s.users.Get(ctx, s.db.Read(), p.ID)
}

// AccountUpdate is a change that users make to their own account: the
// fields that aren't nil change.
type AccountUpdate struct {
	// DisplayName is the new display name, normalized before it's stored.
	DisplayName *string
}

// UpdateCurrentUser applies the update to the account of the user who makes
// the request that ctx carries, and returns the user. An invalid display
// name is an apperr.Validation error about body.display_name. An update
// that changes something records user.updated, with the names of the
// fields that changed.
func (s *Service) UpdateCurrentUser(ctx context.Context, upd AccountUpdate) (users.User, error) {
	p, err := caller(ctx)
	if err != nil {
		return users.User{}, err
	}
	if upd.DisplayName == nil {
		return s.CurrentUser(ctx)
	}
	var u users.User
	err = s.db.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		before, err := s.users.Get(ctx, q, p.ID)
		if err != nil {
			return err
		}
		if u, err = s.users.SetDisplayName(ctx, q, p.ID, *upd.DisplayName); err != nil {
			return err
		}
		if u.DisplayName == before.DisplayName {
			return nil
		}
		return s.audit.Record(ctx, q, audit.Event{
			Action:     audit.UserUpdated,
			TargetType: "user",
			TargetID:   p.ID,
			Details:    audit.Details{"fields": []string{"display_name"}},
		})
	})
	if err != nil {
		return users.User{}, err
	}
	return u, nil
}
