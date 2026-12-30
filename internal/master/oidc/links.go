package oidc

import (
	"context"
	"fmt"
	"time"

	"github.com/analitika-tech/mylab/internal/master/apperr"
	"github.com/analitika-tech/mylab/internal/master/audit"
	"github.com/analitika-tech/mylab/internal/master/auth"
	"github.com/analitika-tech/mylab/internal/master/store"
	"github.com/analitika-tech/mylab/internal/master/store/queries"
)

// ErrLinkNotFound is a link that doesn't exist, or isn't the user's.
var ErrLinkNotFound = apperr.New(apperr.NotFound, "oidc_link_not_found", "the link doesn't exist")

// Link is an identity at a provider that signs a user in.
type Link struct {
	ID       string
	Provider auth.Provider
	// Subject is the provider's ID of the identity.
	Subject string
	// Email is the verified address that made the link.
	Email        string
	CreatedAt    time.Time
	LastSignInAt time.Time
}

// ListUserLinks returns up to limit of the links of the user with the ID,
// read through q, in the order of their IDs, from the one after the ID
// after. The caller authorizes it.
func (s *Service) ListUserLinks(ctx context.Context, q *queries.Queries, userID, after string, limit int) ([]Link, error) {
	rows, err := q.ListUserOIDCLinks(ctx, queries.ListUserOIDCLinksParams{UserID: userID, AfterID: after, RowLimit: int64(limit)})
	if err != nil {
		return nil, fmt.Errorf("oidc: list the links of the user %s: %w", userID, err)
	}
	list := make([]Link, len(rows))
	for i, r := range rows {
		l := r.OIDCLink
		list[i] = Link{
			ID: l.ID, Provider: auth.Provider{ID: l.ProviderID, Name: r.ProviderName}, Subject: l.Subject, Email: l.Email,
			CreatedAt: store.TimeFromDB(l.CreatedAt), LastSignInAt: store.TimeFromDB(l.LastSignInAt),
		}
	}
	return list, nil
}

// Unlink deletes the link with the ID of the user with the ID userID, in the
// caller's write transaction q, ends the user's sessions that the provider
// started, and records user.oidc_unlinked. The caller authorizes it. One that
// isn't the user's is ErrLinkNotFound. The user's other sessions go on, and
// the next identity at the provider with the user's verified email address is
// linked again.
func (s *Service) Unlink(ctx context.Context, q *queries.Queries, userID, id string) error {
	l, err := q.DeleteUserOIDCLink(ctx, queries.DeleteUserOIDCLinkParams{ID: id, UserID: userID})
	if err != nil {
		return linkErrors.Translate(err)
	}
	p, err := q.GetOIDCProvider(ctx, l.ProviderID)
	if err != nil {
		return err
	}
	if _, err := s.Sessions.EndProviderSessions(ctx, q, l.ProviderID, userID, auth.ReasonUnlinked); err != nil {
		return err
	}
	return s.recordLink(ctx, q, audit.UserOIDCUnlinked, audit.Actor{}, l, p.Name)
}

// UserRemoved deletes the links of the user with the ID, in the transaction
// q of their removal.
func (s *Service) UserRemoved(ctx context.Context, q *queries.Queries, userID string) error {
	if err := q.DeleteUserOIDCLinks(ctx, userID); err != nil {
		return fmt.Errorf("oidc: delete the links of the user %s: %w", userID, err)
	}
	return nil
}

// recordLink records the action of the actor, the zero Actor for the
// request's principal, about the link of a user to the provider.
func (s *Service) recordLink(ctx context.Context, q *queries.Queries, action audit.Action, actor audit.Actor, l queries.OIDCLink, provider string) error {
	return s.Audit.Record(ctx, q, audit.Event{
		Action:     action,
		Actor:      actor,
		TargetType: "user",
		TargetID:   l.UserID,
		Details:    audit.Details{"link_id": l.ID, "provider_id": l.ProviderID, "provider": provider},
	})
}
