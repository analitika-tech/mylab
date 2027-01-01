package auth

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/analitika-tech/mylab/internal/master/apperr"
	"github.com/analitika-tech/mylab/internal/master/audit"
	"github.com/analitika-tech/mylab/internal/master/ids"
	"github.com/analitika-tech/mylab/internal/master/lifecycle"
	"github.com/analitika-tech/mylab/internal/master/mail"
	"github.com/analitika-tech/mylab/internal/master/ratelimit"
	"github.com/analitika-tech/mylab/internal/master/request"
	"github.com/analitika-tech/mylab/internal/master/store"
	"github.com/analitika-tech/mylab/internal/master/store/queries"
	"github.com/analitika-tech/mylab/internal/master/token"
	"github.com/analitika-tech/mylab/internal/master/users"
	"github.com/analitika-tech/mylab/internal/platform/secret"
)

// ErrInvalidLink is a sign-in link's token that signs no one in, whatever
// the reason: it isn't a link's, or the link is used, superseded or
// expired, or its user isn't active.
var ErrInvalidLink = apperr.New(apperr.Unauthenticated, "invalid_or_expired_link",
	"the sign-in link is invalid, used, replaced by a newer one or expired: request a new one")

// The rules of sign-in links (DESIGN §6.3).
const (
	// linkLifetime is how long a sign-in link works.
	linkLifetime = 15 * time.Minute
	// linkRetention is how long a sign-in link is kept after its creation,
	// whether or not it was used.
	linkRetention = 24 * time.Hour
)

// LinkEmailLimit limits the sign-in links that each email address gets
// (DESIGN §6.3).
var LinkEmailLimit = ratelimit.Limit{Count: 3, Per: 15 * time.Minute}

// The reasons of a failed redemption of a sign-in link, which its audit
// event records and its answer never shows. A user who isn't active is
// reasonUserDisabled, as for a password.
const (
	// reasonUnknownLink is a token that no link has: one that isn't a
	// sign-in link's token at all, or one whose link was deleted.
	reasonUnknownLink = "unknown_link"
	reasonUsed        = "used"
	reasonSuperseded  = "superseded"
	reasonExpired     = "expired"
	// reasonSSOEnforced is a link of a user whose email domain an enabled
	// provider enforces by now (LATER-06).
	reasonSSOEnforced = "sso_enforced"
)

// expiryLayout is how a sign-in link's email shows when the link expires.
const expiryLayout = "2006-01-02 15:04 MST"

// Mailer enqueues emails in the caller's write transaction, as
// *mail.Outbox does.
type Mailer interface {
	Enqueue(ctx context.Context, q *queries.Queries, m mail.Message) (string, error)
	// Configured reports whether email is set up.
	Configured() bool
}

// SignInLinks emails sign-in links to users, and signs in the holders of
// their tokens (DESIGN §6.3). A link is ${MYLAB_FRONTEND_URL}/sign-in
// #token=<token>, with a token that works once, for 15 minutes, until a
// newer link of the user supersedes it. The master keeps only the token's
// hash, and logs and records only the link's user.
type SignInLinks struct {
	s        *Service
	mailer   Mailer
	renderer *mail.Renderer
	// perEmail applies LinkEmailLimit to the normalized email addresses.
	perEmail *ratelimit.Limiter
}

// NewSignInLinks returns a SignInLinks that creates the sessions, and takes
// the time, with s, and sends the emails with mailer, rendered by renderer.
func NewSignInLinks(s *Service, mailer Mailer, renderer *mail.Renderer) *SignInLinks {
	return &SignInLinks{s: s, mailer: mailer, renderer: renderer, perEmail: ratelimit.New(LinkEmailLimit)}
}

// Request emails a sign-in link to the active user who has the email
// address. In one write transaction, it supersedes the user's links that
// aren't used, creates the new one, and enqueues the email.
//
// A user whose email domain an enabled OpenID Connect provider enforces gets
// an email that says to use single sign-on, and no link (LATER-06). The
// answer is the same, so the request tells no one who enforces what.
//
// Each email address gets at most LinkEmailLimit of requests, counted
// whether or not the address is a user's. Requests over the limit, for an
// address that isn't a user's or a valid one, or for a user who isn't
// active, do nothing. Request returns nil in all these cases, so that its
// caller can't tell them apart: only a failure of the database is an
// error.
//
// While email isn't set up, every request is mail.ErrNotConfigured, whatever
// the address, which Request doesn't look at: so it tells no one who has an
// account either.
func (l *SignInLinks) Request(ctx context.Context, email string) error {
	if !l.mailer.Configured() {
		return mail.ErrNotConfigured
	}
	// No user has an address that isn't valid, so it isn't counted either.
	normalized, err := users.NormalizeEmail(email)
	if err != nil {
		return nil
	}
	now := l.s.now()
	if ok, _ := l.perEmail.AllowAt(normalized, now); !ok {
		return nil
	}
	// The lookup keeps unknown addresses out of the write transaction, which
	// checks the user's status.
	u, err := l.s.users.GetByEmail(ctx, l.s.db.Read(), normalized)
	if errors.Is(err, users.ErrNotFound) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("auth: look up a user: %w", err)
	}
	enforcing, err := EnforcingProviders(ctx, l.s.db.Read(), u.Email)
	if err != nil {
		return err
	}
	if len(enforcing) > 0 {
		return l.sendNotice(ctx, u, enforcing, now)
	}

	tok, hash := token.New(token.SignInLink)
	defer tok.Wipe()
	expires := now.Add(linkLifetime)
	m, err := l.renderer.Render(mail.KindSignInLink, u.Email, mail.Data{
		"Token":     tok,
		"ExpiresAt": expires.UTC().Format(expiryLayout),
	})
	if err != nil {
		return fmt.Errorf("auth: render a sign-in link's email: %w", err)
	}
	defer m.Text.Wipe()
	params := queries.CreateSignInTokenParams{
		ID:        ids.New(),
		UserID:    u.ID,
		TokenHash: hash,
		CreatedAt: store.TimeToDB(now),
		ExpiresAt: store.TimeToDB(expires),
	}
	if ip := request.FromContext(ctx).ClientIP; ip.IsValid() {
		params.Ip = new(ip.String())
	}

	err = l.s.db.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		// Only an active user gets a link, which this checks here, where no
		// one can disable the user before the link exists.
		cur, err := l.s.users.Get(ctx, q, u.ID)
		if err != nil {
			return err
		}
		if cur.Status != users.Active {
			return nil
		}
		_, err = q.SupersedeSignInTokens(ctx, queries.SupersedeSignInTokensParams{UserID: u.ID, Now: store.TimeToDB(now)})
		if err != nil {
			return fmt.Errorf("supersede the sign-in links: %w", err)
		}
		if err := q.CreateSignInToken(ctx, params); err != nil {
			return fmt.Errorf("create a sign-in link: %w", err)
		}
		_, err = l.mailer.Enqueue(ctx, q, m)
		return err
	})
	if err != nil {
		return fmt.Errorf("auth: request a sign-in link: %w", err)
	}
	return nil
}

// EnforcingProviders returns the enabled OpenID Connect providers that
// enforce single sign-on for the domain of the email address, a normalized
// one, by name, read through q (LATER-06).
func EnforcingProviders(ctx context.Context, q *queries.Queries, email string) ([]Provider, error) {
	rows, err := q.ListOIDCProvidersEnforcing(ctx, email[strings.LastIndexByte(email, '@')+1:])
	if err != nil {
		return nil, fmt.Errorf("auth: look up who enforces single sign-on: %w", err)
	}
	providers := make([]Provider, len(rows))
	for i, r := range rows {
		providers[i] = Provider{ID: r.ID, Name: r.Name}
	}
	return providers, nil
}

// sendNotice emails u, who asked for a sign-in link at now, to sign in
// through one of the providers instead, unless they're no longer active, and
// supersedes the links that they still have (LATER-06).
func (l *SignInLinks) sendNotice(ctx context.Context, u users.User, providers []Provider, now time.Time) error {
	names := make([]string, len(providers))
	for i, p := range providers {
		names[i] = p.Name
	}
	m, err := l.renderer.Render(mail.KindSSORequired, u.Email, mail.Data{"Providers": strings.Join(names, " or ")})
	if err != nil {
		return fmt.Errorf("auth: render a single sign-on notice: %w", err)
	}
	defer m.Text.Wipe()
	err = l.s.db.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		cur, err := l.s.users.Get(ctx, q, u.ID)
		if err != nil {
			return err
		}
		if cur.Status != users.Active {
			return nil
		}
		_, err = q.SupersedeSignInTokens(ctx, queries.SupersedeSignInTokensParams{UserID: u.ID, Now: store.TimeToDB(now)})
		if err != nil {
			return fmt.Errorf("supersede the sign-in links: %w", err)
		}
		_, err = l.mailer.Enqueue(ctx, q, m)
		return err
	})
	if err != nil {
		return fmt.Errorf("auth: send a single sign-on notice: %w", err)
	}
	return nil
}

// Redeem signs in the user whose sign-in link has the token, and creates a
// session with the method sign_in_link.
//
// It claims the link in a write transaction, which marks the link used only
// if it was neither used nor superseded, and isn't expired: so a link
// redeems at most once, however many requests race. In the same
// transaction, for an active user, it records the sign-in, creates the
// session and records auth.signed_in. A user who isn't active doesn't sign
// in, and the link stays used; nor does one whose email domain a provider
// enforces since the link was sent (LATER-06).
//
// Every failure is ErrInvalidLink, and records auth.sign_in_failed on its
// own, about the link's user if there is one, with the reason.
func (l *SignInLinks) Redeem(ctx context.Context, tok secret.Value) (SignIn, error) {
	t := tok.Reveal()
	if !token.SignInLink.Valid(t) {
		return SignIn{}, l.failRedeem(ctx, "", reasonUnknownLink)
	}
	hash := token.Hash(t)
	now := l.s.now()

	var out SignIn
	var userID, reason string
	err := l.s.db.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		link, err := q.ClaimSignInToken(ctx, queries.ClaimSignInTokenParams{TokenHash: hash, Now: store.TimeToDB(now)})
		if errors.Is(err, sql.ErrNoRows) {
			userID, reason, err = l.whyUnclaimed(ctx, q, hash)
			return err
		}
		if err != nil {
			return fmt.Errorf("claim a sign-in link: %w", err)
		}
		u, err := l.s.users.Get(ctx, q, link.UserID)
		if err != nil {
			return err
		}
		if u.Status != users.Active {
			userID, reason = u.ID, reasonUserDisabled
			return nil
		}
		// A link from before the user's domain was enforced signs no one in.
		if enforcing, err := EnforcingProviders(ctx, q, u.Email); err != nil {
			return err
		} else if len(enforcing) > 0 {
			userID, reason = u.ID, reasonSSOEnforced
			return nil
		}
		// A user with MFA on gets the second step, and no session yet: the
		// link is used up all the same.
		if ch, err := l.s.secondStep(ctx, q, u.ID, MethodSignInLink); err != nil || ch != nil {
			out = SignIn{User: u, Challenge: ch}
			return err
		}

		signedIn, err := l.s.users.RecordSignIn(ctx, q, u.ID, now)
		if err != nil {
			return err
		}
		sessionTok, session, err := l.s.CreateSession(ctx, q, u.ID, MethodSignInLink)
		if err != nil {
			return err
		}
		out = SignIn{Token: sessionTok, Session: session, User: signedIn}
		return l.s.audit.Record(ctx, q, audit.Event{
			Action:     audit.AuthSignedIn,
			Actor:      audit.Actor{Type: audit.ActorUser, ID: signedIn.ID, Email: signedIn.Email},
			TargetType: sessionTarget,
			TargetID:   session.ID,
			Details:    audit.Details{"method": string(MethodSignInLink)},
		})
	})
	if err != nil {
		out.Wipe()
		return SignIn{}, fmt.Errorf("auth: redeem a sign-in link: %w", err)
	}
	if reason != "" {
		return SignIn{}, l.failRedeem(ctx, userID, reason)
	}
	return out, nil
}

// whyUnclaimed returns the user of the link whose token has the hash, which
// couldn't be claimed, and the reason: "" and reasonUnknownLink when there's
// no such link.
func (l *SignInLinks) whyUnclaimed(ctx context.Context, q *queries.Queries, hash string) (userID, reason string, err error) {
	link, err := q.GetSignInTokenByHash(ctx, hash)
	if errors.Is(err, sql.ErrNoRows) {
		return "", reasonUnknownLink, nil
	}
	if err != nil {
		return "", "", fmt.Errorf("look up a sign-in link: %w", err)
	}
	switch {
	case link.UsedAt != nil:
		return link.UserID, reasonUsed, nil
	case link.SupersededAt != nil:
		return link.UserID, reasonSuperseded, nil
	default:
		return link.UserID, reasonExpired, nil
	}
}

// failRedeem records a failed redemption of a sign-in link, for the reason,
// about the user with the ID, or no one when it's "", in a transaction of
// its own, and returns ErrInvalidLink.
func (l *SignInLinks) failRedeem(ctx context.Context, userID, reason string) error {
	e := audit.Event{
		Action:  audit.AuthSignInFailed,
		Outcome: audit.Failed,
		Details: audit.Details{"method": string(MethodSignInLink), "reason": reason},
	}
	if userID != "" {
		e.TargetType, e.TargetID = "user", userID
	}
	if err := l.s.audit.RecordNow(ctx, e); err != nil {
		return fmt.Errorf("auth: record a failed sign-in: %w", err)
	}
	return ErrInvalidLink
}

// DeleteOldLinks deletes the sign-in links created more than 24 hours ago,
// used or not. It deletes them in batches of a transaction each, and
// returns how many it deleted.
func (l *SignInLinks) DeleteOldLinks(ctx context.Context) (int64, error) {
	createdBefore := store.TimeToDB(l.s.now().Add(-linkRetention))
	var total int64
	for {
		var n int64
		err := l.s.db.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
			var err error
			n, err = q.DeleteOldSignInTokens(ctx, queries.DeleteOldSignInTokensParams{
				CreatedBefore: createdBefore,
				RowLimit:      cleanupBatch,
			})
			return err
		})
		total += n
		if err != nil {
			return total, fmt.Errorf("auth: delete the old sign-in links: %w", err)
		}
		if n < cleanupBatch {
			return total, nil
		}
	}
}

// CleanupJob returns the lifecycle component that deletes the sign-in links
// created more than 24 hours ago: in the background at startup, and then
// every hour.
func (l *SignInLinks) CleanupJob() *lifecycle.Periodic {
	return lifecycle.NewPeriodic(l.s.log, "sign-in link cleanup", cleanupEvery, func(ctx context.Context) error {
		n, err := l.DeleteOldLinks(ctx)
		if n > 0 {
			l.s.log.Info("deleted the sign-in links created more than 24 hours ago", "count", n)
		}
		return err
	})
}
