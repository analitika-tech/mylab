package auth

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base32"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/analitika-tech/mylab/internal/master/apperr"
	"github.com/analitika-tech/mylab/internal/master/audit"
	"github.com/analitika-tech/mylab/internal/master/encryption"
	"github.com/analitika-tech/mylab/internal/master/ids"
	"github.com/analitika-tech/mylab/internal/master/lifecycle"
	"github.com/analitika-tech/mylab/internal/master/mail"
	"github.com/analitika-tech/mylab/internal/master/store"
	"github.com/analitika-tech/mylab/internal/master/store/queries"
	"github.com/analitika-tech/mylab/internal/master/token"
	"github.com/analitika-tech/mylab/internal/master/users"
	"github.com/analitika-tech/mylab/internal/platform/secret"
	"github.com/analitika-tech/mylab/internal/platform/totp"
)

// The rules of MFA (DESIGN §6.3, LATER-05).
const (
	// challengeTTL is how long the second step of a sign-in lasts.
	challengeTTL = 5 * time.Minute
	// challengeFailures wrong codes end a challenge.
	challengeFailures = 5
	// enrollmentTTL is how long an enrollment waits for its first code.
	enrollmentTTL = 10 * time.Minute
	// mfaLockoutFailures wrong codes of an account within mfaLockoutWindow
	// lock its second step for mfaLockoutDuration.
	mfaLockoutFailures = 5
	mfaLockoutWindow   = 15 * time.Minute
	mfaLockoutDuration = 15 * time.Minute
	// recoveryCodeCount is how many recovery codes a user has, each of
	// recoveryCodeBytes random bytes: 80 bits.
	recoveryCodeCount = 10
	recoveryCodeBytes = 10
	// challengeRetention is how long a challenge is kept after its
	// creation, used or not.
	challengeRetention = 24 * time.Hour
	// mfaIssuer is the issuer that authenticator apps show.
	mfaIssuer = "my-lab"
	// mfaTimeLayout is how the emails show times.
	mfaTimeLayout = "2006-01-02 15:04 MST"
)

// The reasons of a failed second step, which auth.mfa_failed records and
// the answer never shows.
const (
	reasonUnknownChallenge  = "unknown_challenge"
	reasonChallengeUsed     = "used"
	reasonChallengeExpired  = "expired"
	reasonChallengeEnded    = "ended"
	reasonMFAOff            = "mfa_off"
	reasonWrongCode         = "wrong_code"
	reasonCodeReused        = "code_reused"
	reasonWrongRecoveryCode = "wrong_recovery_code"
)

// The errors of MFA.
var (
	// ErrInvalidChallenge is a second step whose token is unknown, used,
	// expired or ended by too many wrong codes, or whose user isn't
	// active or no longer has MFA on: whatever the reason, the user signs
	// in again.
	ErrInvalidChallenge = apperr.New(apperr.Unauthenticated, "invalid_or_expired_challenge",
		"the sign-in's second step is unknown, used, expired, or ended by too many wrong codes: sign in again")
	// ErrInvalidMFACode is a wrong code, or a recovery code that isn't the
	// user's or is used.
	ErrInvalidMFACode = apperr.New(apperr.Unauthenticated, "invalid_mfa_code", "the code is wrong")
	// ErrMFALocked is a user whose second step five wrong codes locked.
	ErrMFALocked = apperr.New(apperr.RateLimited, "mfa_locked",
		"too many wrong codes: the second step is locked for 15 minutes")
	// ErrMFAAlreadyEnabled is an enrollment of a user who has MFA on.
	ErrMFAAlreadyEnabled = apperr.New(apperr.Conflict, "mfa_already_enabled",
		"MFA is on already: turn it off before you add another authenticator")
	// ErrMFANotEnabled is a user who doesn't have MFA on.
	ErrMFANotEnabled = apperr.New(apperr.Conflict, "mfa_not_enabled", "MFA isn't on")
	// ErrNoEnrollment is a confirmation without an enrollment, or after
	// it expired.
	ErrNoEnrollment = apperr.New(apperr.Conflict, "mfa_enrollment_not_started",
		"no enrollment is pending, or it expired: start again")

	// errOneProof is a body with both a code and a recovery code, or
	// neither.
	errOneProof = apperr.New(apperr.Validation, "validation_failed", "give a code or a recovery code").
			WithDetails(apperr.Detail{Location: "body.code", Message: "exactly one of code and recovery_code"})
	// errRollback rolls a transaction back, for a check that failed after
	// it changed something.
	errRollback = errors.New("auth: roll back")
)

// recoveryEncoding is lowercase base32 without padding, as recovery codes
// show.
var recoveryEncoding = base32.NewEncoding("abcdefghijklmnopqrstuvwxyz234567").WithPadding(base32.NoPadding)

// Sealer seals and opens fields: the authenticators' secrets, with the
// platform DEK. *encryption.Keyring is one.
type Sealer interface {
	Seal(ctx context.Context, f encryption.Field, plaintext []byte) ([]byte, error)
	Open(ctx context.Context, f encryption.Field, ciphertext []byte) (secret.Value, error)
}

// Challenge is the second step of a sign-in: the token that the first
// factor answered with, for the user's eyes only, and when it expires.
type Challenge struct {
	Token     secret.Value
	ExpiresAt time.Time
}

// Enrollment is a started enrollment: the secret to add to an
// authenticator app, as text and as an otpauth:// URI, and when the
// enrollment ends unless a code confirms it.
type Enrollment struct {
	Secret    string
	URI       string
	ExpiresAt time.Time
}

// MFA serves multi-factor authentication with TOTP (LATER-05): enrolling,
// the recovery codes, the second step of a sign-in, and resets. The
// secrets are sealed with the platform DEK, and the recovery codes and the
// challenges' tokens are kept only as hashes.
type MFA struct {
	s        *Service
	keys     Sealer
	mailer   Mailer
	renderer *mail.Renderer
}

// NewMFA returns an MFA, for the sessions of s.
func NewMFA(s *Service, keys Sealer, mailer Mailer, renderer *mail.Renderer) *MFA {
	return &MFA{s: s, keys: keys, mailer: mailer, renderer: renderer}
}

// seedField is the field of a user's confirmed secret, and pendingField
// that of the secret of their pending enrollment.
func seedField(userID string) encryption.Field {
	return encryption.Field{Table: "user_mfa", Column: "seed", RowID: userID}
}

func pendingField(userID string) encryption.Field {
	return encryption.Field{Table: "user_mfa", Column: "pending_seed", RowID: userID}
}

// MFARequired reports whether every user must have MFA on
// (MYLAB_MFA_REQUIRED).
func (s *Service) MFARequired() bool { return s.cfg.MFARequired }

// MFAEnabledAt returns when the user with the ID turned MFA on, or nil while
// it's off.
func (s *Service) MFAEnabledAt(ctx context.Context, userID string) (*time.Time, error) {
	st, err := s.db.Read().GetUserMFA(ctx, userID)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, nil
	case err != nil:
		return nil, fmt.Errorf("auth: look up the user's MFA: %w", err)
	case st.ConfirmedAt == nil:
		return nil, nil
	}
	return new(store.TimeFromDB(*st.ConfirmedAt)), nil
}

// secondStep creates the second step of a sign-in of the user with the ID
// with the method, in the caller's write transaction q, when the user has
// MFA on, and returns it; it returns nil when they don't.
func (s *Service) secondStep(ctx context.Context, q *queries.Queries, userID string, method Method) (*Challenge, error) {
	has, err := q.UserHasMFA(ctx, userID)
	if err != nil {
		return nil, fmt.Errorf("auth: look up the user's MFA: %w", err)
	}
	if has == 0 {
		return nil, nil
	}
	now := s.now()
	tok, hash := token.New(token.Challenge)
	expires := now.Add(challengeTTL)
	err = q.CreateMFAChallenge(ctx, queries.CreateMFAChallengeParams{
		ID:        ids.New(),
		UserID:    userID,
		TokenHash: hash,
		Method:    string(method),
		CreatedAt: store.TimeToDB(now),
		ExpiresAt: store.TimeToDB(expires),
	})
	if err != nil {
		tok.Wipe()
		return nil, fmt.Errorf("auth: create a sign-in's second step: %w", err)
	}
	return &Challenge{Token: tok, ExpiresAt: expires}, nil
}

// StartEnrollment starts adding an authenticator app to the account of the
// user who makes the request that ctx carries: it makes a new secret, which
// replaces one of an earlier enrollment, and returns it. MFA isn't on until
// a code confirms it, within 10 minutes. A user who has MFA on gets
// ErrMFAAlreadyEnabled.
func (m *MFA) StartEnrollment(ctx context.Context) (Enrollment, error) {
	p, err := caller(ctx)
	if err != nil {
		return Enrollment{}, err
	}
	seed := totp.NewSecret()
	defer clear(seed)
	sealed, err := m.keys.Seal(ctx, pendingField(p.ID), seed)
	if err != nil {
		return Enrollment{}, fmt.Errorf("auth: seal an authenticator's secret: %w", err)
	}
	expires := m.s.now().Add(enrollmentTTL)
	err = m.s.db.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		n, err := q.StartMFAEnrollment(ctx, queries.StartMFAEnrollmentParams{
			UserID:           p.ID,
			PendingSeed:      sealed,
			PendingExpiresAt: new(store.TimeToDB(expires)),
		})
		if err != nil {
			return err
		}
		if n == 0 {
			return ErrMFAAlreadyEnabled
		}
		return nil
	})
	if err != nil {
		return Enrollment{}, fmt.Errorf("auth: start an enrollment: %w", err)
	}
	return Enrollment{Secret: totp.Encode(seed), URI: totp.URI(mfaIssuer, p.Email, seed), ExpiresAt: expires}, nil
}

// ConfirmEnrollment turns MFA on for the user who makes the request that ctx
// carries, with the code of their pending enrollment's secret, and returns
// their new recovery codes, which only this answer shows. It revokes the
// user's other sessions, as a password change does, ends the device logins
// that they approved and that aren't redeemed, marks the request's session
// as having passed MFA, and records mfa.enrolled.
//
// A wrong code is ErrInvalidMFACode, and doesn't count towards the lockout:
// the secret isn't the account's yet. Without a pending enrollment it's
// ErrNoEnrollment, and with MFA on already ErrMFAAlreadyEnabled.
func (m *MFA) ConfirmEnrollment(ctx context.Context, code string) ([]string, error) {
	p, err := caller(ctx)
	if err != nil {
		return nil, err
	}
	now := m.s.now()
	st, err := m.s.db.Read().GetUserMFA(ctx, p.ID)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, ErrNoEnrollment
	case err != nil:
		return nil, fmt.Errorf("auth: look up the user's MFA: %w", err)
	case st.ConfirmedAt != nil:
		return nil, ErrMFAAlreadyEnabled
	case st.PendingSeed == nil || st.PendingExpiresAt == nil || !now.Before(store.TimeFromDB(*st.PendingExpiresAt)):
		return nil, ErrNoEnrollment
	}
	pending, err := m.keys.Open(ctx, pendingField(p.ID), st.PendingSeed)
	if err != nil {
		return nil, fmt.Errorf("auth: open a pending enrollment's secret: %w", err)
	}
	defer pending.Wipe()
	step, ok := totp.Match(pending.Reveal(), code, now, 0)
	if !ok {
		return nil, ErrInvalidMFACode
	}
	sealed, err := m.keys.Seal(ctx, seedField(p.ID), pending.Reveal())
	if err != nil {
		return nil, fmt.Errorf("auth: seal an authenticator's secret: %w", err)
	}
	codes, hashes := newRecoveryCodes()
	err = m.s.db.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		n, err := q.ConfirmMFA(ctx, queries.ConfirmMFAParams{
			Seed: sealed, Now: new(store.TimeToDB(now)), Step: step, UserID: p.ID,
		})
		if err != nil {
			return err
		}
		if n == 0 {
			return ErrNoEnrollment
		}
		if err := m.replaceRecoveryCodes(ctx, q, p.ID, hashes, now); err != nil {
			return err
		}
		revoked, err := m.s.revokeSessions(ctx, q, p.ID, p.SessionID, ReasonMFAEnabled, audit.Actor{})
		if err != nil {
			return err
		}
		if p.SessionID != "" {
			if err := q.MarkSessionMFAVerified(ctx, queries.MarkSessionMFAVerifiedParams{
				Now: new(store.TimeToDB(now)), ID: p.SessionID,
			}); err != nil {
				return err
			}
		}
		return m.s.audit.Record(ctx, q, audit.Event{
			Action:     audit.MFAEnrolled,
			TargetType: "user",
			TargetID:   p.ID,
			Details:    audit.Details{"sessions_revoked": len(revoked)},
		})
	})
	if err != nil {
		return nil, fmt.Errorf("auth: confirm an enrollment: %w", err)
	}
	return codes, nil
}

// proof is a checked code of a user's: a TOTP code's time step, or a
// recovery code's hash, which the transaction that acts on it uses up.
type proof struct {
	step         int64
	recoveryHash string
}

// prove checks the code or the recovery code of the user whose MFA is st at
// now, before a transaction uses it up. It reports false for a wrong TOTP
// code, and for a code that was accepted already. A recovery code is only
// hashed: the transaction finds out whether it's an unused one of the
// user's.
func (m *MFA) prove(ctx context.Context, st queries.UserMfa, code, recovery string, now time.Time) (proof, string, error) {
	if recovery != "" {
		return proof{recoveryHash: hashRecoveryCode(recovery)}, "", nil
	}
	seed, err := m.keys.Open(ctx, seedField(st.UserID), st.Seed)
	if err != nil {
		return proof{}, "", fmt.Errorf("auth: open an authenticator's secret: %w", err)
	}
	defer seed.Wipe()
	if step, ok := totp.Match(seed.Reveal(), code, now, st.LastStep); ok {
		return proof{step: step}, "", nil
	}
	// A code of a step that was accepted already is a replay.
	if _, ok := totp.Match(seed.Reveal(), code, now, -1); ok {
		return proof{}, reasonCodeReused, nil
	}
	return proof{}, reasonWrongCode, nil
}

// useUp uses the proof of the user with the ID up, in q: it records the
// TOTP code's step, or marks the recovery code used. It reports why it
// couldn't, or "": a code of the step accepted since, or a recovery code
// that isn't an unused one of the user's.
func useUp(ctx context.Context, q *queries.Queries, userID string, pr proof, now time.Time) (string, error) {
	if pr.recoveryHash != "" {
		_, err := q.UseMFARecoveryCode(ctx, queries.UseMFARecoveryCodeParams{
			Now: new(store.TimeToDB(now)), UserID: userID, CodeHash: pr.recoveryHash,
		})
		if errors.Is(err, sql.ErrNoRows) {
			return reasonWrongRecoveryCode, nil
		}
		return "", err
	}
	n, err := q.AcceptMFAStep(ctx, queries.AcceptMFAStepParams{Step: pr.step, UserID: userID})
	if err != nil {
		return "", err
	}
	if n == 0 {
		return reasonCodeReused, nil
	}
	return "", nil
}

// Complete finishes a sign-in with its second step: the challenge's token,
// and the user's code or one of their recovery codes, exactly one of them.
// It creates the session, with the first factor's method, as having passed
// MFA, and records auth.signed_in. A recovery code that signs in is used
// up, recorded as mfa.recovery_code_used, and emailed about.
//
// A challenge that's unknown, used, expired or ended, or whose user isn't
// active or no longer has MFA on, is ErrInvalidChallenge. A wrong code is
// ErrInvalidMFACode: it counts towards the challenge's end, at its fifth,
// which is ErrInvalidChallenge, and towards the account's lockout. While
// the second step is locked, it's ErrMFALocked, even for the right code.
// Each failure records auth.mfa_failed on its own.
func (m *MFA) Complete(ctx context.Context, tok secret.Value, code, recovery secret.Value) (SignIn, error) {
	c, r := strings.TrimSpace(string(code.Reveal())), strings.TrimSpace(string(recovery.Reveal()))
	if (c == "") == (r == "") {
		return SignIn{}, errOneProof
	}
	kind := "totp"
	if r != "" {
		kind = "recovery_code"
	}
	t := tok.Reveal()
	if !token.Challenge.Valid(t) {
		return SignIn{}, m.failEarly(ctx, "", reasonUnknownChallenge, kind)
	}
	now := m.s.now()
	read := m.s.db.Read()
	ch, err := read.GetMFAChallengeByHash(ctx, token.Hash(t))
	if errors.Is(err, sql.ErrNoRows) {
		return SignIn{}, m.failEarly(ctx, "", reasonUnknownChallenge, kind)
	}
	if err != nil {
		return SignIn{}, fmt.Errorf("auth: look up a sign-in's second step: %w", err)
	}
	if reason := challengeEnded(ch, now); reason != "" {
		return SignIn{}, m.failEarly(ctx, ch.UserID, reason, kind)
	}
	u, err := m.s.users.Get(ctx, read, ch.UserID)
	if err != nil {
		return SignIn{}, err
	}
	if u.Status != users.Active {
		return SignIn{}, m.failEarly(ctx, u.ID, reasonUserDisabled, kind)
	}
	st, err := read.GetUserMFA(ctx, u.ID)
	if errors.Is(err, sql.ErrNoRows) || err == nil && st.ConfirmedAt == nil {
		return SignIn{}, m.failEarly(ctx, u.ID, reasonMFAOff, kind)
	}
	if err != nil {
		return SignIn{}, fmt.Errorf("auth: look up the user's MFA: %w", err)
	}
	if locked(st, now) {
		return SignIn{}, m.failLocked(ctx, u.ID, kind)
	}
	pr, reason, err := m.prove(ctx, st, c, r, now)
	if err != nil {
		return SignIn{}, err
	}
	if reason != "" {
		return SignIn{}, m.countWrong(ctx, u, ch.ID, reason, kind, now)
	}

	var out SignIn
	err = m.s.db.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		n, err := q.UseMFAChallenge(ctx, queries.UseMFAChallengeParams{
			Now: new(store.TimeToDB(now)), ID: ch.ID, MaxFailures: challengeFailures,
		})
		if err != nil {
			return err
		}
		if n == 0 {
			// Used, ended or expired since it was read.
			reason = reasonChallengeUsed
			return nil
		}
		// A concurrent wrong code may have locked the second step since it
		// was read: the lock stands, and this code doesn't sign in.
		if reason, err = lockedNow(ctx, q, u.ID, now); err != nil || reason != "" {
			if err == nil {
				err = errRollback
			}
			return err
		}
		if reason, err = useUp(ctx, q, u.ID, pr, now); err != nil || reason != "" {
			if err == nil {
				err = errRollback
			}
			return err
		}
		cur, err := m.s.users.Get(ctx, q, u.ID)
		if err != nil {
			return err
		}
		if cur.Status != users.Active {
			reason = reasonUserDisabled
			return errRollback
		}
		if err := q.SetMFALockout(ctx, queries.SetMFALockoutParams{UserID: u.ID}); err != nil {
			return err
		}
		signedIn, err := m.s.users.RecordSignIn(ctx, q, u.ID, now)
		if err != nil {
			return err
		}
		sessionTok, session, err := m.s.createSession(ctx, q, u.ID, Method(ch.Method), sessionOptions{mfa: true})
		if err != nil {
			return err
		}
		out = SignIn{Token: sessionTok, Session: session, User: signedIn}
		if err := m.s.audit.Record(ctx, q, audit.Event{
			Action:     audit.AuthSignedIn,
			Actor:      audit.Actor{Type: audit.ActorUser, ID: signedIn.ID, Email: signedIn.Email},
			TargetType: sessionTarget,
			TargetID:   session.ID,
			Details:    audit.Details{"method": ch.Method, "mfa": kind},
		}); err != nil {
			return err
		}
		if pr.recoveryHash == "" {
			return nil
		}
		return m.recoveryCodeUsed(ctx, q, signedIn, usedToSignIn, now)
	})
	switch {
	case errors.Is(err, errRollback):
	case err != nil:
		out.Token.Wipe()
		return SignIn{}, fmt.Errorf("auth: complete a sign-in's second step: %w", err)
	}
	switch reason {
	case "":
		return out, nil
	case reasonLocked:
		return SignIn{}, m.failLocked(ctx, u.ID, kind)
	case reasonChallengeUsed, reasonUserDisabled:
		return SignIn{}, m.failEarly(ctx, u.ID, reason, kind)
	default:
		return SignIn{}, m.countWrong(ctx, u, ch.ID, reason, kind, now)
	}
}

// challengeEnded returns why the challenge can't complete a sign-in at
// now, or "".
func challengeEnded(ch queries.MfaChallenge, now time.Time) string {
	switch {
	case ch.UsedAt != nil:
		return reasonChallengeUsed
	case ch.Failures >= challengeFailures:
		return reasonChallengeEnded
	case !now.Before(store.TimeFromDB(ch.ExpiresAt)):
		return reasonChallengeExpired
	}
	return ""
}

// locked reports whether the second step of the user whose MFA is st is
// locked at now.
func locked(st queries.UserMfa, now time.Time) bool {
	return st.LockedUntil != nil && now.Before(store.TimeFromDB(*st.LockedUntil))
}

// lockedNow reads, in the write transaction q, whether the second step of
// the user with the ID is locked at now, or their MFA turned off, since a
// check outside the transaction: it returns reasonLocked or reasonMFAOff,
// or "". A success acts only after it, so that no right code in flight gets
// past a lock that a concurrent wrong code set, nor clears it.
func lockedNow(ctx context.Context, q *queries.Queries, userID string, now time.Time) (string, error) {
	st, err := q.GetUserMFA(ctx, userID)
	switch {
	case errors.Is(err, sql.ErrNoRows), err == nil && st.ConfirmedAt == nil:
		return reasonMFAOff, nil
	case err != nil:
		return "", err
	case locked(st, now):
		return reasonLocked, nil
	}
	return "", nil
}

// What a recovery code was used for, which its email and audit event say.
const (
	usedToSignIn     = "sign_in"
	usedToTurnOff    = "turn_off_mfa"
	usedToRegenerate = "regenerate_recovery_codes"
)

// recoveryUseText says what a recovery code was used for, in its email.
var recoveryUseText = map[string]string{
	usedToSignIn:     "sign in to myLab",
	usedToTurnOff:    "turn off your MFA",
	usedToRegenerate: "make new recovery codes",
}

// recoveryCodeUsed records, in q, that u used a recovery code for what, at
// now, as mfa.recovery_code_used with how many are left, and emails u:
// every use of a recovery code does, wherever it's used.
func (m *MFA) recoveryCodeUsed(ctx context.Context, q *queries.Queries, u users.User, what string, now time.Time) error {
	remaining, err := q.CountUnusedMFARecoveryCodes(ctx, u.ID)
	if err != nil {
		return err
	}
	if err := m.s.audit.Record(ctx, q, audit.Event{
		Action:     audit.MFARecoveryCodeUsed,
		Actor:      audit.Actor{Type: audit.ActorUser, ID: u.ID, Email: u.Email},
		TargetType: "user",
		TargetID:   u.ID,
		Details:    audit.Details{"remaining": remaining, "used_for": what},
	}); err != nil {
		return err
	}
	return m.enqueue(ctx, q, mail.KindMFARecoveryCodeUsed, u.Email, mail.Data{
		"UsedAt": now.UTC().Format(mfaTimeLayout), "Remaining": remaining, "UsedFor": recoveryUseText[what],
	})
}

// failEarly records a second step that failed before any code was checked,
// for the reason, about the user with the ID, or no one when it's "", in a
// transaction of its own, and returns ErrInvalidChallenge.
func (m *MFA) failEarly(ctx context.Context, userID, reason, kind string) error {
	if err := m.recordFailed(ctx, userID, audit.Details{"reason": reason, "mfa": kind}); err != nil {
		return err
	}
	return ErrInvalidChallenge
}

// failLocked records a code of the user with the ID that came while their
// second step is locked, and returns ErrMFALocked.
func (m *MFA) failLocked(ctx context.Context, userID, kind string) error {
	if err := m.recordFailed(ctx, userID, audit.Details{"reason": reasonLocked, "mfa": kind}); err != nil {
		return err
	}
	return ErrMFALocked
}

// recordFailed records auth.mfa_failed about the user with the ID, or no
// one, with the details, in a transaction of its own.
func (m *MFA) recordFailed(ctx context.Context, userID string, details audit.Details) error {
	e := audit.Event{Action: audit.AuthMFAFailed, Outcome: audit.Failed, Details: details}
	if userID != "" {
		e.TargetType, e.TargetID = "user", userID
	}
	if err := m.s.audit.RecordNow(ctx, e); err != nil {
		return fmt.Errorf("auth: record a failed second step: %w", err)
	}
	return nil
}

// countWrong counts a wrong code of u's at now, for the reason: towards the
// end of the challenge with the ID, unless it's "", and towards the lockout
// of u's second step, which the fifth within 15 minutes locks for the next
// 15 minutes, with an email to u. A code during the lockout doesn't count.
// It records auth.mfa_failed, and auth.mfa_locked when it locks, in a
// transaction of its own that a canceled context doesn't stop, and returns
// the error to answer: ErrMFALocked once locked, ErrInvalidChallenge once
// the challenge has ended, and otherwise ErrInvalidMFACode.
func (m *MFA) countWrong(ctx context.Context, u users.User, challengeID, reason, kind string, now time.Time) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), countTimeout)
	defer cancel()
	var failures int64
	var lockedNow bool
	err := m.s.db.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		if challengeID != "" {
			var err error
			failures, err = q.FailMFAChallenge(ctx, challengeID)
			switch {
			case errors.Is(err, sql.ErrNoRows):
				// Deleted since it was read, as by a password change: it
				// has ended.
				failures = challengeFailures
			case err != nil:
				return err
			}
		}
		st, err := q.GetUserMFA(ctx, u.ID)
		if errors.Is(err, sql.ErrNoRows) {
			return m.recordFailedIn(ctx, q, u.ID, reason, kind, failures)
		}
		if err != nil {
			return err
		}
		if !locked(st, now) {
			count, since := st.FailedCodes, st.FailedSince
			if since == nil || !now.Before(store.TimeFromDB(*since).Add(mfaLockoutWindow)) {
				count, since = 0, new(store.TimeToDB(now))
			}
			count++
			params := queries.SetMFALockoutParams{UserID: u.ID, FailedCodes: count, FailedSince: since}
			if count >= mfaLockoutFailures {
				until := now.Add(mfaLockoutDuration)
				params = queries.SetMFALockoutParams{UserID: u.ID, LockedUntil: new(store.TimeToDB(until))}
				lockedNow = true
				if err := m.s.audit.Record(ctx, q, audit.Event{
					Action:     audit.AuthMFALocked,
					TargetType: "user",
					TargetID:   u.ID,
					Details:    audit.Details{"locked_until": until.UTC().Format(time.RFC3339)},
				}); err != nil {
					return err
				}
				if err := m.enqueue(ctx, q, mail.KindMFALocked, u.Email, mail.Data{
					"LockedUntil": until.UTC().Format(mfaTimeLayout),
				}); err != nil {
					return err
				}
			}
			if err := q.SetMFALockout(ctx, params); err != nil {
				return err
			}
		}
		return m.recordFailedIn(ctx, q, u.ID, reason, kind, failures)
	})
	if err != nil {
		return fmt.Errorf("auth: count a wrong code: %w", err)
	}
	switch {
	case lockedNow:
		return ErrMFALocked
	case challengeID != "" && failures >= challengeFailures:
		return ErrInvalidChallenge
	}
	return ErrInvalidMFACode
}

// recordFailedIn records auth.mfa_failed about the user with the ID in q,
// with the reason, and the challenge's count of wrong codes when it has
// one.
func (m *MFA) recordFailedIn(ctx context.Context, q *queries.Queries, userID, reason, kind string, failures int64) error {
	details := audit.Details{"reason": reason, "mfa": kind}
	if failures > 0 {
		details["challenge_failures"] = failures
	}
	return m.s.audit.Record(ctx, q, audit.Event{
		Action:     audit.AuthMFAFailed,
		Outcome:    audit.Failed,
		TargetType: "user",
		TargetID:   userID,
		Details:    details,
	})
}

// enqueue renders the email of the kind to the address with the data, and
// enqueues it in q. While email isn't set up, it does nothing: the emails of
// MFA only tell a user what the audit log records too.
func (m *MFA) enqueue(ctx context.Context, q *queries.Queries, kind mail.Kind, to string, data mail.Data) error {
	if !m.mailer.Configured() {
		return nil
	}
	msg, err := m.renderer.Render(kind, to, data)
	if err != nil {
		return err
	}
	defer msg.Text.Wipe()
	_, err = m.mailer.Enqueue(ctx, q, msg)
	return err
}

// own returns the user who makes the request that ctx carries, and their
// MFA, which must be on, and not locked: or ErrMFANotEnabled, or
// ErrMFALocked.
func (m *MFA) own(ctx context.Context) (users.User, queries.UserMfa, error) {
	p, err := caller(ctx)
	if err != nil {
		return users.User{}, queries.UserMfa{}, err
	}
	read := m.s.db.Read()
	u, err := m.s.users.Get(ctx, read, p.ID)
	if err != nil {
		return users.User{}, queries.UserMfa{}, err
	}
	st, err := read.GetUserMFA(ctx, p.ID)
	switch {
	case errors.Is(err, sql.ErrNoRows), err == nil && st.ConfirmedAt == nil:
		return users.User{}, queries.UserMfa{}, ErrMFANotEnabled
	case err != nil:
		return users.User{}, queries.UserMfa{}, fmt.Errorf("auth: look up the user's MFA: %w", err)
	case locked(st, m.s.now()):
		return users.User{}, queries.UserMfa{}, m.failLocked(ctx, p.ID, "totp")
	}
	return u, st, nil
}

// withProof checks the code or the recovery code of the user who makes the
// request that ctx carries, exactly one of them, and runs act in a write
// transaction that uses it up first. A wrong code counts towards the
// lockout, as at sign-in, and is ErrInvalidMFACode; while the second step
// is locked, it's ErrMFALocked.
func (m *MFA) withProof(ctx context.Context, code, recovery, what string, act func(ctx context.Context, q *queries.Queries, u users.User) error) error {
	code, recovery = strings.TrimSpace(code), strings.TrimSpace(recovery)
	if (code == "") == (recovery == "") {
		return errOneProof
	}
	kind := "totp"
	if recovery != "" {
		kind = "recovery_code"
	}
	u, st, err := m.own(ctx)
	if err != nil {
		return err
	}
	now := m.s.now()
	pr, reason, err := m.prove(ctx, st, code, recovery, now)
	if err != nil {
		return err
	}
	if reason != "" {
		return m.countWrong(ctx, u, "", reason, kind, now)
	}
	err = m.s.db.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		// As at sign-in: a lock that a concurrent wrong code set stands.
		if reason, err = lockedNow(ctx, q, u.ID, now); err != nil || reason != "" {
			if err == nil {
				err = errRollback
			}
			return err
		}
		if reason, err = useUp(ctx, q, u.ID, pr, now); err != nil || reason != "" {
			if err == nil {
				err = errRollback
			}
			return err
		}
		if err := act(ctx, q, u); err != nil {
			return err
		}
		if pr.recoveryHash == "" {
			return nil
		}
		return m.recoveryCodeUsed(ctx, q, u, what, now)
	})
	switch {
	case errors.Is(err, errRollback) && reason == reasonLocked:
		return m.failLocked(ctx, u.ID, kind)
	case errors.Is(err, errRollback) && reason == reasonMFAOff:
		return ErrMFANotEnabled
	case errors.Is(err, errRollback):
		return m.countWrong(ctx, u, "", reason, kind, now)
	case err != nil:
		return err
	}
	return nil
}

// Disable turns MFA off for the user who makes the request that ctx
// carries, with their code or a recovery code: it deletes the
// authenticator's secret, the recovery codes and the pending second steps,
// and records mfa.disabled.
func (m *MFA) Disable(ctx context.Context, code, recovery string) error {
	err := m.withProof(ctx, code, recovery, usedToTurnOff, func(ctx context.Context, q *queries.Queries, u users.User) error {
		if err := deleteMFA(ctx, q, u.ID); err != nil {
			return err
		}
		return m.s.audit.Record(ctx, q, audit.Event{Action: audit.MFADisabled, TargetType: "user", TargetID: u.ID})
	})
	if err != nil {
		return fmt.Errorf("auth: turn MFA off: %w", err)
	}
	return nil
}

// RegenerateRecoveryCodes replaces the recovery codes of the user who makes
// the request that ctx carries, with their code or a recovery code, and
// returns the new ones, which only this answer shows. It records
// mfa.recovery_codes_regenerated.
func (m *MFA) RegenerateRecoveryCodes(ctx context.Context, code, recovery string) ([]string, error) {
	codes, hashes := newRecoveryCodes()
	err := m.withProof(ctx, code, recovery, usedToRegenerate, func(ctx context.Context, q *queries.Queries, u users.User) error {
		if err := m.replaceRecoveryCodes(ctx, q, u.ID, hashes, m.s.now()); err != nil {
			return err
		}
		return m.s.audit.Record(ctx, q, audit.Event{
			Action: audit.MFARecoveryCodesRegenerated, TargetType: "user", TargetID: u.ID,
		})
	})
	if err != nil {
		return nil, fmt.Errorf("auth: make new recovery codes: %w", err)
	}
	return codes, nil
}

// Reset turns off the MFA of the user u for an admin, in the caller's write
// transaction q, records mfa.reset, and emails u. The caller checks that the
// admin may. A user without MFA on is ErrMFANotEnabled.
func (m *MFA) Reset(ctx context.Context, q *queries.Queries, u users.User) error {
	on, err := q.UserHasMFA(ctx, u.ID)
	if err != nil {
		return err
	}
	if on == 0 {
		return ErrMFANotEnabled
	}
	if err := deleteMFA(ctx, q, u.ID); err != nil {
		return err
	}
	if err := m.s.audit.Record(ctx, q, audit.Event{Action: audit.MFAReset, TargetType: "user", TargetID: u.ID}); err != nil {
		return err
	}
	by := "An admin"
	if p, err := caller(ctx); err == nil && p.Email != "" {
		by = p.Email
	}
	return m.enqueue(ctx, q, mail.KindMFAReset, u.Email, mail.Data{
		"ResetBy": by, "ResetAt": m.s.now().UTC().Format(mfaTimeLayout),
	})
}

// ResetMFA turns off the MFA of the user with the ID from the master's host
// (mylab-master admin reset-password --reset-mfa), and records mfa.reset by
// the system. It reports whether the user had MFA on.
func (s *Service) ResetMFA(ctx context.Context, userID string) (bool, error) {
	var on bool
	err := s.db.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		has, err := q.UserHasMFA(ctx, userID)
		if err != nil {
			return err
		}
		if on = has != 0; !on {
			// A pending enrollment goes too.
			return deleteMFA(ctx, q, userID)
		}
		if err := deleteMFA(ctx, q, userID); err != nil {
			return err
		}
		return s.audit.Record(ctx, q, audit.Event{
			Action: audit.MFAReset, Actor: audit.System, TargetType: "user", TargetID: userID,
		})
	})
	if err != nil {
		return false, fmt.Errorf("auth: reset a user's MFA: %w", err)
	}
	return on, nil
}

// deleteMFA deletes the MFA of the user with the ID, in q: the
// authenticator, a pending enrollment, the lockout, the recovery codes and
// the second steps.
func deleteMFA(ctx context.Context, q *queries.Queries, userID string) error {
	if _, err := q.DeleteUserMFA(ctx, userID); err != nil {
		return err
	}
	if err := q.DeleteMFARecoveryCodes(ctx, userID); err != nil {
		return err
	}
	return q.DeleteUserMFAChallenges(ctx, userID)
}

// replaceRecoveryCodes replaces the recovery codes of the user with the ID
// with those whose hashes they are, in q.
func (m *MFA) replaceRecoveryCodes(ctx context.Context, q *queries.Queries, userID string, hashes []string, now time.Time) error {
	if err := q.DeleteMFARecoveryCodes(ctx, userID); err != nil {
		return err
	}
	for _, h := range hashes {
		if err := q.CreateMFARecoveryCode(ctx, queries.CreateMFARecoveryCodeParams{
			ID: ids.New(), UserID: userID, CodeHash: h, CreatedAt: store.TimeToDB(now),
		}); err != nil {
			return err
		}
	}
	return nil
}

// newRecoveryCodes returns recoveryCodeCount new recovery codes, as the
// user sees them, such as abcd-efgh-ijkl-mnop, and their hashes.
func newRecoveryCodes() (codes, hashes []string) {
	for range recoveryCodeCount {
		b := make([]byte, recoveryCodeBytes)
		_, _ = rand.Read(b) // crypto/rand.Read never returns an error
		s := recoveryEncoding.EncodeToString(b)
		codes = append(codes, s[0:4]+"-"+s[4:8]+"-"+s[8:12]+"-"+s[12:16])
		hashes = append(hashes, hashRecoveryCode(s))
	}
	return codes, hashes
}

// hashRecoveryCode returns the hash of the recovery code, as it's stored:
// of its letters and digits, lowercased, so that case, white space and
// hyphens don't matter.
func hashRecoveryCode(code string) string {
	norm := strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= '2' && r <= '7':
			return r
		case r >= 'A' && r <= 'Z':
			return r + ('a' - 'A')
		}
		return -1
	}, code)
	return token.Hash([]byte(norm))
}

// DeleteOldChallenges deletes the second steps created more than 24 hours
// ago, used or not, in batches of a transaction each, and returns how many
// it deleted.
func (m *MFA) DeleteOldChallenges(ctx context.Context) (int64, error) {
	createdBefore := store.TimeToDB(m.s.now().Add(-challengeRetention))
	var total int64
	for {
		var n int64
		err := m.s.db.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
			var err error
			n, err = q.DeleteOldMFAChallenges(ctx, queries.DeleteOldMFAChallengesParams{
				CreatedBefore: createdBefore, RowLimit: cleanupBatch,
			})
			return err
		})
		total += n
		if err != nil {
			return total, fmt.Errorf("auth: delete the old second steps: %w", err)
		}
		if n < cleanupBatch {
			return total, nil
		}
	}
}

// CleanupJob returns the lifecycle component that deletes the second steps
// created more than 24 hours ago: in the background at startup, and then
// every hour.
func (m *MFA) CleanupJob() *lifecycle.Periodic {
	return lifecycle.NewPeriodic(m.s.log, "MFA challenge cleanup", cleanupEvery, func(ctx context.Context) error {
		n, err := m.DeleteOldChallenges(ctx)
		if n > 0 {
			m.s.log.Info("deleted the sign-ins' second steps created more than 24 hours ago", "count", n)
		}
		return err
	})
}
