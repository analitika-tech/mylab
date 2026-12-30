package auth

import (
	"context"
	"log/slog"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/analitika-tech/mylab/internal/master/apperr"
	"github.com/analitika-tech/mylab/internal/master/audit"
	"github.com/analitika-tech/mylab/internal/master/request"
	"github.com/analitika-tech/mylab/internal/master/store"
	"github.com/analitika-tech/mylab/internal/master/users"
)

// The errors of Service.
var (
	// ErrInvalidCredentials is a password sign-in that failed, whatever
	// the reason: an unknown email address, a user without a password, a
	// wrong password, a user who isn't active, or a locked account. Only
	// the audit log tells them apart.
	ErrInvalidCredentials = apperr.New(apperr.Unauthenticated, "invalid_credentials",
		"the email address or the password is wrong")
	// ErrSessionInvalid is a session token that authenticates no one,
	// whatever the reason: it isn't a session's, or the session is revoked,
	// expired or idle for too long, or its user isn't active.
	ErrSessionInvalid = apperr.New(apperr.Unauthenticated, "unauthenticated",
		"the session token is invalid, or its session ended: sign in again")
	// ErrSessionNotFound is a session that doesn't exist, isn't the
	// user's, or is revoked or past its expiry already.
	ErrSessionNotFound = apperr.New(apperr.NotFound, "session_not_found", "the session doesn't exist")

	// errNotSignedIn is a request without a signed-in user, to an
	// operation on the caller's own account. The API refuses it before.
	errNotSignedIn = apperr.New(apperr.Unauthenticated, "unauthenticated", "the operation requires a signed-in user")
	// errNoSession is a sign-out with a credential that isn't a session.
	errNoSession = apperr.New(apperr.Conflict, "not_a_session", "the request's credential isn't a session")
)

// The rules of DESIGN §6.3.
const (
	// lockoutFailures failed password sign-ins within lockoutWindow lock
	// the account for lockoutDuration.
	lockoutFailures = 5
	lockoutWindow   = 15 * time.Minute
	lockoutDuration = 15 * time.Minute
	// touchEvery is how often a session's last_seen_at is written at
	// most.
	touchEvery = time.Minute
	// endedRetention is how long a session is kept after it ended.
	endedRetention = 30 * 24 * time.Hour
	// cleanupEvery is how often the cleanup job runs, and cleanupBatch how
	// many sessions a transaction of it deletes at most.
	cleanupEvery = time.Hour
	cleanupBatch = 1000
	// maxUserAgentLen is how many bytes of the client's User-Agent a
	// session keeps.
	maxUserAgentLen = 512
)

// sessionTarget is the target type of the audit events about a session.
const sessionTarget = "session"

// Config is the configuration of a Service: the lifetimes of sessions
// (DESIGN §4). Both are more than zero.
type Config struct {
	// IdleTimeout ends a session that no request used for that long
	// (MYLAB_SESSION_IDLE_TIMEOUT).
	IdleTimeout time.Duration
	// MaxAge ends a session that long after it was created, however
	// active it is (MYLAB_SESSION_MAX_AGE).
	MaxAge time.Duration
	// MFARequired requires every user to have MFA on (MYLAB_MFA_REQUIRED,
	// LATER-05): GET /me says so, and the API lets a user without it only
	// enroll.
	MFARequired bool
}

// Service signs users in with a password, keeps their sessions, and serves
// the signed-in user's own account (DESIGN §6.3).
//
// A session's token is shown once, to the user who signed in: the master
// keeps only its hash, and logs and records only the session's ID.
type Service struct {
	db     *store.DB
	users  *users.Service
	audit  *audit.Recorder
	hasher Hasher
	log    *slog.Logger
	cfg    Config
	now    func() time.Time

	// touching holds the IDs of the sessions whose last_seen_at a request
	// is writing, so that the concurrent requests of a session don't all
	// wait for the write lock to try too.
	touching sync.Map
	// touched, when it isn't nil, is called after each write of a
	// session's last_seen_at. Tests set it.
	touched func(sessionID string)
}

// New returns a Service. log is for what goes wrong in the background,
// such as a failed write of when a session was last seen.
func New(db *store.DB, us *users.Service, recorder *audit.Recorder, hasher Hasher, log *slog.Logger, cfg Config) *Service {
	return &Service{db: db, users: us, audit: recorder, hasher: hasher, log: log, cfg: cfg, now: time.Now}
}

// Method is how a user signed in, which started a session.
type Method string

// The methods.
const (
	// MethodPassword is a sign-in with a password.
	MethodPassword Method = "password"
	// MethodSignInLink is a sign-in with a link from an email (AUTH-05).
	MethodSignInLink Method = "sign_in_link"
	// MethodInvite is the acceptance of an invite (AUTH-05).
	MethodInvite Method = "invite"
	// MethodDevice is a device login, which the user approved in another
	// session (AUTH-08).
	MethodDevice Method = "device"
	// MethodOIDC is a sign-in through an OpenID Connect provider
	// (LATER-06).
	MethodOIDC Method = "oidc"
)

// Valid reports whether m is one of the methods.
func (m Method) Valid() bool {
	return m == MethodPassword || m == MethodSignInLink || m == MethodInvite || m == MethodDevice || m == MethodOIDC
}

// Reason is why a session was revoked, which the session and the audit
// event keep.
type Reason string

// The reasons of DESIGN §6.3.
const (
	// ReasonSignedOut is a sign-out.
	ReasonSignedOut Reason = "signed_out"
	// ReasonRevokedByUser is a user who revoked one of their sessions.
	ReasonRevokedByUser Reason = "revoked_by_user"
	// ReasonRevokedByAdmin is an admin who revoked a user's sessions.
	ReasonRevokedByAdmin Reason = "revoked_by_admin"
	// ReasonPasswordChanged revokes the user's other sessions after a
	// password change.
	ReasonPasswordChanged Reason = "password_changed"
	// ReasonUserDisabled and ReasonUserRemoved revoke the sessions of a
	// user who's disabled or removed.
	ReasonUserDisabled Reason = "user_disabled"
	ReasonUserRemoved  Reason = "user_removed"
	// ReasonMFAEnabled revokes the user's other sessions as they turn MFA
	// on (LATER-05).
	ReasonMFAEnabled Reason = "mfa_enabled"
	// These end the sessions that an OpenID Connect provider started
	// (LATER-06): ReasonProviderDisabled and ReasonProviderDeleted as an
	// admin disables or deletes it, ReasonProviderIssuerChanged as its new
	// issuer unlinks its users, and ReasonUnlinked as an admin unlinks one.
	ReasonProviderDisabled      Reason = "provider_disabled"
	ReasonProviderDeleted       Reason = "provider_deleted"
	ReasonProviderIssuerChanged Reason = "provider_issuer_changed"
	ReasonUnlinked              Reason = "oidc_unlinked"
)

// Session is a user's session, as they see it.
type Session struct {
	ID     string
	UserID string
	Method Method
	// ClientName is what the client of a device login calls itself, which
	// nothing trusts. It's "" without a name, and for the other methods.
	ClientName string
	// Provider is the OpenID Connect provider of a sign-in through one, as
	// it was then, or nil for the other methods (LATER-06).
	Provider *Provider
	// CreatedAt is when the user signed in.
	CreatedAt time.Time
	// LastSeenAt is when a request last used the session, written at most
	// once a minute.
	LastSeenAt time.Time
	// ExpiresAt is when the session ends, however active it is.
	ExpiresAt time.Time
	// IdleExpiresAt is when the session ends unless a request uses it
	// before: LastSeenAt plus the idle timeout. The session ends at the
	// earlier of ExpiresAt and IdleExpiresAt.
	IdleExpiresAt time.Time
	// MFA is whether the session's sign-in passed MFA (LATER-05): a second
	// step, the enrollment that turned MFA on in it, or a device login that
	// such a session approved.
	MFA bool
}

// Provider names an OpenID Connect provider (LATER-06).
type Provider struct {
	ID, Name string
}

// caller returns the principal of the request that ctx carries, which must
// be a signed-in user.
func caller(ctx context.Context) (request.Principal, error) {
	p := request.FromContext(ctx).Principal
	if p.Kind != request.User || p.ID == "" {
		return request.Principal{}, errNotSignedIn
	}
	return p, nil
}

// truncate returns s cut to at most n bytes, at the start of a UTF-8
// character.
func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}
