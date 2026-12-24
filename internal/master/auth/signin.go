package auth

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/analitika-tech/mylab/internal/master/audit"
	"github.com/analitika-tech/mylab/internal/master/store/queries"
	"github.com/analitika-tech/mylab/internal/master/users"
	"github.com/analitika-tech/mylab/internal/platform/secret"
)

// The reasons of a failed sign-in, which its audit event records and its
// answer never shows.
const (
	reasonUnknownEmail  = "unknown_email"
	reasonNoPassword    = "no_password"
	reasonWrongPassword = "wrong_password"
	reasonUserDisabled  = "user_disabled"
	reasonLocked        = "locked"
	// reasonPasswordChanged is a password that matched the user's hash,
	// which changed before the sign-in could finish.
	reasonPasswordChanged = "password_changed"
)

// countTimeout bounds the counting of a failed sign-in, which a canceled
// context doesn't stop: a client that hangs up still has its failure
// counted.
const countTimeout = 10 * time.Second

// SignIn is a successful sign-in, or its first step.
type SignIn struct {
	// Token is the new session's token, for the user's eyes only: wipe it
	// once it's shown.
	Token   secret.Value
	Session Session
	// User is the user who signed in, as of the sign-in.
	User users.User
	// Challenge, for a user with MFA on, is the second step that the
	// first factor answered with in place of a session: Token and Session
	// are empty, and Complete finishes the sign-in (LATER-05).
	Challenge *Challenge
}

// Wipe wipes the sign-in's tokens.
func (si *SignIn) Wipe() {
	si.Token.Wipe()
	if si.Challenge != nil {
		si.Challenge.Token.Wipe()
	}
}

// SignInWithPassword signs in the user who has the email address with the
// password, and creates a session (DESIGN §6.3).
//
// Every attempt runs one password verification: against the user's hash,
// or for an unknown email address the dummy one, so that it takes about as
// long whatever is wrong. An unknown email address, a user without a
// password, a wrong password, a user who isn't active and a locked account
// are all ErrInvalidCredentials. Each failure records auth.sign_in_failed
// on its own, with the normalized email address and the reason.
//
// Five wrong passwords within 15 minutes lock the account for the next 15
// minutes, during which even the right password fails. Failures during the
// lockout don't count.
//
// A success resets the failure count, records the sign-in, replaces the
// password's hash if it needs a rehash, creates a session and records
// auth.signed_in, all in one write transaction.
func (s *Service) SignInWithPassword(ctx context.Context, email string, pw secret.Value) (SignIn, error) {
	// An address that isn't valid isn't recorded: it could be a password
	// typed into the wrong field. No user has one.
	normalized, err := users.NormalizeEmail(email)
	if err != nil {
		normalized = ""
	}
	var u users.User
	if normalized != "" {
		u, err = s.users.GetByEmail(ctx, s.db.Read(), normalized)
		if errors.Is(err, users.ErrNotFound) {
			u = users.User{}
		} else if err != nil {
			return SignIn{}, fmt.Errorf("auth: look up a user: %w", err)
		}
	}

	var match, rehash bool
	if u.ID != "" && u.HasPassword() {
		match, rehash, err = s.hasher.Verify(ctx, pw, u.PasswordHash)
	} else {
		err = s.hasher.VerifyDummy(ctx, pw)
	}
	if err != nil {
		return SignIn{}, fmt.Errorf("auth: verify a password: %w", err)
	}

	now := s.now()
	var reason string
	switch {
	case u.ID == "":
		reason = reasonUnknownEmail
	case !u.HasPassword():
		reason = reasonNoPassword
	case u.LockedUntil.After(now):
		reason = reasonLocked
	case !match:
		reason = reasonWrongPassword
	case u.Status != users.Active:
		reason = reasonUserDisabled
	default:
		return s.signIn(ctx, u, pw, rehash, now)
	}
	return SignIn{}, s.failSignIn(ctx, u, normalized, reason, now)
}

// signIn finishes the sign-in at now of u, whose password pw matched the
// hash that u holds.
func (s *Service) signIn(ctx context.Context, u users.User, pw secret.Value, rehash bool, now time.Time) (SignIn, error) {
	// Hashing takes a while, so it's done before the write transaction,
	// which holds the database's one writer.
	var newHash secret.Value
	if rehash {
		var err error
		if newHash, err = s.hasher.Hash(ctx, pw); err != nil {
			return SignIn{}, fmt.Errorf("auth: rehash a password: %w", err)
		}
		defer newHash.Wipe()
	}

	var out SignIn
	var reason string
	err := s.db.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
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

		if !cur.Lockout().IsZero() {
			if err := s.users.SetLockout(ctx, q, u.ID, users.Lockout{}); err != nil {
				return err
			}
		}
		if rehash {
			if _, err := s.users.ReplacePasswordHash(ctx, q, u.ID, cur.PasswordHash, newHash); err != nil {
				return err
			}
		}
		// A user with MFA on gets the second step, and no session yet.
		if ch, err := s.secondStep(ctx, q, u.ID, MethodPassword); err != nil || ch != nil {
			out = SignIn{User: cur, Challenge: ch}
			return err
		}
		signedIn, err := s.users.RecordSignIn(ctx, q, u.ID, now)
		if err != nil {
			return err
		}
		tok, session, err := s.CreateSession(ctx, q, u.ID, MethodPassword)
		if err != nil {
			return err
		}
		out = SignIn{Token: tok, Session: session, User: signedIn}
		return s.audit.Record(ctx, q, audit.Event{
			Action:     audit.AuthSignedIn,
			Actor:      audit.Actor{Type: audit.ActorUser, ID: signedIn.ID, Email: signedIn.Email},
			TargetType: sessionTarget,
			TargetID:   session.ID,
			Details:    audit.Details{"method": string(MethodPassword)},
		})
	})
	if err != nil {
		out.Wipe()
		return SignIn{}, fmt.Errorf("auth: sign in: %w", err)
	}
	if reason != "" {
		return SignIn{}, s.failSignIn(ctx, u, u.Email, reason, now)
	}
	return out, nil
}

// failSignIn finishes a sign-in at now that failed for the reason: of u,
// the zero User for an unknown email address, which is "" when it isn't a
// valid one. A wrong password counts towards the lockout. Then it records
// auth.sign_in_failed, in a transaction of its own, and returns
// ErrInvalidCredentials.
func (s *Service) failSignIn(ctx context.Context, u users.User, email, reason string, now time.Time) error {
	details := audit.Details{"method": string(MethodPassword), "reason": reason}
	if email != "" {
		details["email"] = email
	}
	if reason == reasonWrongPassword {
		locked, err := s.countFailure(ctx, u.ID, now)
		if err != nil {
			return err
		}
		if locked {
			details["locked"] = true
		}
	}
	e := audit.Event{Action: audit.AuthSignInFailed, Outcome: audit.Failed, Details: details}
	if u.ID != "" {
		e.TargetType, e.TargetID = "user", u.ID
	}
	if err := s.audit.RecordNow(ctx, e); err != nil {
		return fmt.Errorf("auth: record a failed sign-in: %w", err)
	}
	return ErrInvalidCredentials
}

// countFailure counts a wrong password of the user with the ID at now, and
// locks the account when it's the fifth within the window. It reports
// whether it locked the account. A failure during the lockout doesn't
// count, so it can't extend the lockout, and the count starts over when
// the lockout ends.
func (s *Service) countFailure(ctx context.Context, userID string, now time.Time) (locked bool, err error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), countTimeout)
	defer cancel()
	err = s.db.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		u, err := s.users.Get(ctx, q, userID)
		if err != nil {
			return err
		}
		l := u.Lockout()
		if l.LockedUntil.After(now) {
			return nil
		}
		if l.FailedSignInsSince.IsZero() || !now.Before(l.FailedSignInsSince.Add(lockoutWindow)) {
			l = users.Lockout{FailedSignInsSince: now}
		}
		l.FailedSignIns++
		l.LockedUntil = time.Time{}
		if l.FailedSignIns >= lockoutFailures {
			l = users.Lockout{LockedUntil: now.Add(lockoutDuration)}
			locked = true
		}
		return s.users.SetLockout(ctx, q, userID, l)
	})
	if err != nil {
		return false, fmt.Errorf("auth: count a failed sign-in: %w", err)
	}
	return locked, nil
}
