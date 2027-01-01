// Package invites is the invites (DESIGN §6.3, §7.3): the emails through
// which everyone but the bootstrap admin joins, and the roles that each
// gives.
//
// A holder of users.invite invites an email address with grants: roles in
// projects, platform roles, or both. The grants follow the escalation rule
// of DESIGN §7.3, as if the inviter granted the roles themselves: a project
// grant needs members.manage in the project, and each grant every
// permission of its role. The invite's email links to
// ${MYLAB_FRONTEND_URL}/accept-invite#token=<token>, with an mli_ token that
// works once, for 7 days, until a resend replaces it. The master keeps only
// the token's hash. The invitee previews the invite, and accepts it, which
// creates their account, without a password, gives them the grants that the
// inviter can still give, and signs them in.
//
// An invite is pending until it's accepted, revoked or expired. A pending
// invite past its expiry counts as expired everywhere, before the hourly
// job marks it so. Only pending invites keep their grants, which keep their
// roles from being deleted.
package invites

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"time"

	"github.com/analitika-tech/mylab/internal/master/apperr"
	"github.com/analitika-tech/mylab/internal/master/audit"
	"github.com/analitika-tech/mylab/internal/master/auth"
	"github.com/analitika-tech/mylab/internal/master/ids"
	"github.com/analitika-tech/mylab/internal/master/lifecycle"
	"github.com/analitika-tech/mylab/internal/master/mail"
	"github.com/analitika-tech/mylab/internal/master/ratelimit"
	"github.com/analitika-tech/mylab/internal/master/rbac"
	"github.com/analitika-tech/mylab/internal/master/request"
	"github.com/analitika-tech/mylab/internal/master/store"
	"github.com/analitika-tech/mylab/internal/master/store/queries"
	"github.com/analitika-tech/mylab/internal/master/token"
	"github.com/analitika-tech/mylab/internal/master/users"
	"github.com/analitika-tech/mylab/internal/platform/secret"
)

// The rules of invites (DESIGN §6.3).
const (
	// Lifetime is how long an invite's token works, from the invite's
	// creation or its last resend.
	Lifetime = 7 * 24 * time.Hour
	// MaxGrants is the most grants that an invite gives: more than anyone
	// needs, and few enough that checking them keeps the write transaction
	// short.
	MaxGrants = 100
	// expireEvery is how often the expiry job runs, and expireBatch how many
	// invites it expires in each transaction.
	expireEvery = time.Hour
	expireBatch = 1000
)

// ResendLimit limits the resends of each invite.
var ResendLimit = ratelimit.Limit{Count: 5, Per: 24 * time.Hour}

// TargetType is the target type of the audit events about an invite.
const TargetType = "invite"

// expiryLayout is how an invite's email shows when the invite expires.
const expiryLayout = "2006-01-02 15:04 MST"

// The errors about invites, besides those of packages rbac and users.
var (
	// ErrInviteNotFound is an invite that doesn't exist.
	ErrInviteNotFound = apperr.New(apperr.NotFound, "invite_not_found", "the invite doesn't exist")
	// ErrNotPending is a change to an invite that was accepted, revoked or
	// expired, which nothing changes any more.
	ErrNotPending = apperr.New(apperr.Conflict, "invite_not_pending",
		"the invite isn't pending: it was accepted, revoked or expired")
	// ErrUserExists is an invite for the email address of a user who isn't
	// removed: when it's created, or when it's accepted.
	ErrUserExists = apperr.New(apperr.Conflict, "user_exists", "a user with this email address already exists")
	// ErrInvitePending is an invite for an email address that has a
	// pending invite, which a resend sends again.
	ErrInvitePending = apperr.New(apperr.Conflict, "invite_pending",
		"the email address already has a pending invite: resend it instead").
		WithDetails(apperr.Detail{Location: "body.email", Message: "has a pending invite"})
	// ErrInvalidInvite is a token that previews or accepts no invite,
	// whatever the reason: it isn't an invite's current token, or the
	// invite isn't pending or expired, or its inviter isn't active.
	ErrInvalidInvite = apperr.New(apperr.Unauthenticated, "invalid_or_expired_invite",
		"the invite is invalid, accepted, revoked, replaced by a newer email or expired: ask for a new one")
	// errResendLimited is a resend over ResendLimit.
	errResendLimited = apperr.New(apperr.RateLimited, "rate_limited",
		"the invite was resent too often: try again later")
	// errScopeMismatch is a grant whose role has the wrong scope: a
	// platform grant needs a platform role, and a project grant a project
	// role.
	errScopeMismatch = apperr.New(apperr.Validation, rbac.CodeRoleScopeMismatch,
		"a platform grant needs a platform role, and a project grant a project role")
	// errRollback ends a write transaction that must leave no change, and
	// isn't an error of the operation.
	errRollback = errors.New("invites: roll back")
)

// The reasons of a failed acceptance, which its audit event records and its
// answer never shows.
const (
	// reasonUnknownInvite is a token that no invite has: one that isn't an
	// invite's token at all, or one that a resend replaced.
	reasonUnknownInvite = "unknown_invite"
	reasonAccepted      = "accepted"
	reasonRevoked       = "revoked"
	reasonExpired       = "expired"
	// reasonInviterNotActive is an invite whose inviter is disabled or
	// removed. The invite stays pending: it works again if they're enabled.
	reasonInviterNotActive = "inviter_not_active"
)

// Status is the status of an invite.
type Status string

// The statuses of invites.
const (
	// Pending is an invite that can be accepted, until it expires.
	Pending Status = "pending"
	// Accepted is an invite that created its user.
	Accepted Status = "accepted"
	// Revoked is an invite that a holder of users.invite revoked.
	Revoked Status = "revoked"
	// Expired is an invite that wasn't accepted in time.
	Expired Status = "expired"
)

// Valid reports whether s is a status of invites.
func (s Status) Valid() bool {
	switch s {
	case Pending, Accepted, Revoked, Expired:
		return true
	}
	return false
}

// GrantSpec is a grant that an invite is to give: the role with the ID, in
// the project with the ID, or on the platform when ProjectID is "".
type GrantSpec struct {
	ProjectID string
	RoleID    string
}

// Grant is a role that an invite gives: in a project, or on the platform
// when ProjectID is "".
type Grant struct {
	// ProjectID and ProjectName are the project's, or "" for a platform
	// grant.
	ProjectID   string
	ProjectName string
	RoleID      string
	RoleName    string
}

// Invite is an invite.
type Invite struct {
	ID string
	// Email is the invitee's email address, normalized.
	Email string
	// Status is the invite's status. A pending invite past its expiry is
	// Expired, whether or not the expiry job marked it so yet.
	Status Status
	// Grants are the roles that the invite gives, sorted, while it's
	// pending: an invite that isn't keeps none. Those in projects that the
	// caller doesn't see are left out.
	Grants []Grant
	// ExpiresAt is when the current token stops working.
	ExpiresAt   time.Time
	ResentCount int
	CreatedAt   time.Time
	// CreatedBy is the ID of the inviter.
	CreatedBy string
}

// Preview is what the holder of an invite's token learns about it before
// they accept it.
type Preview struct {
	Email              string
	InviterDisplayName string
	// Grants are the roles that the invite gives, sorted.
	Grants    []Grant
	ExpiresAt time.Time
}

// Acceptance is the outcome of an invite's acceptance: the new user's
// sign-in, and the grants that weren't given.
type Acceptance struct {
	auth.SignIn
	// Dropped are the invite's grants that the inviter could no longer
	// give when it was accepted, sorted.
	Dropped []Grant
}

// Service manages invites. It's safe for concurrent use.
type Service struct {
	db       *store.DB
	rbac     *rbac.Service
	users    *users.Service
	sessions *auth.Service
	audit    *audit.Recorder
	mailer   auth.Mailer
	renderer *mail.Renderer
	log      *slog.Logger
	now      func() time.Time
	// perInvite applies ResendLimit to the IDs of the invites.
	perInvite *ratelimit.Limiter
	// afterChecks, when it's set, is called by Create between its checks
	// and its write transaction: the tests change the world there.
	afterChecks func()
}

// New returns a Service of the invites in db, which authorizes and grants
// with roles, creates the sessions of the new users with sessions, records
// its events with recorder, and sends the emails with mailer, rendered by
// renderer.
func New(db *store.DB, roles *rbac.Service, sessions *auth.Service, recorder *audit.Recorder,
	mailer auth.Mailer, renderer *mail.Renderer, log *slog.Logger,
) *Service {
	return &Service{
		db:        db,
		rbac:      roles,
		users:     users.NewService(),
		sessions:  sessions,
		audit:     recorder,
		mailer:    mailer,
		renderer:  renderer,
		log:       log,
		now:       time.Now,
		perInvite: ratelimit.New(ResendLimit),
	}
}

// Create invites the email address with the grants, and returns the
// invite. The caller needs users.invite. While email isn't set up, it's
// mail.ErrNotConfigured: no one would get the invite's token.
//
// The address must be valid, and grants must hold 1 to MaxGrants grants,
// each once: otherwise the error is a validation error, whose details name
// the field at fault, such as body.grants[2]. For each project of a grant,
// the caller needs members.manage there: a project that they don't see, or
// that doesn't exist, is rbac.ErrProjectNotFound, with a detail that names
// the grant. A role that doesn't exist is rbac.ErrRoleNotFound, and one of
// the wrong scope for its grant role_scope_mismatch, both with details that
// name each grant at fault. The caller must hold every permission of each
// role, in its grant's project or on the platform: otherwise the error is
// rbac's escalation_denied, which names those roles. Only an admin holds
// admin's restricted permissions, so only an admin invites an admin.
//
// An address of a user who isn't removed is ErrUserExists, and one that has
// a pending invite ErrInvitePending. In one transaction, Create stores the
// invite and its grants, with a new token that works for Lifetime, enqueues
// its email, and records invite.created.
func (s *Service) Create(ctx context.Context, email string, specs []GrantSpec) (Invite, error) {
	if err := s.rbac.CheckPlatform(ctx, rbac.UsersInvite); err != nil {
		return Invite{}, err
	}
	if !s.mailer.Configured() {
		return Invite{}, mail.ErrNotConfigured
	}
	normalized, err := users.NormalizeEmail(email)
	if err := apperr.JoinValidation(err, checkGrants(specs)); err != nil {
		return Invite{}, err
	}
	actor, err := s.rbac.Caller(ctx)
	if err != nil {
		return Invite{}, err
	}
	// Before the transaction, since a check records its denials in one of
	// its own.
	for i, g := range specs {
		if g.ProjectID == "" {
			continue
		}
		if err := s.rbac.CheckProject(ctx, rbac.MembersManage, g.ProjectID); err != nil {
			if errors.Is(err, rbac.ErrProjectNotFound) {
				return Invite{}, rbac.ErrProjectNotFound.WithDetails(apperr.Detail{
					Location: grantAt(i) + ".project_id", Message: "isn't a project that you see"})
			}
			return Invite{}, err
		}
	}
	if s.afterChecks != nil {
		s.afterChecks()
	}

	inviterID := request.FromContext(ctx).Principal.ID
	tok, hash := token.New(token.Invite)
	defer tok.Wipe()
	now := s.now()
	expires := now.Add(Lifetime)
	var inv Invite
	err = s.db.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		grants, roles, err := s.grantsOf(ctx, q, specs)
		if err != nil {
			return err
		}
		if err := checkEscalation(actor, grants, roles); err != nil {
			return err
		}
		if err := s.checkAddressFree(ctx, q, normalized, now); err != nil {
			return err
		}
		row, err := q.CreateInvite(ctx, queries.CreateInviteParams{
			ID:        ids.New(),
			Email:     normalized,
			TokenHash: hash,
			ExpiresAt: store.TimeToDB(expires),
			CreatedAt: store.TimeToDB(now),
			CreatedBy: inviterID,
		})
		if err != nil {
			// ErrInvitePending for an address with a pending invite.
			return inviteErrors.Translate(err)
		}
		for _, g := range grants {
			if err := q.AddInviteGrant(ctx, queries.AddInviteGrantParams{
				InviteID:  row.ID,
				ProjectID: nullable(g.ProjectID),
				RoleID:    g.RoleID,
				RoleScope: string(scopeOf(g.ProjectID)),
			}); err != nil {
				return err
			}
		}
		sortGrants(grants)
		if err := s.send(ctx, q, row, grants, tok); err != nil {
			return err
		}
		inv = inviteOf(row, grants, now)
		return s.audit.Record(ctx, q, audit.Event{
			Action:     audit.InviteCreated,
			TargetType: TargetType,
			TargetID:   row.ID,
			Details:    audit.Details{"email": row.Email, "grants": grantIDs(grants)},
		})
	})
	if err != nil {
		return Invite{}, fmt.Errorf("invites: invite %s: %w", normalized, err)
	}
	return inv, nil
}

// List returns up to limit of the invites, in the order of their IDs, from
// the one after the ID after, or from the first when it's "": those of the
// status, or of every status when it's "". The caller needs users.invite.
// The grants of an invite in projects that the caller doesn't see are left
// out (DESIGN §7.3).
func (s *Service) List(ctx context.Context, status Status, after string, limit int) ([]Invite, error) {
	if err := s.rbac.CheckPlatform(ctx, rbac.UsersInvite); err != nil {
		return nil, err
	}
	if status != "" && !status.Valid() {
		return nil, apperr.New(apperr.Validation, "validation_failed", "the status is invalid").
			WithDetails(apperr.Detail{Location: "query.status", Message: "isn't pending, accepted, revoked or expired"})
	}
	actor, err := s.rbac.Caller(ctx)
	if err != nil {
		return nil, err
	}
	now := s.now()
	rows, err := s.db.Read().ListInvites(ctx, queries.ListInvitesParams{
		AfterID:  after,
		Status:   string(status),
		Now:      store.TimeToDB(now),
		RowLimit: int64(limit),
	})
	if err != nil {
		return nil, fmt.Errorf("invites: list the invites: %w", err)
	}
	invites := make([]Invite, len(rows))
	for i, row := range rows {
		var stored []storedGrant
		if err := json.Unmarshal([]byte(row.Grants), &stored); err != nil {
			return nil, fmt.Errorf("invites: the grants of the invite %s: %w", row.ID, err)
		}
		grants := make([]Grant, len(stored))
		for j, g := range stored {
			grants[j] = Grant{ProjectID: deref(g.ProjectID), ProjectName: deref(g.ProjectName), RoleID: g.RoleID, RoleName: g.RoleName}
		}
		sortGrants(grants)
		invites[i] = inviteOf(queries.Invite{
			ID:          row.ID,
			Email:       row.Email,
			Status:      row.Status,
			ExpiresAt:   row.ExpiresAt,
			ResentCount: row.ResentCount,
			CreatedAt:   row.CreatedAt,
			CreatedBy:   row.CreatedBy,
		}, visible(actor, grants), now)
	}
	return invites, nil
}

// Revoke revokes the pending invite with the ID, so that its token no
// longer works. The caller needs users.invite. An invite that doesn't exist
// is ErrInviteNotFound, and one that isn't pending ErrNotPending. In one
// transaction, Revoke marks the invite revoked, deletes its grants, and
// records invite.revoked.
func (s *Service) Revoke(ctx context.Context, id string) error {
	if err := s.rbac.CheckPlatform(ctx, rbac.UsersInvite); err != nil {
		return err
	}
	revokedBy := request.FromContext(ctx).Principal.ID
	now := store.TimeToDB(s.now())
	err := s.db.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		n, err := q.RevokeInvite(ctx, queries.RevokeInviteParams{Now: now, RevokedBy: &revokedBy, ID: id})
		if err != nil {
			return err
		}
		if n == 0 {
			return whyNotPending(ctx, q, id)
		}
		if err := q.DeleteInviteGrants(ctx, id); err != nil {
			return err
		}
		return s.audit.Record(ctx, q, audit.Event{Action: audit.InviteRevoked, TargetType: TargetType, TargetID: id})
	})
	if err != nil {
		return fmt.Errorf("invites: revoke the invite %s: %w", id, err)
	}
	return nil
}

// Resend sends the pending invite with the ID again, with a new token that
// works for Lifetime from now, and returns the invite. The old token stops
// working. The caller needs users.invite. While email isn't set up, it's
// mail.ErrNotConfigured, and the old token keeps working. An invite that doesn't exist is
// ErrInviteNotFound, and one that isn't pending ErrNotPending. Each invite
// is resent at most ResendLimit times: over that, the error is a
// rate_limited one, which says when to try again. In one transaction,
// Resend replaces the token, counts the resend, enqueues the email, and
// records invite.resent.
func (s *Service) Resend(ctx context.Context, id string) (Invite, error) {
	if err := s.rbac.CheckPlatform(ctx, rbac.UsersInvite); err != nil {
		return Invite{}, err
	}
	if !s.mailer.Configured() {
		return Invite{}, mail.ErrNotConfigured
	}
	actor, err := s.rbac.Caller(ctx)
	if err != nil {
		return Invite{}, err
	}
	now := s.now()
	tok, hash := token.New(token.Invite)
	defer tok.Wipe()
	var inv Invite
	err = s.db.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		cur, err := q.GetInvite(ctx, id)
		if err != nil {
			return inviteErrors.Translate(err)
		}
		if !pendingAt(cur, now) {
			return ErrNotPending
		}
		// Only the resends of a pending invite count, so that the limit
		// never hides the 404 or the 409 of another.
		if ok, wait := s.perInvite.AllowAt(id, now); !ok {
			return errResendLimited.WithRetryAfter(wait)
		}
		row, err := q.ReissueInvite(ctx, queries.ReissueInviteParams{
			TokenHash: hash,
			ExpiresAt: store.TimeToDB(now.Add(Lifetime)),
			ID:        id,
		})
		if err != nil {
			return err
		}
		grants, err := grantsOfInvite(ctx, q, id)
		if err != nil {
			return err
		}
		if err := s.send(ctx, q, row, grants, tok); err != nil {
			return err
		}
		inv = inviteOf(row, visible(actor, grants), now)
		return s.audit.Record(ctx, q, audit.Event{
			Action:     audit.InviteResent,
			TargetType: TargetType,
			TargetID:   id,
			Details:    audit.Details{"resent_count": row.ResentCount},
		})
	})
	if err != nil {
		return Invite{}, fmt.Errorf("invites: resend the invite %s: %w", id, err)
	}
	return inv, nil
}

// Preview returns what the holder of the token learns about its invite
// before they accept it. A token that isn't a pending invite's current one,
// or whose invite expired, or whose inviter isn't active, is
// ErrInvalidInvite.
func (s *Service) Preview(ctx context.Context, tok secret.Value) (Preview, error) {
	t := tok.Reveal()
	if !token.Invite.Valid(t) {
		return Preview{}, ErrInvalidInvite
	}
	q := s.db.Read()
	inv, err := q.GetInviteByTokenHash(ctx, token.Hash(t))
	if errors.Is(err, sql.ErrNoRows) {
		return Preview{}, ErrInvalidInvite
	}
	if err != nil {
		return Preview{}, fmt.Errorf("invites: look up an invite: %w", err)
	}
	if !pendingAt(inv, s.now()) {
		return Preview{}, ErrInvalidInvite
	}
	inviter, err := s.users.Get(ctx, q, inv.CreatedBy)
	if err != nil {
		return Preview{}, fmt.Errorf("invites: the inviter of the invite %s: %w", inv.ID, err)
	}
	if inviter.Status != users.Active {
		return Preview{}, ErrInvalidInvite
	}
	grants, err := grantsOfInvite(ctx, q, inv.ID)
	if err != nil {
		return Preview{}, fmt.Errorf("invites: the grants of the invite %s: %w", inv.ID, err)
	}
	return Preview{
		Email:              inv.Email,
		InviterDisplayName: inviter.DisplayName,
		Grants:             grants,
		ExpiresAt:          store.TimeFromDB(inv.ExpiresAt),
	}, nil
}

// Accept accepts the invite whose current token is tok: it creates the
// invitee's account, with the display name, gives them the invite's
// grants, and signs them in, with a session of the method invite.
//
// The display name must be valid: otherwise the error is a validation error
// about body.display_name. A token that isn't a pending invite's current
// one, or whose invite expired, or whose inviter isn't active, is
// ErrInvalidInvite, and records auth.sign_in_failed, with the reason, in a
// transaction of its own. An address that a user who isn't removed has by
// now is ErrUserExists, and leaves the invite pending, as an inviter who
// isn't active does.
//
// In one write transaction, Accept claims the invite, which marks it
// accepted only if it's still pending and not expired, so that it's
// accepted at most once, however many requests race. It creates the user,
// active and without a password, with the inviter as their creator. It
// checks each grant again against the inviter's permissions as they are
// now, under the rules of Create: the grants that the inviter can't give
// any more are dropped, and the others granted, as granted by the inviter,
// each recorded as role_binding.granted. Then it deletes the grants,
// records invite.accepted with the dropped ones, records the sign-in,
// creates the session, and records auth.signed_in. The cached permissions
// are invalidated once it commits.
func (s *Service) Accept(ctx context.Context, tok secret.Value, displayName string) (Acceptance, error) {
	name, err := users.NormalizeDisplayName(displayName)
	if err != nil {
		return Acceptance{}, err
	}
	t := tok.Reveal()
	if !token.Invite.Valid(t) {
		return Acceptance{}, s.failAccept(ctx, "", reasonUnknownInvite)
	}
	hash := token.Hash(t)
	now := s.now()

	var out Acceptance
	var inviteID, reason string
	err = s.db.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		inv, err := q.ClaimInvite(ctx, queries.ClaimInviteParams{TokenHash: hash, Now: store.TimeToDB(now)})
		if errors.Is(err, sql.ErrNoRows) {
			inviteID, reason, err = whyUnclaimed(ctx, q, hash)
			return err
		}
		if err != nil {
			return fmt.Errorf("claim an invite: %w", err)
		}
		inviter, err := s.users.Get(ctx, q, inv.CreatedBy)
		if err != nil {
			return fmt.Errorf("the inviter: %w", err)
		}
		if inviter.Status != users.Active {
			inviteID, reason = inv.ID, reasonInviterNotActive
			return errRollback
		}
		switch _, err := s.users.GetByEmail(ctx, q, inv.Email); {
		case err == nil:
			return ErrUserExists
		case !errors.Is(err, users.ErrNotFound):
			return err
		}
		u, err := s.users.Create(ctx, q, users.NewUser{Email: inv.Email, DisplayName: name, CreatedBy: inviter.ID})
		if err != nil {
			return err
		}
		actor := audit.Actor{Type: audit.ActorUser, ID: u.ID, Email: u.Email}
		dropped, err := s.give(ctx, q, inv, inviter.ID, u.ID, actor)
		if err != nil {
			return err
		}
		if err := q.SetInviteAcceptedBy(ctx, queries.SetInviteAcceptedByParams{AcceptedBy: &u.ID, ID: inv.ID}); err != nil {
			return err
		}
		if err := q.DeleteInviteGrants(ctx, inv.ID); err != nil {
			return err
		}
		err = s.audit.Record(ctx, q, audit.Event{
			Action:     audit.InviteAccepted,
			Actor:      actor,
			TargetType: TargetType,
			TargetID:   inv.ID,
			Details:    audit.Details{"user_id": u.ID, "dropped_grants": grantIDs(dropped)},
		})
		if err != nil {
			return err
		}

		signedIn, err := s.users.RecordSignIn(ctx, q, u.ID, now)
		if err != nil {
			return err
		}
		sessionTok, session, err := s.sessions.CreateSession(ctx, q, u.ID, auth.MethodInvite)
		if err != nil {
			return err
		}
		out = Acceptance{SignIn: auth.SignIn{Token: sessionTok, Session: session, User: signedIn}, Dropped: dropped}
		return s.audit.Record(ctx, q, audit.Event{
			Action:     audit.AuthSignedIn,
			Actor:      actor,
			TargetType: "session",
			TargetID:   session.ID,
			Details:    audit.Details{"method": string(auth.MethodInvite)},
		})
	})
	if errors.Is(err, errRollback) {
		err = nil
	}
	if err != nil {
		out.Token.Wipe()
		return Acceptance{}, fmt.Errorf("invites: accept an invite: %w", err)
	}
	if reason != "" {
		return Acceptance{}, s.failAccept(ctx, inviteID, reason)
	}
	s.rbac.Invalidate()
	return out, nil
}

// give grants the user with the ID userID the grants of the invite inv,
// through q, as granted by the inviter, whose ID is inviterID, and records
// each grant as role_binding.granted by actor. It drops, and returns,
// sorted, the grants that the inviter can't give any more: those that
// Create would refuse now.
func (s *Service) give(ctx context.Context, q *queries.Queries, inv queries.Invite, inviterID, userID string, actor audit.Actor) ([]Grant, error) {
	inviter, err := s.rbac.EffectiveIn(ctx, q, inviterID)
	if err != nil {
		return nil, fmt.Errorf("the inviter's permissions: %w", err)
	}
	grants, err := grantsOfInvite(ctx, q, inv.ID)
	if err != nil {
		return nil, err
	}
	var dropped []Grant
	for _, g := range grants {
		role, err := s.rbac.Role(ctx, q, g.RoleID)
		if err != nil {
			return nil, err
		}
		details := audit.Details{"scope": string(role.Scope), "user_id": userID, "role_id": role.ID, "invite_id": inv.ID}
		if g.ProjectID == "" {
			if !inviter.MayBindPlatform(role) {
				dropped = append(dropped, g)
				continue
			}
			err = s.rbac.GrantPlatformRole(ctx, q, userID, role.ID, inviterID)
		} else {
			if !inviter.HasProject(g.ProjectID, rbac.MembersManage) || !inviter.MayBindProject(g.ProjectID, role) {
				dropped = append(dropped, g)
				continue
			}
			details["project_id"] = g.ProjectID
			err = s.rbac.GrantProjectRole(ctx, q, g.ProjectID, userID, role.ID, inviterID)
		}
		if err != nil {
			return nil, err
		}
		err = s.audit.Record(ctx, q, audit.Event{
			Action:     audit.RoleBindingGranted,
			Actor:      actor,
			ProjectID:  g.ProjectID,
			TargetType: "user",
			TargetID:   userID,
			Details:    details,
		})
		if err != nil {
			return nil, err
		}
	}
	return dropped, nil
}

// whyUnclaimed returns the invite whose current token has the hash, which
// couldn't be claimed, and the reason: "" and reasonUnknownInvite when
// there's no such invite.
func whyUnclaimed(ctx context.Context, q *queries.Queries, hash string) (inviteID, reason string, err error) {
	inv, err := q.GetInviteByTokenHash(ctx, hash)
	if errors.Is(err, sql.ErrNoRows) {
		return "", reasonUnknownInvite, nil
	}
	if err != nil {
		return "", "", fmt.Errorf("look up an invite: %w", err)
	}
	switch Status(inv.Status) {
	case Accepted:
		return inv.ID, reasonAccepted, nil
	case Revoked:
		return inv.ID, reasonRevoked, nil
	default:
		return inv.ID, reasonExpired, nil
	}
}

// failAccept records a failed acceptance, for the reason, about the invite
// with the ID, or no invite when it's "", in a transaction of its own, and
// returns ErrInvalidInvite.
func (s *Service) failAccept(ctx context.Context, inviteID, reason string) error {
	e := audit.Event{
		Action:  audit.AuthSignInFailed,
		Outcome: audit.Failed,
		Details: audit.Details{"method": string(auth.MethodInvite), "reason": reason},
	}
	if inviteID != "" {
		e.TargetType, e.TargetID = TargetType, inviteID
	}
	if err := s.audit.RecordNow(ctx, e); err != nil {
		return fmt.Errorf("invites: record a failed acceptance: %w", err)
	}
	return ErrInvalidInvite
}

// ExpireDue marks the pending invites past their expiry as expired, and
// deletes their grants. It works in batches of a transaction each, and
// returns how many invites it expired.
func (s *Service) ExpireDue(ctx context.Context) (int, error) {
	now := store.TimeToDB(s.now())
	total := 0
	for {
		var n int
		err := s.db.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
			expired, err := q.ExpireInvites(ctx, queries.ExpireInvitesParams{Now: now, RowLimit: expireBatch})
			if err != nil {
				return err
			}
			for _, id := range expired {
				if err := q.DeleteInviteGrants(ctx, id); err != nil {
					return err
				}
			}
			n = len(expired)
			return nil
		})
		if err != nil {
			return total, fmt.Errorf("invites: expire the invites: %w", err)
		}
		total += n
		if n < expireBatch {
			return total, nil
		}
	}
}

// ExpiryJob returns the lifecycle component that marks the pending invites
// past their expiry as expired: in the background at startup, and then
// every hour.
func (s *Service) ExpiryJob() *lifecycle.Periodic {
	return lifecycle.NewPeriodic(s.log, "invite expiry", expireEvery, func(ctx context.Context) error {
		n, err := s.ExpireDue(ctx)
		if n > 0 {
			s.log.Info("expired the invites past their expiry", "count", n)
		}
		return err
	})
}

// inviteErrors translates the errors of the invites' queries.
var inviteErrors = store.ErrorMap{
	NotFound: ErrInviteNotFound,
	Unique:   map[string]*apperr.Error{"invites.email": ErrInvitePending},
}

// storedGrant is a grant as ListInvites returns it, in JSON.
type storedGrant struct {
	ProjectID   *string `json:"project_id"`
	ProjectName *string `json:"project_name"`
	RoleID      string  `json:"role_id"`
	RoleName    string  `json:"role_name"`
}

// grantsOf returns the grants of specs, with the names of their roles and
// projects, and their roles, read through q, in the order of specs. A role
// that doesn't exist is rbac.ErrRoleNotFound, one of the wrong scope for
// its grant errScopeMismatch, and a project that doesn't exist
// rbac.ErrProjectNotFound, each with details that name every grant at
// fault.
func (s *Service) grantsOf(ctx context.Context, q *queries.Queries, specs []GrantSpec) ([]Grant, []rbac.Role, error) {
	grants := make([]Grant, len(specs))
	roles := make([]rbac.Role, len(specs))
	var unknown, mismatched, gone []apperr.Detail
	for i, g := range specs {
		if g.ProjectID != "" {
			p, err := q.GetProject(ctx, g.ProjectID)
			switch {
			case errors.Is(err, sql.ErrNoRows):
				gone = append(gone, apperr.Detail{Location: grantAt(i) + ".project_id", Message: "isn't a project"})
			case err != nil:
				return nil, nil, err
			default:
				grants[i].ProjectID, grants[i].ProjectName = p.ID, p.Name
			}
		}
		r, err := s.rbac.Role(ctx, q, g.RoleID)
		switch {
		case errors.Is(err, rbac.ErrRoleNotFound):
			unknown = append(unknown, apperr.Detail{Location: grantAt(i) + ".role_id", Message: "isn't a role"})
		case err != nil:
			return nil, nil, err
		case r.Scope != scopeOf(g.ProjectID):
			mismatched = append(mismatched, apperr.Detail{Location: grantAt(i) + ".role_id",
				Message: fmt.Sprintf("%s is a %s role", r.Name, r.Scope)})
		default:
			roles[i] = r
			grants[i].RoleID, grants[i].RoleName = r.ID, r.Name
		}
	}
	switch {
	case len(unknown) > 0:
		return nil, nil, rbac.ErrRoleNotFound.WithDetails(unknown...)
	case len(mismatched) > 0:
		return nil, nil, errScopeMismatch.WithDetails(mismatched...)
	case len(gone) > 0:
		return nil, nil, rbac.ErrProjectNotFound.WithDetails(gone...)
	}
	return grants, roles, nil
}

// checkEscalation returns nil when the actor, whose effective permissions
// are actor, may give each grant, whose role is at the same index of roles
// (DESIGN §7.3): hold every permission of the role in the grant's project,
// or on the platform. Otherwise it returns rbac's escalation_denied, which
// names each role at fault once, sorted. members.manage in each project is
// checked before.
func checkEscalation(actor rbac.Effective, grants []Grant, roles []rbac.Role) error {
	var denied []string
	for i, g := range grants {
		r := roles[i]
		may := actor.MayBindPlatform(r)
		if g.ProjectID != "" {
			may = actor.MayBindProject(g.ProjectID, r)
		}
		if !may && !slices.Contains(denied, r.Name) {
			denied = append(denied, r.Name)
		}
	}
	if len(denied) > 0 {
		slices.Sort(denied)
		return rbac.EscalationDenied(denied...)
	}
	return nil
}

// checkAddressFree returns ErrUserExists when a user who isn't removed has
// the email address, reading through q. Otherwise it frees the address of
// its pending invite if that's past its expiry, and so counts as expired
// already: it marks the invite expired, and deletes its grants, through q.
// A pending invite that isn't past its expiry keeps the address: the unique
// index of the pending invites' addresses refuses another, which
// inviteErrors translates to ErrInvitePending.
func (s *Service) checkAddressFree(ctx context.Context, q *queries.Queries, email string, now time.Time) error {
	switch _, err := s.users.GetByEmail(ctx, q, email); {
	case err == nil:
		return ErrUserExists.WithDetails(apperr.Detail{Location: "body.email", Message: "is a user's"})
	case !errors.Is(err, users.ErrNotFound):
		return err
	}
	expired, err := q.ExpireDueInviteOf(ctx, queries.ExpireDueInviteOfParams{Email: email, Now: store.TimeToDB(now)})
	if err != nil {
		return err
	}
	for _, id := range expired {
		if err := q.DeleteInviteGrants(ctx, id); err != nil {
			return err
		}
	}
	return nil
}

// send renders the email of the invite, whose grants are grants and whose
// current token is tok, and enqueues it through q.
func (s *Service) send(ctx context.Context, q *queries.Queries, inv queries.Invite, grants []Grant, tok secret.Value) error {
	inviter, err := s.users.Get(ctx, q, inv.CreatedBy)
	if err != nil {
		return fmt.Errorf("the inviter: %w", err)
	}
	lines := make([]string, len(grants))
	for i, g := range grants {
		lines[i] = g.RoleName + " on the platform"
		if g.ProjectID != "" {
			lines[i] = g.RoleName + " in the project " + g.ProjectName
		}
	}
	m, err := s.renderer.Render(mail.KindInvite, inv.Email, mail.Data{
		"Token":     tok,
		"Inviter":   inviter.DisplayName,
		"Grants":    lines,
		"ExpiresAt": store.TimeFromDB(inv.ExpiresAt).Format(expiryLayout),
	})
	if err != nil {
		return fmt.Errorf("render an invite's email: %w", err)
	}
	defer m.Text.Wipe()
	_, err = s.mailer.Enqueue(ctx, q, m)
	return err
}

// grantsOfInvite returns the grants of the invite with the ID, read through
// q, sorted.
func grantsOfInvite(ctx context.Context, q *queries.Queries, id string) ([]Grant, error) {
	rows, err := q.ListInviteGrants(ctx, id)
	if err != nil {
		return nil, err
	}
	grants := make([]Grant, len(rows))
	for i, r := range rows {
		grants[i] = Grant{ProjectID: deref(r.ProjectID), ProjectName: deref(r.ProjectName), RoleID: r.RoleID, RoleName: r.RoleName}
	}
	sortGrants(grants)
	return grants, nil
}

// whyNotPending returns the error for a change to the invite with the ID
// that changed no row, reading through q: ErrInviteNotFound or
// ErrNotPending.
func whyNotPending(ctx context.Context, q *queries.Queries, id string) error {
	if _, err := q.GetInvite(ctx, id); err != nil {
		return inviteErrors.Translate(err)
	}
	return ErrNotPending
}

// inviteOf returns the invite that row stores, with the grants, at now: one
// that isn't pending then has none.
func inviteOf(row queries.Invite, grants []Grant, now time.Time) Invite {
	status := Status(row.Status)
	if status == Pending && !pendingAt(row, now) {
		status = Expired
	}
	if status != Pending {
		grants = nil
	}
	return Invite{
		ID:          row.ID,
		Email:       row.Email,
		Status:      status,
		Grants:      grants,
		ExpiresAt:   store.TimeFromDB(row.ExpiresAt),
		ResentCount: int(row.ResentCount),
		CreatedAt:   store.TimeFromDB(row.CreatedAt),
		CreatedBy:   row.CreatedBy,
	}
}

// pendingAt reports whether the invite is pending at now: whether it's
// pending, and expires after now.
func pendingAt(inv queries.Invite, now time.Time) bool {
	return Status(inv.Status) == Pending && inv.ExpiresAt > store.TimeToDB(now)
}

// visible returns the grants that the user whose effective permissions are
// e sees: the platform grants, and those in the projects that they see.
func visible(e rbac.Effective, grants []Grant) []Grant {
	return slices.DeleteFunc(slices.Clone(grants), func(g Grant) bool {
		return g.ProjectID != "" && !e.SeesProject(g.ProjectID)
	})
}

// checkGrants returns nil when specs holds 1 to MaxGrants grants, each once.
// Otherwise the error is a validation error, whose details name each
// repetition by its index in grants.
func checkGrants(specs []GrantSpec) error {
	switch {
	case len(specs) == 0:
		return invalid("an invite gives at least one role", "body.grants", "is empty")
	case len(specs) > MaxGrants:
		return invalid("an invite gives at most "+strconv.Itoa(MaxGrants)+" roles", "body.grants",
			"has more than "+strconv.Itoa(MaxGrants)+" grants")
	}
	var repeated []apperr.Detail
	for i, g := range specs {
		if slices.Contains(specs[:i], g) {
			repeated = append(repeated, apperr.Detail{Location: grantAt(i), Message: "is already in the list"})
		}
	}
	if len(repeated) > 0 {
		return apperr.New(apperr.Validation, "validation_failed", "a grant is repeated").WithDetails(repeated...)
	}
	return nil
}

// grantAt returns the location of the grant at index i of a request's
// grants.
func grantAt(i int) string {
	return "body.grants[" + strconv.Itoa(i) + "]"
}

// invalid returns the validation_failed error with the message, about the
// field at location.
func invalid(message, location, problem string) error {
	return apperr.New(apperr.Validation, "validation_failed", message).
		WithDetails(apperr.Detail{Location: location, Message: problem})
}

// grantIDs returns the grants as the audit log records them: by the IDs of
// their projects, null for a platform grant, and roles.
func grantIDs(grants []Grant) []map[string]any {
	out := make([]map[string]any, len(grants))
	for i, g := range grants {
		out[i] = map[string]any{"project_id": nullable(g.ProjectID), "role_id": g.RoleID}
	}
	return out
}

// scopeOf returns the scope of the role of a grant in the project with the
// ID: platform for a platform grant, whose ID is "", and project for a
// project grant.
func scopeOf(projectID string) rbac.Scope {
	if projectID == "" {
		return rbac.ScopePlatform
	}
	return rbac.ScopeProject
}

// sortGrants sorts the grants by project name, which puts the platform
// grants, whose name is "", first, then by project ID, since two projects
// may share a name, and then by role name, which is unique.
func sortGrants(grants []Grant) {
	slices.SortFunc(grants, func(a, b Grant) int {
		return cmp.Or(
			cmp.Compare(a.ProjectName, b.ProjectName),
			cmp.Compare(a.ProjectID, b.ProjectID),
			cmp.Compare(a.RoleName, b.RoleName),
		)
	})
}

// nullable returns nil for "", and otherwise a pointer to s.
func nullable(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// deref returns *s, or "" when s is nil.
func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}
