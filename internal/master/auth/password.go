package auth

import (
	"bytes"
	"context"
	"fmt"
	"time"

	"github.com/analitika-tech/myLab/internal/master/apperr"
	"github.com/analitika-tech/myLab/internal/master/audit"
	"github.com/analitika-tech/myLab/internal/master/password"
	"github.com/analitika-tech/myLab/internal/master/store/queries"
	"github.com/analitika-tech/myLab/internal/master/users"
	"github.com/analitika-tech/myLab/internal/platform/secret"
)

var (
	// ErrNoPassword is a password change or reset for a user without a
	// password, as invited users are: they sign in with links.
	ErrNoPassword = apperr.New(apperr.Conflict, "no_password",
		"the user has no password: users who were invited sign in with links")
	// ErrWrongPassword is a password change whose current password is
	// wrong, or that came during a lockout: a 401 invalid_credentials, as
	// a failed sign-in is.
	ErrWrongPassword = apperr.New(apperr.Unauthenticated, "invalid_credentials",
		"the current password is wrong, or too many wrong passwords locked the account for 15 minutes")
)

// ChangePassword changes the password of the user who makes the request
// that ctx carries from current to next, and revokes the user's other
// sessions (DESIGN §6.3).
//
// A user without a password is ErrNoPassword. When next doesn't meet the
// password policy, the error is an apperr.Validation error about
// body.new_password. A wrong current password is ErrWrongPassword, and
// counts towards the lockout as a failed sign-in does; during the lockout,
// the right one is ErrWrongPassword too, without a verification, and
// doesn't count. Each of these failures records user.password_changed with
// the outcome failed and the reason, on its own.
//
// A success stores the new hash and when it changed, resets the lockout,
// revokes the user's sessions but the request's for the reason
// password_changed, and records user.password_changed, all in one write
// transaction.
func (s *Service) ChangePassword(ctx context.Context, current, next secret.Value) error {
	p, err := caller(ctx)
	if err != nil {
		return err
	}
	u, err := s.users.Get(ctx, s.db.Read(), p.ID)
	if err != nil {
		return fmt.Errorf("auth: look up a user: %w", err)
	}
	if !u.HasPassword() {
		return ErrNoPassword
	}
	if err := password.CheckPolicy(next, "body.new_password"); err != nil {
		return err
	}
	now := s.now()
	if u.LockedUntil.After(now) {
		return s.failPasswordChange(ctx, u, reasonLocked, now)
	}
	match, _, err := s.hasher.Verify(ctx, current, u.PasswordHash)
	if err != nil {
		return fmt.Errorf("auth: verify a password: %w", err)
	}
	if !match {
		return s.failPasswordChange(ctx, u, reasonWrongPassword, now)
	}

	// Hashing takes a while, so it's done before the write transaction,
	// which holds the database's one writer.
	hash, err := s.hasher.Hash(ctx, next)
	if err != nil {
		return fmt.Errorf("auth: hash a password: %w", err)
	}
	defer hash.Wipe()
	var reason string
	err = s.db.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		cur, err := s.users.Get(ctx, q, u.ID)
		if err != nil {
			return err
		}
		// Since the verification, the user may have been disabled, locked
		// out by concurrent failures, or given a new password.
		switch {
		case cur.Status != users.Active:
			reason = reasonUserDisabled
		case cur.LockedUntil.After(now):
			reason = reasonLocked
		case !bytes.Equal(cur.PasswordHash.Reveal(), u.PasswordHash.Reveal()):
			reason = reasonPasswordChanged
		}
		if reason != "" {
			return nil
		}
		_, err = s.setPassword(ctx, q, u.ID, hash, p.SessionID, audit.Event{Action: audit.UserPasswordChanged})
		return err
	})
	if err != nil {
		return fmt.Errorf("auth: change a password: %w", err)
	}
	if reason != "" {
		return s.failPasswordChange(ctx, u, reason, now)
	}
	return nil
}

// failPasswordChange finishes a password change of u at now that failed
// for the reason. A wrong password counts towards the lockout. Then it
// records user.password_changed with the outcome failed, in a transaction
// of its own, and returns ErrWrongPassword.
func (s *Service) failPasswordChange(ctx context.Context, u users.User, reason string, now time.Time) error {
	details := audit.Details{"reason": reason}
	if reason == reasonWrongPassword {
		locked, err := s.countFailure(ctx, u.ID, now)
		if err != nil {
			return err
		}
		if locked {
			details["locked"] = true
		}
	}
	err := s.audit.RecordNow(ctx, audit.Event{
		Action:     audit.UserPasswordChanged,
		Outcome:    audit.Failed,
		TargetType: "user",
		TargetID:   u.ID,
		Details:    details,
	})
	if err != nil {
		return fmt.Errorf("auth: record a failed password change: %w", err)
	}
	return ErrWrongPassword
}

// ResetPassword sets the password of the user with the ID to pw, and
// revokes all of the user's sessions, for mylab-master admin
// reset-password: the host operator's way back in (DESIGN §6.3). It
// returns the IDs of the sessions that it revoked.
//
// Only a password can be reset: a user without one is ErrNoPassword. A
// disabled user's can, which doesn't enable them. When pw doesn't meet the
// password policy, the error is an apperr.Validation error about password.
//
// One write transaction stores the new hash and when it changed, clears the
// lockout, revokes the sessions for the reason password_changed, and
// records user.password_reset. Its events name the actor system.
func (s *Service) ResetPassword(ctx context.Context, userID string, pw secret.Value) ([]string, error) {
	if err := password.CheckPolicy(pw, "password"); err != nil {
		return nil, err
	}
	hash, err := s.hasher.Hash(ctx, pw)
	if err != nil {
		return nil, fmt.Errorf("auth: hash a password: %w", err)
	}
	defer hash.Wipe()
	var revoked []string
	err = s.db.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		u, err := s.users.Get(ctx, q, userID)
		if err != nil {
			return err
		}
		if !u.HasPassword() {
			return ErrNoPassword
		}
		revoked, err = s.setPassword(ctx, q, u.ID, hash, "", audit.Event{Action: audit.UserPasswordReset, Actor: audit.System})
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("auth: reset a password: %w", err)
	}
	return revoked, nil
}

// setPassword makes hash the password of the user with the ID, in the
// caller's write transaction q: it stores the hash and when it changed,
// clears the lockout, revokes the user's sessions but the one with the ID
// except, all of them when it's "", and records e about the user with the
// number of sessions revoked. The revocations' events have e's actor. It
// returns the IDs of the sessions that it revoked.
func (s *Service) setPassword(ctx context.Context, q *queries.Queries, userID string, hash secret.Value, except string, e audit.Event) ([]string, error) {
	if err := s.users.SetPassword(ctx, q, userID, hash); err != nil {
		return nil, err
	}
	if err := s.users.SetLockout(ctx, q, userID, users.Lockout{}); err != nil {
		return nil, err
	}
	revoked, err := s.revokeSessions(ctx, q, userID, except, ReasonPasswordChanged, e.Actor)
	if err != nil {
		return nil, err
	}
	e.TargetType, e.TargetID = "user", userID
	e.Details = audit.Details{"sessions_revoked": len(revoked)}
	if err := s.audit.Record(ctx, q, e); err != nil {
		return nil, err
	}
	return revoked, nil
}
