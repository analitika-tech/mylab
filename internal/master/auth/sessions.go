package auth

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/analitika-tech/mylab/internal/master/audit"
	"github.com/analitika-tech/mylab/internal/master/ids"
	"github.com/analitika-tech/mylab/internal/master/lifecycle"
	"github.com/analitika-tech/mylab/internal/master/request"
	"github.com/analitika-tech/mylab/internal/master/store"
	"github.com/analitika-tech/mylab/internal/master/store/queries"
	"github.com/analitika-tech/mylab/internal/master/token"
	"github.com/analitika-tech/mylab/internal/master/users"
	"github.com/analitika-tech/mylab/internal/platform/secret"
)

// CreateSession creates a session of the user with the ID, who signed in
// with the method, in the caller's write transaction q, and returns its
// token and the session. The token is for the user's eyes only: the master
// keeps its hash. The session expires the maximum age from now, and keeps
// the client IP address and User-Agent of the request that ctx carries.
//
// The caller checks that the user may sign in, and records how they did.
func (s *Service) CreateSession(ctx context.Context, q *queries.Queries, userID string, method Method) (secret.Value, Session, error) {
	return s.createSession(ctx, q, userID, method, sessionOptions{})
}

// CreateProviderSession is CreateSession for a sign-in through the OpenID
// Connect provider p, with the method oidc (LATER-06).
func (s *Service) CreateProviderSession(ctx context.Context, q *queries.Queries, userID string, p Provider) (secret.Value, Session, error) {
	return s.createSession(ctx, q, userID, MethodOIDC, sessionOptions{provider: &p})
}

// sessionOptions are what only some sign-ins have.
type sessionOptions struct {
	// clientName is the name of a device login's client, or nil.
	clientName *string
	// mfa is whether the sign-in passed MFA.
	mfa bool
	// provider is the provider of a sign-in with the method oidc, or nil.
	provider *Provider
	// approvedProviderID is the ID of the provider that the session that
	// approved a device login leaves MFA to, or nil.
	approvedProviderID *string
}

// createSession is CreateSession, with the sign-in's options.
func (s *Service) createSession(ctx context.Context, q *queries.Queries, userID string, method Method, o sessionOptions) (secret.Value, Session, error) {
	if !method.Valid() {
		return secret.Value{}, Session{}, fmt.Errorf("auth: unknown sign-in method %q", method)
	}
	now := s.now()
	tok, hash := token.New(token.Session)
	params := queries.CreateSessionParams{
		ID:         ids.New(),
		UserID:     userID,
		TokenHash:  hash,
		Method:     string(method),
		ClientName: o.clientName,
		CreatedAt:  store.TimeToDB(now),
		LastSeenAt: store.TimeToDB(now),
		ExpiresAt:  store.TimeToDB(now.Add(s.cfg.MaxAge)),

		ApprovedProviderID: o.approvedProviderID,
	}
	if o.provider != nil {
		params.ProviderID, params.ProviderName = &o.provider.ID, &o.provider.Name
	}
	if o.mfa {
		params.MfaVerifiedAt = new(store.TimeToDB(now))
	}
	info := request.FromContext(ctx)
	if info.ClientIP.IsValid() {
		params.Ip = new(info.ClientIP.String())
	}
	if info.UserAgent != "" {
		params.UserAgent = new(truncate(info.UserAgent, maxUserAgentLen))
	}
	row, err := q.CreateSession(ctx, params)
	if err != nil {
		tok.Wipe()
		return secret.Value{}, Session{}, fmt.Errorf("auth: create a session: %w", err)
	}
	return tok, s.sessionOf(row), nil
}

// Authenticate returns the principal that a session token authenticates:
// it's the authenticator of mls_ tokens (DESIGN §6.1). The principal is the
// session's user, with the method session and the session's ID.
//
// The token must be a session's whose session isn't revoked, whose
// expires_at and last_seen_at plus the idle timeout are both in the future,
// and whose user is active. Otherwise the error is ErrSessionInvalid,
// whatever the reason.
//
// Authenticate writes when the session was last seen, at most once a minute,
// however many requests use it concurrently.
func (s *Service) Authenticate(ctx context.Context, tok secret.Value) (request.Principal, error) {
	t := tok.Reveal()
	if !token.Session.Valid(t) {
		return request.Principal{}, ErrSessionInvalid
	}
	row, err := s.db.Read().GetSessionByTokenHash(ctx, token.Hash(t))
	if errors.Is(err, sql.ErrNoRows) {
		return request.Principal{}, ErrSessionInvalid
	}
	if err != nil {
		return request.Principal{}, fmt.Errorf("auth: look up a session: %w", err)
	}
	now := s.now()
	if !s.live(now, row.RevokedAt, row.ExpiresAt, row.LastSeenAt, row.UserStatus) {
		return request.Principal{}, ErrSessionInvalid
	}
	if now.Sub(store.TimeFromDB(row.LastSeenAt)) >= touchEvery {
		s.touch(ctx, row.ID, now)
	}
	return request.Principal{
		Kind:       request.User,
		ID:         row.UserID,
		Email:      row.UserEmail,
		Method:     request.MethodSession,
		SessionID:  row.ID,
		MFAEnabled: row.UserMfa != 0,
		// By the session, never by the user: their other sessions are
		// asked for MFA as anyone's are.
		MFADelegated: Method(row.Method) == MethodOIDC || row.ApprovedProviderID != nil,
	}, nil
}

// CheckSession checks that the session with the ID is still valid, by the
// rules of Authenticate, for the guard of a stream that the session opened
// (DESIGN §5): it returns ErrSessionInvalid when it isn't. The check counts
// as the session's activity, as a request does: it writes when the session
// was last seen, at most once a minute.
func (s *Service) CheckSession(ctx context.Context, sessionID string) error {
	row, err := s.db.Read().GetSessionByID(ctx, sessionID)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrSessionInvalid
	}
	if err != nil {
		return fmt.Errorf("auth: look up a session: %w", err)
	}
	now := s.now()
	if !s.live(now, row.RevokedAt, row.ExpiresAt, row.LastSeenAt, row.UserStatus) {
		return ErrSessionInvalid
	}
	if now.Sub(store.TimeFromDB(row.LastSeenAt)) >= touchEvery {
		s.touch(ctx, row.ID, now)
	}
	return nil
}

// live reports whether a session is live at now: it isn't revoked, its
// expires_at and its last_seen_at plus the idle timeout are both after now,
// and its user is active.
func (s *Service) live(now time.Time, revokedAt *int64, expiresAt, lastSeenAt int64, userStatus string) bool {
	return revokedAt == nil &&
		now.Before(store.TimeFromDB(expiresAt)) &&
		now.Before(store.TimeFromDB(lastSeenAt).Add(s.cfg.IdleTimeout)) &&
		users.Status(userStatus) == users.Active
}

// touch writes that a request used the session with the ID at now, unless
// another request is writing it already. The write itself happens only when
// last_seen_at is at least a minute old, so of the requests that found it
// stale, only the first writes it. A failed write leaves last_seen_at as it
// was: the request goes on, and the next one tries again.
func (s *Service) touch(ctx context.Context, id string, now time.Time) {
	if _, busy := s.touching.LoadOrStore(id, struct{}{}); busy {
		return
	}
	defer s.touching.Delete(id)
	var n int64
	err := s.db.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		var err error
		n, err = q.TouchSession(ctx, queries.TouchSessionParams{
			ID:         id,
			LastSeenAt: store.TimeToDB(now),
			StaleAt:    store.TimeToDB(now.Add(-touchEvery)),
		})
		return err
	})
	switch {
	case err != nil && ctx.Err() == nil:
		s.log.Warn("can't record when a session was last seen", "session_id", id, "error", err.Error())
	case err == nil && n > 0 && s.touched != nil:
		s.touched(id)
	}
}

// ListOwnSessions returns up to limit of the live sessions of the user who
// makes the request that ctx carries, in the order of their IDs, which is
// the order of their creation: from the one after the ID after, or from the
// first when after is "".
func (s *Service) ListOwnSessions(ctx context.Context, after string, limit int) ([]Session, error) {
	p, err := caller(ctx)
	if err != nil {
		return nil, err
	}
	now := s.now()
	rows, err := s.db.Read().ListLiveUserSessions(ctx, queries.ListLiveUserSessionsParams{
		UserID:    p.ID,
		AfterID:   after,
		Now:       store.TimeToDB(now),
		SeenAfter: store.TimeToDB(now.Add(-s.cfg.IdleTimeout)),
		RowLimit:  int64(limit),
	})
	if err != nil {
		return nil, fmt.Errorf("auth: list the sessions: %w", err)
	}
	sessions := make([]Session, len(rows))
	for i, row := range rows {
		sessions[i] = s.sessionOf(row)
	}
	return sessions, nil
}

// RevokeOwnSession revokes a session of the user who makes the request that
// ctx carries, possibly the request's own, and records session.revoked.
// Another user's session, and one that's revoked or past its expiry
// already, is ErrSessionNotFound.
func (s *Service) RevokeOwnSession(ctx context.Context, id string) error {
	p, err := caller(ctx)
	if err != nil {
		return err
	}
	return s.db.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		return s.RevokeSession(ctx, q, p.ID, id, ReasonRevokedByUser)
	})
}

// SignOut revokes the session of the request that ctx carries, and records
// auth.signed_out. Signing out of a session that a concurrent request just
// revoked does nothing.
func (s *Service) SignOut(ctx context.Context) error {
	p, err := caller(ctx)
	if err != nil {
		return err
	}
	if p.SessionID == "" {
		return errNoSession
	}
	return s.db.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		err := s.revoke(ctx, q, p.ID, p.SessionID, ReasonSignedOut, audit.AuthSignedOut)
		if errors.Is(err, ErrSessionNotFound) {
			return nil
		}
		return err
	})
}

// RevokeSession revokes the session with the ID of the user with the ID
// userID, for the reason, in the caller's write transaction q, and records
// session.revoked. The audit event's actor is the request's principal. A
// session that isn't the user's, or that's revoked or expired already, is
// ErrSessionNotFound. A session that only idled out is revoked, so that a
// longer idle timeout can't revive it.
func (s *Service) RevokeSession(ctx context.Context, q *queries.Queries, userID, id string, reason Reason) error {
	return s.revoke(ctx, q, userID, id, reason, audit.SessionRevoked)
}

// revoke is RevokeSession, recording the action.
func (s *Service) revoke(ctx context.Context, q *queries.Queries, userID, id string, reason Reason, action audit.Action) error {
	n, err := q.RevokeSession(ctx, queries.RevokeSessionParams{
		ID:     id,
		UserID: userID,
		Now:    store.TimeToDB(s.now()),
		Reason: string(reason),
	})
	if err != nil {
		return fmt.Errorf("auth: revoke a session: %w", err)
	}
	if n == 0 {
		return ErrSessionNotFound
	}
	return s.recordRevoked(ctx, q, userID, id, reason, action, audit.Actor{})
}

// RevokeSessions revokes the sessions of the user with the ID userID, but
// the one with the ID except, or all of them when except is "", for the
// reason, in the caller's write transaction q, and records session.revoked
// for each, as RevokeSession does. It returns the IDs of the sessions that
// it revoked: those that weren't revoked or expired already.
//
// What ends a user's sessions also ends the device logins that they
// approved and that aren't redeemed yet, and deletes the pending second
// steps of their sign-ins (LATER-05), which would become sessions (DESIGN
// §6.3): so RevokeSessions ends those too, whatever except is.
func (s *Service) RevokeSessions(ctx context.Context, q *queries.Queries, userID, except string, reason Reason) ([]string, error) {
	return s.revokeSessions(ctx, q, userID, except, reason, audit.Actor{})
}

// revokeSessions is RevokeSessions, whose events name the actor: the zero
// Actor for the request's principal.
func (s *Service) revokeSessions(ctx context.Context, q *queries.Queries, userID, except string, reason Reason, actor audit.Actor) ([]string, error) {
	revoked, err := q.RevokeUserSessions(ctx, queries.RevokeUserSessionsParams{
		UserID:   userID,
		ExceptID: except,
		Now:      store.TimeToDB(s.now()),
		Reason:   string(reason),
	})
	if err != nil {
		return nil, fmt.Errorf("auth: revoke the sessions of user %s: %w", userID, err)
	}
	if _, err := q.RevokeApprovedDeviceLogins(ctx, userID); err != nil {
		return nil, fmt.Errorf("auth: end the approved device logins of user %s: %w", userID, err)
	}
	// And the second steps that a first factor started, which would become
	// sessions too (LATER-05).
	if err := q.DeleteUserMFAChallenges(ctx, userID); err != nil {
		return nil, fmt.Errorf("auth: delete the pending second steps of user %s: %w", userID, err)
	}
	for _, id := range revoked {
		if err := s.recordRevoked(ctx, q, userID, id, reason, audit.SessionRevoked, actor); err != nil {
			return nil, err
		}
	}
	return revoked, nil
}

// EndProviderSessions revokes the sessions that sign-ins through the OpenID
// Connect provider with the ID started (LATER-06), those of the user with the
// ID userID, or everyone's when it's "", for the reason, in the caller's
// write transaction q, and records session.revoked for each. It returns how
// many it revoked. The users' sessions of other methods go on, those of
// device logins and personal access tokens included, as when a user revokes
// one session. As RevokeSessions does, it ends the device logins that aren't
// redeemed yet, here those that the provider's sessions approved: they'd
// become sessions.
func (s *Service) EndProviderSessions(ctx context.Context, q *queries.Queries, providerID, userID string, reason Reason) (int, error) {
	revoked, err := q.RevokeProviderSessions(ctx, queries.RevokeProviderSessionsParams{
		ProviderID: providerID,
		UserID:     userID,
		Now:        store.TimeToDB(s.now()),
		Reason:     string(reason),
	})
	if err != nil {
		return 0, fmt.Errorf("auth: revoke the sessions of the provider %s: %w", providerID, err)
	}
	if _, err := q.RevokeProviderDeviceLogins(ctx, queries.RevokeProviderDeviceLoginsParams{ProviderID: providerID, UserID: userID}); err != nil {
		return 0, fmt.Errorf("auth: end the device logins approved through the provider %s: %w", providerID, err)
	}
	for _, r := range revoked {
		if err := s.recordRevoked(ctx, q, r.UserID, r.ID, reason, audit.SessionRevoked, audit.Actor{}); err != nil {
			return 0, err
		}
	}
	return len(revoked), nil
}

// recordRevoked records the action of the actor, the zero Actor for the
// request's principal, about the session with the ID, which was revoked
// for the reason.
func (s *Service) recordRevoked(ctx context.Context, q *queries.Queries, userID, id string, reason Reason, action audit.Action, actor audit.Actor) error {
	return s.audit.Record(ctx, q, audit.Event{
		Action:     action,
		Actor:      actor,
		TargetType: sessionTarget,
		TargetID:   id,
		Details:    audit.Details{"user_id": userID, "reason": string(reason)},
	})
}

// DeleteEndedSessions deletes the sessions that ended more than 30 days
// ago: those revoked, expired or idle since then. It deletes them in
// batches of a transaction each, and returns how many it deleted.
func (s *Service) DeleteEndedSessions(ctx context.Context) (int64, error) {
	endedBefore := s.now().Add(-endedRetention)
	var total int64
	for {
		var n int64
		err := s.db.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
			var err error
			n, err = q.DeleteEndedSessions(ctx, queries.DeleteEndedSessionsParams{
				EndedBefore: store.TimeToDB(endedBefore),
				IdleBefore:  store.TimeToDB(endedBefore.Add(-s.cfg.IdleTimeout)),
				RowLimit:    cleanupBatch,
			})
			return err
		})
		total += n
		if err != nil {
			return total, fmt.Errorf("auth: delete the ended sessions: %w", err)
		}
		if n < cleanupBatch {
			return total, nil
		}
	}
}

// CleanupJob returns the lifecycle component that deletes the sessions that
// ended more than 30 days ago: in the background at startup, and then every
// hour.
func (s *Service) CleanupJob() *lifecycle.Periodic {
	return lifecycle.NewPeriodic(s.log, "session cleanup", cleanupEvery, func(ctx context.Context) error {
		n, err := s.DeleteEndedSessions(ctx)
		if n > 0 {
			s.log.Info("deleted the sessions that ended more than 30 days ago", "count", n)
		}
		return err
	})
}

// sessionOf returns the session that a row of the sessions table stores.
func (s *Service) sessionOf(r queries.Session) Session {
	lastSeen := store.TimeFromDB(r.LastSeenAt)
	se := Session{
		ID:            r.ID,
		UserID:        r.UserID,
		Method:        Method(r.Method),
		CreatedAt:     store.TimeFromDB(r.CreatedAt),
		LastSeenAt:    lastSeen,
		ExpiresAt:     store.TimeFromDB(r.ExpiresAt),
		IdleExpiresAt: lastSeen.Add(s.cfg.IdleTimeout),
		MFA:           r.MfaVerifiedAt != nil,
	}
	if r.ClientName != nil {
		se.ClientName = *r.ClientName
	}
	if r.ProviderID != nil && r.ProviderName != nil {
		se.Provider = &Provider{ID: *r.ProviderID, Name: *r.ProviderName}
	}
	return se
}
