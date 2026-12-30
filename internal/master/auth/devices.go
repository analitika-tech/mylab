package auth

import (
	"cmp"
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/analitika-tech/mylab/internal/master/apperr"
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

// The errors of DeviceLogins.
var (
	// ErrDeviceLoginPending is a redemption of a login that no user has
	// decided on yet: the client tries again after DeviceLoginInterval.
	ErrDeviceLoginPending = apperr.New(apperr.Conflict, "device_login_pending",
		"the device login isn't approved yet: try again in a few seconds")
	// ErrDeviceLoginDenied is a redemption of a login that a user denied.
	ErrDeviceLoginDenied = apperr.New(apperr.Forbidden, "device_login_denied", "the device login was denied")
	// ErrInvalidDeviceLogin is a device code that signs no one in,
	// whatever the reason: it isn't a login's, or the login is expired,
	// redeemed or revoked, or its user isn't active any more.
	ErrInvalidDeviceLogin = apperr.New(apperr.Unauthenticated, "invalid_or_expired_device_login",
		"the device login is invalid, used or expired: start a new one")
	// ErrDeviceLoginNotFound is a user code that names no login to decide
	// on, whatever the reason: it isn't a login's, or the login is expired
	// or decided on already.
	ErrDeviceLoginNotFound = apperr.New(apperr.NotFound, "device_login_not_found",
		"no device login waits for this code: it's wrong, expired or already decided on")
)

// The rules of device logins (DESIGN §6.3).
const (
	// DeviceLoginInterval is how long a client waits between two
	// redemptions.
	DeviceLoginInterval = 5 * time.Second
	// deviceLoginLifetime is how long both codes of a login work: as long
	// as a sign-in link, which the user may have to wait for first.
	deviceLoginLifetime = 15 * time.Minute
	// deviceLoginRetention is how long a login is kept after its creation,
	// whatever became of it.
	deviceLoginRetention = 24 * time.Hour
	// maxClientNameLength is the length of the longest name of a client,
	// in Unicode code points.
	maxClientNameLength = 100
)

// The user codes: 8 letters that don't make words, without those that look
// alike, shown in two halves, such as BDKF-XQTM.
const (
	userCodeAlphabet = "BCDFGHJKLMNPQRSTVWXZ"
	userCodeLen      = 8
)

// The statuses of a device login.
const (
	devicePending  = "pending"
	deviceApproved = "approved"
	deviceDenied   = "denied"
	deviceRedeemed = "redeemed"
	deviceRevoked  = "revoked"
)

// The reasons of a failed redemption of a device login, which its audit
// event records. An expired login is reasonExpired, as a sign-in link is,
// and a user who isn't active reasonUserDisabled.
const (
	// reasonUnknownDeviceLogin is a device code that no login has: one that
	// isn't a device code at all, or one whose login was deleted.
	reasonUnknownDeviceLogin = "unknown_device_login"
	reasonDenied             = "denied"
	reasonRedeemed           = "redeemed"
	// reasonRevoked is an approval that ended with the user's sessions.
	reasonRevoked = "revoked"
)

// deviceLoginTarget is the target type of the audit events about a device
// login.
const deviceLoginTarget = "device_login"

// DeviceLogins signs in clients without a browser, such as labctl, as a
// user who approves them in another session (DESIGN §6.3). It follows the
// OAuth 2.0 device authorization grant (RFC 8628), with this API's own
// conventions.
//
// A login has two codes. The client keeps the device code, a token of which
// the master stores only the hash, and redeems it for a session once the
// login is approved. The user opens, or types in, the user code, which is
// short, and only names the login to whoever is signed in.
type DeviceLogins struct {
	s *Service
	// verificationURL is the page where users enter the user code.
	verificationURL string
	// newUserCode returns a random user code. Tests replace it.
	newUserCode func() string
}

// NewDeviceLogins returns a DeviceLogins that creates the sessions, and
// takes the time, with s, and sends users to the page /device of the
// frontend URL.
func NewDeviceLogins(s *Service, frontendURL string) *DeviceLogins {
	return &DeviceLogins{
		s:               s,
		verificationURL: strings.TrimSuffix(frontendURL, "/") + "/device",
		newUserCode:     randomUserCode,
	}
}

// StartedDeviceLogin is a new device login, for the client that started it.
type StartedDeviceLogin struct {
	// DeviceCode is for the client's eyes only: wipe it once it's shown.
	DeviceCode secret.Value
	// UserCode is as people see it, such as BDKF-XQTM.
	UserCode string
	// VerificationURL is the page that asks for the user code, and
	// VerificationURLComplete the same with the code filled in.
	VerificationURL, VerificationURLComplete string
	ExpiresAt                                time.Time
}

// DeviceLogin is a device login that waits for a decision, as the user who
// decides sees it.
type DeviceLogin struct {
	// UserCode is as people see it, such as BDKF-XQTM.
	UserCode string
	// ClientName, IP and UserAgent are of the client that started the
	// login, each "" when it's unknown. The client chooses the first and
	// the last: nothing trusts them.
	ClientName, IP, UserAgent string
	CreatedAt, ExpiresAt      time.Time
}

// Start starts a device login for the client that makes the request that ctx
// carries, which calls itself clientName, or nothing when it's blank. A name
// that's too long, or that has control characters, is an apperr.Validation
// error about body.client_name.
func (d *DeviceLogins) Start(ctx context.Context, clientName string) (StartedDeviceLogin, error) {
	name, err := normalizeClientName(clientName)
	if err != nil {
		return StartedDeviceLogin{}, err
	}
	now := d.s.now()
	expires := now.Add(deviceLoginLifetime)
	tok, hash := token.New(token.DeviceCode)
	params := queries.CreateDeviceLoginParams{
		ID:             ids.New(),
		DeviceCodeHash: hash,
		CreatedAt:      store.TimeToDB(now),
		ExpiresAt:      store.TimeToDB(expires),
	}
	if name != "" {
		params.ClientName = &name
	}
	info := request.FromContext(ctx)
	if info.ClientIP.IsValid() {
		params.Ip = new(info.ClientIP.String())
	}
	if info.UserAgent != "" {
		params.UserAgent = new(truncate(info.UserAgent, maxUserAgentLen))
	}
	err = d.s.db.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		// Of 25.6 billion codes, a free one turns up at once. This is the
		// only writer, so the code is still free when the login takes it.
		for {
			params.UserCode = d.newUserCode()
			taken, err := q.PendingUserCodeExists(ctx, params.UserCode)
			if err != nil {
				return fmt.Errorf("look up a user code: %w", err)
			}
			if !taken {
				break
			}
		}
		return q.CreateDeviceLogin(ctx, params)
	})
	if err != nil {
		tok.Wipe()
		return StartedDeviceLogin{}, fmt.Errorf("auth: start a device login: %w", err)
	}
	shown := formatUserCode(params.UserCode)
	return StartedDeviceLogin{
		DeviceCode:              tok,
		UserCode:                shown,
		VerificationURL:         d.verificationURL,
		VerificationURLComplete: d.verificationURL + "?" + url.Values{"code": {shown}}.Encode(),
		ExpiresAt:               store.TimeFromDB(params.ExpiresAt),
	}, nil
}

// Preview returns the pending login with the user code, for the signed-in
// user who makes the request that ctx carries to decide on. It changes
// nothing. A code that names no login to decide on is
// ErrDeviceLoginNotFound.
func (d *DeviceLogins) Preview(ctx context.Context, userCode string) (DeviceLogin, error) {
	if _, err := caller(ctx); err != nil {
		return DeviceLogin{}, err
	}
	code, ok := normalizeUserCode(userCode)
	if !ok {
		return DeviceLogin{}, ErrDeviceLoginNotFound
	}
	row, err := d.s.db.Read().GetPendingDeviceLogin(ctx, queries.GetPendingDeviceLoginParams{
		UserCode: code,
		Now:      store.TimeToDB(d.s.now()),
	})
	if errors.Is(err, sql.ErrNoRows) {
		return DeviceLogin{}, ErrDeviceLoginNotFound
	}
	if err != nil {
		return DeviceLogin{}, fmt.Errorf("auth: look up a device login: %w", err)
	}
	return DeviceLogin{
		UserCode:   formatUserCode(row.UserCode),
		ClientName: orEmpty(row.ClientName),
		IP:         orEmpty(row.Ip),
		UserAgent:  orEmpty(row.UserAgent),
		CreatedAt:  store.TimeFromDB(row.CreatedAt),
		ExpiresAt:  store.TimeFromDB(row.ExpiresAt),
	}, nil
}

// Approve lets the client of the pending login with the user code sign in as
// the user who makes the request that ctx carries, and records
// device_login.approved. A code that names no login to decide on is
// ErrDeviceLoginNotFound.
func (d *DeviceLogins) Approve(ctx context.Context, userCode string) error {
	return d.decide(ctx, userCode, deviceApproved, audit.DeviceLoginApproved)
}

// Deny refuses the pending login with the user code, as Approve approves
// one, and records device_login.denied.
func (d *DeviceLogins) Deny(ctx context.Context, userCode string) error {
	return d.decide(ctx, userCode, deviceDenied, audit.DeviceLoginDenied)
}

// decide gives the pending login with the user code the status, and records
// the action, in one write transaction.
//
// Only a session decides, never another credential of the user, such as a
// personal access token, which would otherwise turn into a session that can
// do more. The transaction checks that the session is still valid: one that
// was revoked since the request authenticated, such as by a password change,
// must not leave an approval behind, as the revocation ended those that it
// found.
func (d *DeviceLogins) decide(ctx context.Context, userCode, status string, action audit.Action) error {
	p, err := caller(ctx)
	if err != nil {
		return err
	}
	if p.SessionID == "" {
		return errNoSession
	}
	code, ok := normalizeUserCode(userCode)
	if !ok {
		return ErrDeviceLoginNotFound
	}
	now := d.s.now()
	err = d.s.db.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		se, err := q.GetSessionByID(ctx, p.SessionID)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrSessionInvalid
		}
		if err != nil {
			return fmt.Errorf("look up a session: %w", err)
		}
		if !d.s.live(now, se.RevokedAt, se.ExpiresAt, se.LastSeenAt, se.UserStatus) {
			return ErrSessionInvalid
		}
		// The login's session inherits whether the approving session passed
		// MFA (LATER-05).
		var withMFA int64
		if status == deviceApproved && se.MfaVerifiedAt != nil {
			withMFA = 1
		}
		// And the provider that it leaves MFA to (LATER-06).
		var provider *string
		if status == deviceApproved {
			provider = cmp.Or(se.ProviderID, se.ApprovedProviderID)
		}
		row, err := q.DecideDeviceLogin(ctx, queries.DecideDeviceLoginParams{
			UserCode:       code,
			Status:         status,
			Now:            store.TimeToDB(now),
			DecidedBy:      p.ID,
			DecidedWithMfa: withMFA,

			DecidedProviderID: provider,
		})
		if errors.Is(err, sql.ErrNoRows) {
			return ErrDeviceLoginNotFound
		}
		if err != nil {
			return fmt.Errorf("decide: %w", err)
		}
		// The client's IP address, which isn't the request's.
		return d.s.audit.Record(ctx, q, audit.Event{
			Action:     action,
			TargetType: deviceLoginTarget,
			TargetID:   row.ID,
			Details:    audit.Details{"client_name": row.ClientName, "client_ip": row.Ip},
		})
	})
	if err != nil {
		return fmt.Errorf("auth: decide on a device login: %w", err)
	}
	return nil
}

// Redeem signs in the client that holds the device code of an approved
// login, as the user who approved it, and creates a session with the method
// device and the client's name.
//
// It claims the login in a write transaction, which marks the login redeemed
// only if it's approved, and isn't expired: so a login redeems at most once,
// however many requests race. In the same transaction, for an active user,
// it records the sign-in, creates the session and records auth.signed_in. A
// user who isn't active doesn't sign in, and the login stays redeemed.
//
// A pending login is ErrDeviceLoginPending, which records nothing: the
// client polls. A denied one is ErrDeviceLoginDenied, and every other
// failure ErrInvalidDeviceLogin. Those record auth.sign_in_failed on their
// own, about the login if there is one, with the reason.
func (d *DeviceLogins) Redeem(ctx context.Context, deviceCode secret.Value) (SignIn, error) {
	t := deviceCode.Reveal()
	if !token.DeviceCode.Valid(t) {
		return SignIn{}, d.failRedeem(ctx, "", reasonUnknownDeviceLogin)
	}
	hash := token.Hash(t)
	now := d.s.now()

	// Most redemptions are the polls of a pending login, which need no
	// write transaction. The claim checks the login again.
	row, err := d.s.db.Read().GetDeviceLoginByHash(ctx, hash)
	if errors.Is(err, sql.ErrNoRows) {
		return SignIn{}, d.failRedeem(ctx, "", reasonUnknownDeviceLogin)
	}
	if err != nil {
		return SignIn{}, fmt.Errorf("auth: look up a device login: %w", err)
	}
	if reason := whyNotRedeemable(row, now); reason != "" {
		return SignIn{}, d.failRedeem(ctx, row.ID, reason)
	}
	if row.Status == devicePending {
		return SignIn{}, ErrDeviceLoginPending
	}

	var out SignIn
	var reason string
	err = d.s.db.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		login, err := q.ClaimDeviceLogin(ctx, queries.ClaimDeviceLoginParams{DeviceCodeHash: hash, Now: store.TimeToDB(now)})
		if errors.Is(err, sql.ErrNoRows) {
			// It was approved a moment ago: another request redeemed it
			// since, or it was revoked.
			cur, err := q.GetDeviceLoginByHash(ctx, hash)
			if err != nil {
				return fmt.Errorf("look up a device login: %w", err)
			}
			reason = whyNotRedeemable(cur, now)
			return nil
		}
		if err != nil {
			return fmt.Errorf("claim a device login: %w", err)
		}
		u, err := d.s.users.Get(ctx, q, orEmpty(login.DecidedBy))
		if err != nil {
			return err
		}
		if u.Status != users.Active {
			reason = reasonUserDisabled
			return nil
		}
		signedIn, err := d.s.users.RecordSignIn(ctx, q, u.ID, now)
		if err != nil {
			return err
		}
		sessionTok, session, err := d.s.createSession(ctx, q, u.ID, MethodDevice,
			sessionOptions{clientName: login.ClientName, mfa: login.DecidedWithMfa == 1, approvedProviderID: login.DecidedProviderID})
		if err != nil {
			return err
		}
		out = SignIn{Token: sessionTok, Session: session, User: signedIn}
		return d.s.audit.Record(ctx, q, audit.Event{
			Action:     audit.AuthSignedIn,
			Actor:      audit.Actor{Type: audit.ActorUser, ID: signedIn.ID, Email: signedIn.Email},
			TargetType: sessionTarget,
			TargetID:   session.ID,
			Details:    audit.Details{"method": string(MethodDevice)},
		})
	})
	if err != nil {
		out.Token.Wipe()
		return SignIn{}, fmt.Errorf("auth: redeem a device login: %w", err)
	}
	if reason != "" {
		return SignIn{}, d.failRedeem(ctx, row.ID, reason)
	}
	return out, nil
}

// whyNotRedeemable returns why the login can't be redeemed at now, nor later,
// or "" when it's approved, or may still be. A login that was used up says so
// after its expiry too, and a denied one is only expired then.
func whyNotRedeemable(row queries.DeviceLogin, now time.Time) string {
	switch {
	case row.Status == deviceRedeemed:
		return reasonRedeemed
	case row.Status == deviceRevoked:
		return reasonRevoked
	case !now.Before(store.TimeFromDB(row.ExpiresAt)):
		return reasonExpired
	case row.Status == deviceDenied:
		return reasonDenied
	}
	return ""
}

// failRedeem records a failed redemption of the device login with the ID, or
// of none when it's "", for the reason, in a transaction of its own, and
// returns the redemption's error.
func (d *DeviceLogins) failRedeem(ctx context.Context, id, reason string) error {
	e := audit.Event{
		Action:  audit.AuthSignInFailed,
		Outcome: audit.Failed,
		Details: audit.Details{"method": string(MethodDevice), "reason": reason},
	}
	if id != "" {
		e.TargetType, e.TargetID = deviceLoginTarget, id
	}
	if err := d.s.audit.RecordNow(ctx, e); err != nil {
		return fmt.Errorf("auth: record a failed sign-in: %w", err)
	}
	if reason == reasonDenied {
		return ErrDeviceLoginDenied
	}
	return ErrInvalidDeviceLogin
}

// DeleteOldLogins deletes the device logins created more than 24 hours ago,
// whatever became of them. It deletes them in batches of a transaction each,
// and returns how many it deleted.
func (d *DeviceLogins) DeleteOldLogins(ctx context.Context) (int64, error) {
	createdBefore := store.TimeToDB(d.s.now().Add(-deviceLoginRetention))
	var total int64
	for {
		var n int64
		err := d.s.db.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
			var err error
			n, err = q.DeleteOldDeviceLogins(ctx, queries.DeleteOldDeviceLoginsParams{
				CreatedBefore: createdBefore,
				RowLimit:      cleanupBatch,
			})
			return err
		})
		total += n
		if err != nil {
			return total, fmt.Errorf("auth: delete the old device logins: %w", err)
		}
		if n < cleanupBatch {
			return total, nil
		}
	}
}

// CleanupJob returns the lifecycle component that deletes the device logins
// created more than 24 hours ago: in the background at startup, and then
// every hour.
func (d *DeviceLogins) CleanupJob() *lifecycle.Periodic {
	return lifecycle.NewPeriodic(d.s.log, "device login cleanup", cleanupEvery, func(ctx context.Context) error {
		n, err := d.DeleteOldLogins(ctx)
		if n > 0 {
			d.s.log.Info("deleted the device logins created more than 24 hours ago", "count", n)
		}
		return err
	})
}

// randomUserCode returns a random user code, without its hyphen.
func randomUserCode() string {
	// A byte picks a letter evenly only below the largest multiple of the
	// alphabet's length: the others are drawn again.
	const limit = 256 - 256%len(userCodeAlphabet)
	code := make([]byte, 0, userCodeLen)
	var buf [2 * userCodeLen]byte
	for {
		_, _ = rand.Read(buf[:]) // crypto/rand.Read never returns an error
		for _, b := range buf {
			if int(b) >= limit {
				continue
			}
			code = append(code, userCodeAlphabet[int(b)%len(userCodeAlphabet)])
			if len(code) == userCodeLen {
				return string(code)
			}
		}
	}
}

// formatUserCode returns the stored user code as people see it, such as
// BDKF-XQTM.
func formatUserCode(code string) string {
	return code[:userCodeLen/2] + "-" + code[userCodeLen/2:]
}

// normalizeUserCode returns the user code that someone typed in as it's
// stored, and whether it can be one: case, white space and hyphens don't
// matter.
func normalizeUserCode(s string) (string, bool) {
	code := make([]byte, 0, userCodeLen)
	for _, r := range s {
		if unicode.IsSpace(r) || unicode.Is(unicode.Dash, r) {
			continue
		}
		if 'a' <= r && r <= 'z' {
			r -= 'a' - 'A'
		}
		i := strings.IndexRune(userCodeAlphabet, r)
		if len(code) == userCodeLen || i < 0 {
			return "", false
		}
		code = append(code, userCodeAlphabet[i])
	}
	return string(code), len(code) == userCodeLen
}

// normalizeClientName returns the name of a client as the master stores it:
// trimmed of white space, and "" for a client without a name. It must be at
// most maxClientNameLength Unicode code points, in UTF-8, without control
// characters, those that change the direction of the text around them
// included: people read the name before they approve the client. Otherwise
// the error is an apperr.Validation error about body.client_name.
func normalizeClientName(s string) (string, error) {
	name := strings.TrimSpace(s)
	var problem string
	switch {
	case !utf8.ValidString(s):
		problem = "must be valid UTF-8"
	case utf8.RuneCountInString(name) > maxClientNameLength:
		problem = fmt.Sprintf("is longer than %d characters", maxClientNameLength)
	case strings.ContainsFunc(name, func(r rune) bool { return unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r) }):
		problem = "has a control character"
	default:
		return name, nil
	}
	return "", apperr.New(apperr.Validation, "validation_failed", "the client's name is invalid").
		WithDetails(apperr.Detail{Location: "body.client_name", Message: problem})
}

// orEmpty returns the string that p points to, or "" for nil.
func orEmpty(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}
