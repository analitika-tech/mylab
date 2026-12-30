package oidc

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	goidc "github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"

	"github.com/analitika-tech/mylab/internal/master/apperr"
	"github.com/analitika-tech/mylab/internal/master/audit"
	"github.com/analitika-tech/mylab/internal/master/auth"
	"github.com/analitika-tech/mylab/internal/master/encryption"
	"github.com/analitika-tech/mylab/internal/master/ids"
	"github.com/analitika-tech/mylab/internal/master/lifecycle"
	"github.com/analitika-tech/mylab/internal/master/store"
	"github.com/analitika-tech/mylab/internal/master/store/queries"
	"github.com/analitika-tech/mylab/internal/master/token"
	"github.com/analitika-tech/mylab/internal/master/users"
	"github.com/analitika-tech/mylab/internal/platform/secret"
)

// The errors of a sign-in.
var (
	// ErrInvalidAttempt is a state, or an attempt token, that finishes no
	// sign-in, whatever the reason: it isn't an attempt's, or the attempt is
	// used, expired, another provider's or another browser's.
	ErrInvalidAttempt = apperr.New(apperr.Unauthenticated, "invalid_or_expired_oidc_attempt",
		"the single sign-on is invalid, used or expired, or another browser started it: start again")
	// ErrSignInFailed is an answer of the provider that proves no one's
	// identity, whatever the reason. The audit log has it.
	ErrSignInFailed = apperr.New(apperr.Unauthenticated, "oidc_sign_in_failed",
		"the provider's answer doesn't prove who you are: start again, and if it fails again, ask your admin, "+
			"whose audit log says why")
	// ErrUserNotFound is an identity that signs no one in: no active user
	// is linked to it, or has its email address.
	ErrUserNotFound = apperr.New(apperr.Forbidden, "sso_user_not_found",
		"no active myLab user has your email address: ask your myLab admin for an invite")
	// ErrAlreadyLinked is an identity whose email address is a user's who's
	// linked to another identity at the provider.
	ErrAlreadyLinked = apperr.New(apperr.Forbidden, "sso_identity_mismatch",
		"your myLab user is linked to another account at the provider: ask your myLab admin to unlink it")
	// ErrOtherProvider is an identity of a user whose email domain another
	// provider enforces.
	ErrOtherProvider = apperr.New(apperr.Forbidden, "sso_other_provider_required",
		"your email domain signs in through another provider: choose that one")
	// ErrProviderUnavailable is a provider that doesn't answer the master.
	ErrProviderUnavailable = apperr.New(apperr.Unavailable, "oidc_provider_unavailable",
		"the provider doesn't answer the master, or not as it should: try again later")
)

// The rules of an attempt.
const (
	// attemptLifetime is how long the user has to sign in at the provider.
	attemptLifetime = 10 * time.Minute
	// attemptRetention is how long an attempt is kept after its creation,
	// used or not, so that the audit log can tell a used one.
	attemptRetention = 24 * time.Hour
	cleanupEvery     = time.Hour
	cleanupBatch     = 1000
	// maxSubjectLength is the length of the longest subject (OpenID Connect
	// Core 1.0, section 2).
	maxSubjectLength = 255
)

// The reasons of a failed sign-in, which its audit event records and its
// answer doesn't show.
const (
	reasonUnknownState     = "unknown_state"
	reasonUsed             = "used"
	reasonExpired          = "expired"
	reasonOtherProvider    = "started_at_another_provider"
	reasonOtherBrowser     = "started_in_another_browser"
	reasonProviderDisabled = "provider_disabled"
	reasonProviderChanged  = "provider_changed"
	reasonProviderDown     = "provider_unavailable"
	reasonCodeRefused      = "code_refused"
	reasonNoIDToken        = "no_id_token"
	reasonIDTokenExpired   = "id_token_expired"
	reasonIDTokenInvalid   = "invalid_id_token"
	reasonNonce            = "nonce_mismatch"
	reasonEmailUnverified  = "email_not_verified"
	reasonUserNotFound     = "user_not_found"
	reasonUserDisabled     = "user_disabled"
	reasonAlreadyLinked    = "linked_to_another_identity"
	reasonDomainEnforced   = "domain_enforced_by_another_provider"
)

// oauthErrors are the errors of a token endpoint (RFC 6749, section 5.2)
// that the audit log may quote.
var oauthErrors = []string{
	"invalid_request", "invalid_client", "invalid_grant", "unauthorized_client", "unsupported_grant_type", "invalid_scope",
}

// Started is a sign-in that has started, for the browser that started it.
type Started struct {
	// AuthorizationURL is the provider's page to send the browser to.
	AuthorizationURL string
	// AttemptToken is for the browser alone, and never for the provider:
	// Callback takes it. Wipe it once it's shown.
	AttemptToken secret.Value
	ExpiresAt    time.Time
}

// verifierField is the field of an attempt's PKCE verifier.
func verifierField(id string) encryption.Field {
	return encryption.Field{Table: "oidc_attempts", Column: "verifier", RowID: id}
}

// Start starts a sign-in through the enabled provider with the ID, and keeps
// its attempt: the hashes of its state, its nonce and its attempt token, and
// its PKCE verifier, sealed. A provider that doesn't exist or is disabled is
// ErrProviderNotFound, and one that doesn't answer ErrProviderUnavailable.
func (s *Service) Start(ctx context.Context, providerID string) (Started, error) {
	row, err := s.DB.Read().GetOIDCProvider(ctx, providerID)
	if err != nil {
		return Started{}, providerErrors.Translate(err)
	}
	p, err := providerOf(row)
	if err != nil {
		return Started{}, err
	}
	if !p.Enabled {
		return Started{}, ErrProviderNotFound
	}
	d, err := s.discover(ctx, p.Issuer)
	if err != nil {
		if de, ok := errors.AsType[*discoveryError](err); ok {
			s.Log.Warn("can't start a single sign-on", "provider_id", p.ID, "reason", de.problem)
			return Started{}, ErrProviderUnavailable
		}
		return Started{}, err
	}

	id, now := ids.New(), s.now()
	state, stateHash := token.New(token.OIDCState)
	defer state.Wipe()
	attempt, attemptHash := token.New(token.OIDCAttempt)
	nonce, verifier := rand.Text(), oauth2.GenerateVerifier()
	sealed, err := s.Keyring.Seal(ctx, verifierField(id), []byte(verifier))
	if err != nil {
		attempt.Wipe()
		return Started{}, fmt.Errorf("oidc: seal a verifier: %w", err)
	}
	expires := now.Add(attemptLifetime)
	err = s.DB.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		return q.CreateOIDCAttempt(ctx, queries.CreateOIDCAttemptParams{
			ID: id, ProviderID: p.ID, StateHash: stateHash, AttemptHash: attemptHash, NonceHash: token.Hash([]byte(nonce)),
			Verifier: sealed, CreatedAt: store.TimeToDB(now), ExpiresAt: store.TimeToDB(expires),
		})
	})
	if err != nil {
		attempt.Wipe()
		return Started{}, fmt.Errorf("oidc: start a sign-in: %w", err)
	}
	cfg := s.oauthConfig(p, d, "")
	return Started{
		AuthorizationURL: cfg.AuthCodeURL(string(state.Reveal()), goidc.Nonce(nonce), oauth2.S256ChallengeOption(verifier)),
		AttemptToken:     attempt,
		ExpiresAt:        expires,
	}, nil
}

// oauthConfig returns the OAuth 2.0 client of the provider.
func (s *Service) oauthConfig(p Provider, d discovery, clientSecret string) *oauth2.Config {
	return &oauth2.Config{
		ClientID: p.ClientID, ClientSecret: clientSecret, Endpoint: d.endpoint, RedirectURL: s.redirectURL, Scopes: p.Scopes,
	}
}

// CallbackRequest is what the browser brings back from the provider.
type CallbackRequest struct {
	ProviderID string
	// Code and State are the callback URL's.
	Code, State string
	// AttemptToken is Started's, which the browser kept.
	AttemptToken secret.Value
}

// failure is why a sign-in failed.
type failure struct {
	// answer is what the client gets, and reason what the audit log does.
	answer error
	reason string
	// userID is the user who'd have signed in, if one is known, and email
	// the identity's verified address.
	userID, email string
	// code is the token endpoint's error, one of oauthErrors, if any.
	code string
}

func (f *failure) Error() string { return "oidc: " + f.reason }

// fail returns the failure for the reason, which answers with answer.
func fail(answer error, reason string) error { return &failure{answer: answer, reason: reason} }

// identity is who an ID token says signed in at the provider.
type identity struct {
	subject string
	// email is the verified address, normalized.
	email string
}

// Callback finishes a sign-in with what the browser brought back from the
// provider, and creates a session with the method oidc. A user with MFA on
// gets no second step: signing in is the provider's.
//
// It claims the attempt first, so that a state works once, whatever becomes
// of it; the attempt must be the provider's, and the attempt token the one
// that its browser got. Then it exchanges the code, with the PKCE verifier,
// for an ID token, whose signature, issuer, audience, expiry and nonce it
// verifies, and whose email address must be a verified one.
//
// The identity's user is the one that it's linked to, or, for an identity
// without a link, the active user who has its email address, whom it's
// linked to then. A user who isn't active never signs in, linked or not, and
// no user is created. A user whose email domain other providers enforce
// signs in through those alone.
//
// Every failure records auth.sign_in_failed on its own, with the reason.
func (s *Service) Callback(ctx context.Context, r CallbackRequest) (auth.SignIn, error) {
	si, err := s.callback(ctx, r)
	f, ok := errors.AsType[*failure](err)
	if !ok {
		if err != nil {
			return auth.SignIn{}, fmt.Errorf("oidc: sign in: %w", err)
		}
		return si, nil
	}
	details := audit.Details{"method": string(auth.MethodOIDC), "provider_id": r.ProviderID, "reason": f.reason}
	if !ids.Valid(r.ProviderID) {
		delete(details, "provider_id")
	}
	if f.email != "" {
		details["email"] = f.email
	}
	if f.code != "" {
		details["provider_error"] = f.code
	}
	e := audit.Event{Action: audit.AuthSignInFailed, Outcome: audit.Failed, Details: details}
	if f.userID != "" {
		e.TargetType, e.TargetID = "user", f.userID
	}
	if err := s.Audit.RecordNow(ctx, e); err != nil {
		return auth.SignIn{}, fmt.Errorf("oidc: record a failed sign-in: %w", err)
	}
	return auth.SignIn{}, f.answer
}

func (s *Service) callback(ctx context.Context, r CallbackRequest) (auth.SignIn, error) {
	attempt, err := s.claim(ctx, r)
	if err != nil {
		return auth.SignIn{}, err
	}
	row, err := s.DB.Read().GetOIDCProvider(ctx, attempt.ProviderID)
	if err != nil {
		return auth.SignIn{}, providerErrors.Translate(err)
	}
	p, err := providerOf(row)
	if err != nil {
		return auth.SignIn{}, err
	}
	if !p.Enabled {
		return auth.SignIn{}, fail(ErrProviderNotFound, reasonProviderDisabled)
	}
	who, err := s.exchange(ctx, p, row.ClientSecret, attempt, r.Code)
	if err != nil {
		return auth.SignIn{}, err
	}
	return s.signIn(ctx, p, who)
}

// claim marks the attempt that r's state names as used, and returns it, once
// it has checked that it's r's provider's and browser's.
func (s *Service) claim(ctx context.Context, r CallbackRequest) (queries.OIDCAttempt, error) {
	var attempt queries.OIDCAttempt
	if !token.OIDCState.Valid([]byte(r.State)) {
		return attempt, fail(ErrInvalidAttempt, reasonUnknownState)
	}
	hash, now := token.Hash([]byte(r.State)), store.TimeToDB(s.now())
	reason := ""
	err := s.DB.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		var err error
		attempt, err = q.ClaimOIDCAttempt(ctx, queries.ClaimOIDCAttemptParams{StateHash: hash, Now: now})
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		old, err := q.GetOIDCAttemptByState(ctx, hash)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			reason = reasonUnknownState
		case err != nil:
			return err
		case old.UsedAt != nil:
			reason = reasonUsed
		default:
			reason = reasonExpired
		}
		return nil
	})
	switch {
	case err != nil:
		return attempt, fmt.Errorf("claim an attempt: %w", err)
	case reason != "":
	case attempt.ProviderID != r.ProviderID:
		reason = reasonOtherProvider
	case !token.Matches(r.AttemptToken.Reveal(), attempt.AttemptHash):
		reason = reasonOtherBrowser
	default:
		return attempt, nil
	}
	return attempt, fail(ErrInvalidAttempt, reason)
}

// exchange exchanges the code for an ID token at the provider p, whose
// client secret is sealed, and returns the identity that it proves.
func (s *Service) exchange(ctx context.Context, p Provider, sealed []byte, attempt queries.OIDCAttempt, code string) (identity, error) {
	d, err := s.discover(ctx, p.Issuer)
	if err != nil {
		if _, ok := errors.AsType[*discoveryError](err); ok {
			return identity{}, fail(ErrProviderUnavailable, reasonProviderDown)
		}
		return identity{}, err
	}
	clientSecret, err := s.Keyring.Open(ctx, secretField(p.ID), sealed)
	if err != nil {
		return identity{}, fmt.Errorf("open the client secret of the provider %s: %w", p.ID, err)
	}
	defer clientSecret.Wipe()
	verifier, err := s.Keyring.Open(ctx, verifierField(attempt.ID), attempt.Verifier)
	if err != nil {
		return identity{}, fmt.Errorf("open an attempt's verifier: %w", err)
	}
	defer verifier.Wipe()

	ctx = goidc.ClientContext(ctx, s.client)
	tok, err := s.oauthConfig(p, d, string(clientSecret.Reveal())).
		Exchange(ctx, code, oauth2.VerifierOption(string(verifier.Reveal())))
	if err != nil {
		if ctx.Err() != nil {
			return identity{}, ctx.Err()
		}
		re, ok := errors.AsType[*oauth2.RetrieveError](err)
		if !ok {
			// It didn't answer, or with something that isn't a token.
			return identity{}, fail(ErrProviderUnavailable, reasonProviderDown)
		}
		f := &failure{answer: ErrSignInFailed, reason: reasonCodeRefused}
		if slices.Contains(oauthErrors, re.ErrorCode) {
			f.code = re.ErrorCode
		}
		return identity{}, f
	}
	raw, ok := tok.Extra("id_token").(string)
	if !ok || raw == "" {
		return identity{}, fail(ErrSignInFailed, reasonNoIDToken)
	}
	// The signature, by the provider's keys and with an asymmetric
	// algorithm that it announces, the issuer, the audience and the expiry.
	idToken, err := d.Verifier(&goidc.Config{ClientID: p.ClientID, Now: s.now}).Verify(ctx, raw)
	if err != nil {
		if _, ok := errors.AsType[*goidc.TokenExpiredError](err); ok {
			return identity{}, fail(ErrSignInFailed, reasonIDTokenExpired)
		}
		return identity{}, fail(ErrSignInFailed, reasonIDTokenInvalid)
	}
	return identityOf(idToken, p.ClientID, attempt.NonceHash)
}

// identityOf returns the identity of a verified ID token, once it has
// checked what the library leaves to its callers: the nonce, the authorized
// party, and the email address.
func identityOf(t *goidc.IDToken, clientID, nonceHash string) (identity, error) {
	var claims struct {
		AuthorizedParty string `json:"azp"`
		Email           string `json:"email"`
		// EmailVerified is only ever verified as the boolean true: a
		// missing one, or a text, isn't.
		EmailVerified json.RawMessage `json:"email_verified"`
	}
	if err := t.Claims(&claims); err != nil {
		return identity{}, fail(ErrSignInFailed, reasonIDTokenInvalid)
	}
	if !token.Matches([]byte(t.Nonce), nonceHash) {
		return identity{}, fail(ErrSignInFailed, reasonNonce)
	}
	if t.Subject == "" || len(t.Subject) > maxSubjectLength || !utf8.ValidString(t.Subject) ||
		claims.AuthorizedParty != "" && claims.AuthorizedParty != clientID ||
		len(t.Audience) > 1 && claims.AuthorizedParty == "" {
		return identity{}, fail(ErrSignInFailed, reasonIDTokenInvalid)
	}
	if string(claims.EmailVerified) != "true" {
		return identity{}, fail(ErrSignInFailed, reasonEmailUnverified)
	}
	email, err := users.NormalizeEmail(claims.Email)
	// Lowercasing turns some letters into ASCII ones, such as the Kelvin sign
	// into k: an address with one is someone else's than the ASCII one.
	if err != nil || isASCII(email) && !isASCII(claims.Email) {
		return identity{}, fail(ErrSignInFailed, reasonEmailUnverified)
	}
	return identity{subject: t.Subject, email: email}, nil
}

func isASCII(s string) bool {
	return !strings.ContainsFunc(s, func(r rune) bool { return r >= utf8.RuneSelf })
}

// linkErrors translates the errors of the links' queries: the first is a
// user who has a link at the provider already, and the other two identities
// of one user who raced for it.
var linkErrors = store.ErrorMap{
	NotFound: ErrLinkNotFound,
	Unique: map[string]*apperr.Error{
		"oidc_links.provider_id, oidc_links.user_id": ErrAlreadyLinked,
	},
}

// signIn signs in the identity's user, in one transaction: it finds or makes
// the link, creates the session, and records the events.
func (s *Service) signIn(ctx context.Context, p Provider, who identity) (auth.SignIn, error) {
	var out auth.SignIn
	provider := auth.Provider{ID: p.ID, Name: p.Name}
	err := s.DB.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		// Since the exchange, an admin may have changed the provider.
		cur, err := q.GetOIDCProvider(ctx, p.ID)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if err != nil || cur.Enabled != 1 || cur.Issuer != p.Issuer || cur.ClientID != p.ClientID {
			return fail(ErrInvalidAttempt, reasonProviderChanged)
		}
		now := s.now()
		link, err := q.GetOIDCLinkBySubject(ctx, queries.GetOIDCLinkBySubjectParams{ProviderID: p.ID, Subject: who.subject})
		linked := err == nil
		var u users.User
		switch {
		case linked:
			u, err = s.users.Get(ctx, q, link.UserID)
		case errors.Is(err, sql.ErrNoRows):
			u, err = s.users.GetByEmail(ctx, q, who.email)
			if errors.Is(err, users.ErrNotFound) {
				return &failure{answer: ErrUserNotFound, reason: reasonUserNotFound, email: who.email}
			}
		}
		if err != nil {
			return err
		}
		refuse := func(answer error, reason string) error {
			return &failure{answer: answer, reason: reason, userID: u.ID, email: who.email}
		}
		if u.Status != users.Active {
			return refuse(ErrUserNotFound, reasonUserDisabled)
		}
		enforcing, err := auth.EnforcingProviders(ctx, q, u.Email)
		if err != nil {
			return err
		}
		if len(enforcing) > 0 && !slices.ContainsFunc(enforcing, func(e auth.Provider) bool { return e.ID == p.ID }) {
			return refuse(ErrOtherProvider, reasonDomainEnforced)
		}
		actor := audit.Actor{Type: audit.ActorUser, ID: u.ID, Email: u.Email}
		if linked {
			err = q.TouchOIDCLink(ctx, queries.TouchOIDCLinkParams{ID: link.ID, Now: store.TimeToDB(now)})
		} else {
			link, err = q.CreateOIDCLink(ctx, queries.CreateOIDCLinkParams{
				ID: ids.New(), ProviderID: p.ID, UserID: u.ID, Subject: who.subject, Email: who.email,
				CreatedAt: store.TimeToDB(now), LastSignInAt: store.TimeToDB(now),
			})
			if err = linkErrors.Translate(err); errors.Is(err, ErrAlreadyLinked) {
				return refuse(ErrAlreadyLinked, reasonAlreadyLinked)
			}
			if err == nil {
				err = s.recordLink(ctx, q, audit.UserOIDCLinked, actor, link, p.Name)
			}
		}
		if err != nil {
			return err
		}
		signedIn, err := s.users.RecordSignIn(ctx, q, u.ID, now)
		if err != nil {
			return err
		}
		tok, session, err := s.Sessions.CreateProviderSession(ctx, q, u.ID, provider)
		if err != nil {
			return err
		}
		out = auth.SignIn{Token: tok, Session: session, User: signedIn}
		return s.Audit.Record(ctx, q, audit.Event{
			Action:     audit.AuthSignedIn,
			Actor:      actor,
			TargetType: "session",
			TargetID:   session.ID,
			Details:    audit.Details{"method": string(auth.MethodOIDC), "provider_id": p.ID, "provider": p.Name},
		})
	})
	if err != nil {
		out.Wipe()
		return auth.SignIn{}, err
	}
	return out, nil
}

// DeleteOldAttempts deletes the attempts created more than 24 hours ago, in
// batches of a transaction each, and returns how many it deleted.
func (s *Service) DeleteOldAttempts(ctx context.Context) (int64, error) {
	before := store.TimeToDB(s.now().Add(-attemptRetention))
	var total int64
	for {
		var n int64
		err := s.DB.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
			var err error
			n, err = q.DeleteOldOIDCAttempts(ctx, queries.DeleteOldOIDCAttemptsParams{CreatedBefore: before, RowLimit: cleanupBatch})
			return err
		})
		total += n
		if err != nil {
			return total, fmt.Errorf("oidc: delete the old attempts: %w", err)
		}
		if n < cleanupBatch {
			return total, nil
		}
	}
}

// CleanupJob returns the lifecycle component that deletes the attempts
// created more than 24 hours ago: in the background at startup, and then
// every hour.
func (s *Service) CleanupJob() *lifecycle.Periodic {
	return lifecycle.NewPeriodic(s.Log, "single sign-on cleanup", cleanupEvery, func(ctx context.Context) error {
		n, err := s.DeleteOldAttempts(ctx)
		if n > 0 {
			s.Log.Info("deleted the single sign-ons started more than 24 hours ago", "count", n)
		}
		return err
	})
}
