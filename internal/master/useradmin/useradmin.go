// Package useradmin is the administration of the users (DESIGN §6.3, §7.3):
// listing and reading them under users.read and, under users.manage,
// changing their display names, disabling, enabling and removing them,
// setting their platform roles, and revoking their sessions.
//
// Every change to a user follows the rules of DESIGN §7.3. The actor must
// hold every platform permission that the user holds, and every permission
// of each platform role that the change grants: otherwise the change is a
// 403 escalation_denied, so only an admin changes an admin. Disabling,
// removing or demoting the last active admin is a 409 last_admin, and
// disabling or removing oneself a 409 cannot_modify_self. Removing the last
// owner of a project is a 409 last_owner. Each change runs in one write
// transaction, which records it in the audit log, and the cached
// permissions are invalidated once it commits, so that it applies from the
// next request.
//
// Disabling a user revokes their sessions, and supersedes their sign-in
// links. Removing one revokes their platform and project roles and their
// sessions, and deletes their unused sign-in links. Users are never
// deleted (DESIGN §8): a removed user still names what they created, and
// their email address is free for a new invite.
package useradmin

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/analitika-tech/mylab/internal/master/apperr"
	"github.com/analitika-tech/mylab/internal/master/audit"
	"github.com/analitika-tech/mylab/internal/master/auth"
	"github.com/analitika-tech/mylab/internal/master/oidc"
	"github.com/analitika-tech/mylab/internal/master/pats"
	"github.com/analitika-tech/mylab/internal/master/rbac"
	"github.com/analitika-tech/mylab/internal/master/request"
	"github.com/analitika-tech/mylab/internal/master/store"
	"github.com/analitika-tech/mylab/internal/master/store/queries"
	"github.com/analitika-tech/mylab/internal/master/users"
)

// MaxRoles is the most platform roles that a change may give a user: more
// than anyone needs, and few enough that checking them keeps the write
// transaction short.
const MaxRoles = 100

// TargetType is the target type of the audit events about users.
const TargetType = "user"

// The errors of user administration, besides those of packages rbac, users
// and apperr.
var (
	// ErrLastAdmin is a change that would leave no active user who holds
	// admin: disabling, removing or demoting the last one.
	ErrLastAdmin = apperr.New(apperr.Conflict, "last_admin",
		"the change would leave no active admin: make another user an admin first")
	// ErrCannotModifySelf is an actor who disables or removes themselves.
	ErrCannotModifySelf = apperr.New(apperr.Conflict, "cannot_modify_self",
		"users can't disable or remove themselves: another user who may change them can")
)

// User is a user as user administration shows them. The embedded User has
// the fields that it shows: the ID, the email address, the display name,
// the status, when the password was last set, when the user last signed
// in, and when they were created. The others, such as the password hash,
// are zero.
type User struct {
	users.User
	// PlatformRoles are the platform roles that the user holds, sorted by
	// name.
	PlatformRoles []Role
	// Projects are the projects in which the user holds roles, and which
	// the caller sees, sorted by name, then by ID. List leaves them nil.
	Projects []Project
	// MFAEnabled is whether the user has MFA on (LATER-05).
	MFAEnabled bool
}

// Role is a role that a user holds.
type Role struct {
	ID   string
	Name string
}

// Project is a project in which a user holds roles.
type Project struct {
	ID   string
	Name string
	// Roles are the roles that the user holds in the project, sorted by
	// name.
	Roles []Role
}

// Filter selects the users that List returns.
type Filter struct {
	// Status selects the users of the status, or every user when it's "".
	Status users.Status
	// Email selects the users whose email address starts with it, once it's
	// trimmed of whitespace and lowercased, as addresses are
	// (users.NormalizeEmail), or every user when that's "".
	Email string
}

// Update is a change to a user: the fields that aren't nil change.
type Update struct {
	// Status is the new status: users.Active, which enables the user, or
	// users.Disabled, which disables them. Remove removes them.
	Status *users.Status
	// DisplayName is the new display name, normalized before it's stored.
	DisplayName *string
}

// Service administers the users. It's safe for concurrent use.
type Service struct {
	db       *store.DB
	rbac     *rbac.Service
	users    *users.Service
	sessions *auth.Service
	tokens   *pats.Service
	audit    *audit.Recorder
	now      func() time.Time
	// removalHooks run in the transaction of each removal.
	removalHooks []RemovalHook
	// mfa resets users' MFA (LATER-05), or is nil.
	mfa *auth.MFA
	// sso keeps users' links to OpenID Connect providers (LATER-06), or is
	// nil.
	sso *oidc.Service
}

// SetMFA makes s reset users' MFA with m (LATER-05). It's set before the API
// serves.
func (s *Service) SetMFA(m *auth.MFA) { s.mfa = m }

// SetSSO makes s list and delete users' links to OpenID Connect providers
// with sso, and delete those of a removed user (LATER-06). It's set before
// the API serves.
func (s *Service) SetSSO(sso *oidc.Service) {
	s.sso = sso
	s.AddRemovalHook(sso.UserRemoved)
}

// ResetMFA turns off the MFA of the user with the ID, who lost their
// authenticator app, records mfa.reset, and emails them (LATER-05). The
// caller needs users.manage, and every platform permission that the user
// holds: otherwise the error is escalation_denied, so only an admin resets
// an admin's. Your own is ErrCannotModifySelf: turn it off with a code. A
// user who doesn't exist is users.ErrNotFound, a removed one
// users.ErrRemoved, and one without MFA on auth.ErrMFANotEnabled.
func (s *Service) ResetMFA(ctx context.Context, id string) error {
	if err := checkOwnToken(ctx, id); err != nil {
		return err
	}
	if err := s.rbac.CheckPlatform(ctx, rbac.UsersManage); err != nil {
		return err
	}
	if err := checkNotSelf(ctx, id); err != nil {
		return err
	}
	actor, err := s.rbac.Caller(ctx)
	if err != nil {
		return err
	}
	if s.mfa == nil {
		return errors.New("useradmin: no MFA service")
	}
	err = s.db.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		u, _, err := s.target(ctx, q, actor, id)
		if err != nil {
			return err
		}
		if u.Status == users.Removed {
			return users.ErrRemoved
		}
		return s.mfa.Reset(ctx, q, u)
	})
	if err != nil {
		return fmt.Errorf("useradmin: reset the MFA of the user %s: %w", id, err)
	}
	return nil
}

// RemovalHook deletes what a removed user owns, which goes with the
// account, such as their alert silences (ALR-02): it runs through q, in the
// transaction of the removal, and an error rolls the removal back.
type RemovalHook func(ctx context.Context, q *queries.Queries, userID string) error

// AddRemovalHook adds h to the hooks that run in the transaction of every
// removal. Hooks are added before the API serves.
func (s *Service) AddRemovalHook(h RemovalHook) {
	s.removalHooks = append(s.removalHooks, h)
}

// New returns a Service of the users in db, which authorizes, grants and
// revokes with roles, revokes sessions with sessions and personal access
// tokens with tokens, and records its events with recorder.
func New(db *store.DB, roles *rbac.Service, sessions *auth.Service, tokens *pats.Service, recorder *audit.Recorder) *Service {
	return &Service{
		db:       db,
		rbac:     roles,
		users:    users.NewService(),
		sessions: sessions,
		tokens:   tokens,
		audit:    recorder,
		now:      time.Now,
	}
}

// storedRole is a role as the queries return it, in JSON.
type storedRole struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// storedProject is a project with a user's roles in it, as GetUserWithRoles
// returns it, in JSON.
type storedProject struct {
	ProjectID   string       `json:"project_id"`
	ProjectName string       `json:"project_name"`
	Roles       []storedRole `json:"roles"`
}

// List returns up to limit of the users that the filter selects, removed
// ones included, in the order of their IDs, from the one after the ID
// after, or from the first when it's "", with their platform roles. The
// caller needs users.read. A status that isn't one is a validation error
// about query.status.
func (s *Service) List(ctx context.Context, f Filter, after string, limit int) ([]User, error) {
	if err := s.rbac.CheckPlatform(ctx, rbac.UsersRead); err != nil {
		return nil, err
	}
	if f.Status != "" && !f.Status.Valid() {
		return nil, invalid("the status is invalid", "query.status", "isn't active, disabled or removed")
	}
	rows, err := s.db.Read().ListUsersWithPlatformRoles(ctx, queries.ListUsersWithPlatformRolesParams{
		AfterID:     after,
		Status:      nullable(string(f.Status)),
		EmailPrefix: nullable(strings.ToLower(strings.TrimSpace(f.Email))),
		RowLimit:    int64(limit),
	})
	if err != nil {
		return nil, fmt.Errorf("useradmin: list the users: %w", err)
	}
	list := make([]User, len(rows))
	for i, row := range rows {
		if list[i], err = userOf(row); err != nil {
			return nil, err
		}
	}
	return list, nil
}

// Get returns the user with the ID, removed or not, with their platform
// roles and the projects in which they hold roles that the caller sees. The
// caller needs users.read. A user who doesn't exist is users.ErrNotFound.
func (s *Service) Get(ctx context.Context, id string) (User, error) {
	if err := checkOwnToken(ctx, id); err != nil {
		return User{}, err
	}
	if err := s.rbac.CheckPlatform(ctx, rbac.UsersRead); err != nil {
		return User{}, err
	}
	actor, err := s.rbac.Caller(ctx)
	if err != nil {
		return User{}, err
	}
	u, err := s.read(ctx, s.db.Read(), actor, id)
	if err != nil {
		return User{}, fmt.Errorf("useradmin: get the user %s: %w", id, err)
	}
	return u, nil
}

// Update applies the update to the user with the ID, and returns the user,
// as Get does. The caller needs users.manage, and every platform permission
// that the user holds: otherwise the error is escalation_denied. A user who
// doesn't exist is users.ErrNotFound, and a removed one users.ErrRemoved.
//
// The status is users.Active or users.Disabled, and the display name a
// valid one: otherwise the error is a validation error about body.status or
// body.display_name. Disabling the last active admin is ErrLastAdmin, and
// disabling oneself ErrCannotModifySelf. Disabling a user revokes all their
// sessions, supersedes their sign-in links, and records user.disabled.
// Enabling them, and changing their display name, record user.updated,
// with the names of the fields that changed. An update that changes nothing
// records nothing. Disabling also revokes the user's personal access tokens
// (LATER-01).
func (s *Service) Update(ctx context.Context, id string, upd Update) (User, error) {
	if err := checkOwnToken(ctx, id); err != nil {
		return User{}, err
	}
	if err := s.rbac.CheckPlatform(ctx, rbac.UsersManage); err != nil {
		return User{}, err
	}
	if err := checkUpdate(upd); err != nil {
		return User{}, err
	}
	actor, err := s.rbac.Caller(ctx)
	if err != nil {
		return User{}, err
	}
	var u User
	err = s.db.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		before, held, err := s.target(ctx, q, actor, id)
		if err != nil {
			return err
		}
		if before.Status == users.Removed {
			return users.ErrRemoved
		}
		disable := upd.Status != nil && *upd.Status == users.Disabled && before.Status == users.Active
		if disable {
			if err := s.checkLastAdmin(ctx, q, before, held); err != nil {
				return err
			}
			if err := checkNotSelf(ctx, id); err != nil {
				return err
			}
		}
		var fields []string
		if upd.DisplayName != nil {
			after, err := s.users.SetDisplayName(ctx, q, id, *upd.DisplayName)
			if err != nil {
				return err
			}
			if after.DisplayName != before.DisplayName {
				fields = append(fields, "display_name")
			}
		}
		if upd.Status != nil && *upd.Status != before.Status {
			if _, err := s.users.SetStatus(ctx, q, id, *upd.Status); err != nil {
				return err
			}
			if !disable {
				fields = append(fields, "status")
			}
		}
		if len(fields) > 0 {
			err := s.record(ctx, q, audit.UserUpdated, id, audit.Details{"fields": fields})
			if err != nil {
				return err
			}
		}
		if disable {
			if err := s.disable(ctx, q, id); err != nil {
				return err
			}
		}
		u, err = s.read(ctx, q, actor, id)
		return err
	})
	if err != nil {
		return User{}, fmt.Errorf("useradmin: update the user %s: %w", id, err)
	}
	s.rbac.Invalidate()
	return u, nil
}

// disable revokes the sessions of the user with the ID, whom the caller
// disabled, and supersedes their sign-in links, through q, and records
// user.disabled.
func (s *Service) disable(ctx context.Context, q *queries.Queries, id string) error {
	revoked, err := s.sessions.RevokeSessions(ctx, q, id, "", auth.ReasonUserDisabled)
	if err != nil {
		return err
	}
	// Each token's revocation is recorded as token.revoked.
	if _, err := s.tokens.RevokeAll(ctx, q, id, pats.ReasonUserDisabled); err != nil {
		return err
	}
	_, err = q.SupersedeSignInTokens(ctx, queries.SupersedeSignInTokensParams{
		UserID: id,
		Now:    store.TimeToDB(s.now()),
	})
	if err != nil {
		return err
	}
	return s.record(ctx, q, audit.UserDisabled, id, audit.Details{"sessions_revoked": len(revoked)})
}

// Remove removes the user with the ID (DESIGN §8). The caller needs
// users.manage, and every platform permission that the user holds:
// otherwise the error is escalation_denied. A user who doesn't exist is
// users.ErrNotFound, and a removed one users.ErrRemoved. Removing the last
// active admin is ErrLastAdmin, and removing oneself ErrCannotModifySelf.
// Removing the last owner of projects is rbac.ErrLastOwner, whose details
// name, by ID, those of the projects that the caller sees.
//
// In one transaction, the removal sets the user's status to removed, and
// records when; revokes their platform and project roles, recording
// role_binding.revoked for each; deletes their unused sign-in links;
// revokes their sessions and their personal access tokens; runs the removal
// hooks, which delete what goes with the account, such as their alert
// silences; and records user.removed.
func (s *Service) Remove(ctx context.Context, id string) error {
	if err := checkOwnToken(ctx, id); err != nil {
		return err
	}
	if err := s.rbac.CheckPlatform(ctx, rbac.UsersManage); err != nil {
		return err
	}
	actor, err := s.rbac.Caller(ctx)
	if err != nil {
		return err
	}
	err = s.db.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		u, held, err := s.target(ctx, q, actor, id)
		if err != nil {
			return err
		}
		if u.Status == users.Removed {
			return users.ErrRemoved
		}
		if err := s.checkLastAdmin(ctx, q, u, held); err != nil {
			return err
		}
		if err := checkNotSelf(ctx, id); err != nil {
			return err
		}
		if err := checkLastOwner(ctx, q, actor, id); err != nil {
			return err
		}
		if _, err := s.users.SetStatus(ctx, q, id, users.Removed); err != nil {
			return err
		}
		return s.remove(ctx, q, id, held)
	})
	if err != nil {
		return fmt.Errorf("useradmin: remove the user %s: %w", id, err)
	}
	s.rbac.Invalidate()
	return nil
}

// remove revokes the platform roles held, and the project roles, of the
// user with the ID, whom the caller removed, through q, recording each;
// deletes their unused sign-in links; revokes their sessions; and records
// user.removed.
func (s *Service) remove(ctx context.Context, q *queries.Queries, id string, held []rbac.Role) error {
	for _, r := range held {
		if err := s.rbac.RevokePlatformRole(ctx, q, id, r.ID); err != nil {
			return err
		}
		if err := s.recordBinding(ctx, q, audit.RoleBindingRevoked, "", id, r.ID); err != nil {
			return err
		}
	}
	bindings, err := q.ListUserProjectBindings(ctx, id)
	if err != nil {
		return err
	}
	for _, b := range bindings {
		if err := s.rbac.RevokeProjectRole(ctx, q, b.ProjectID, id, b.RoleID); err != nil {
			return err
		}
		if err := s.recordBinding(ctx, q, audit.RoleBindingRevoked, b.ProjectID, id, b.RoleID); err != nil {
			return err
		}
	}
	if _, err := q.DeleteUnusedSignInTokens(ctx, id); err != nil {
		return err
	}
	revoked, err := s.sessions.RevokeSessions(ctx, q, id, "", auth.ReasonUserRemoved)
	if err != nil {
		return err
	}
	// Each token's revocation is recorded as token.revoked.
	if _, err := s.tokens.RevokeAll(ctx, q, id, pats.ReasonUserRemoved); err != nil {
		return err
	}
	for _, h := range s.removalHooks {
		if err := h(ctx, q, id); err != nil {
			return err
		}
	}
	return s.record(ctx, q, audit.UserRemoved, id, audit.Details{"sessions_revoked": len(revoked)})
}

// SetPlatformRoles sets the platform roles of the user with the ID: from
// now on, they hold the roles with the IDs, and no other. It returns the
// user, as Get does. The caller needs users.manage.
//
// roleIDs holds up to MaxRoles IDs, each once, of platform roles: the IDs
// that aren't a role's are rbac.ErrRoleNotFound, and those of project roles
// rbac.ErrNotPlatformRole, with details that name each, by its index in
// role_ids. An empty roleIDs takes every platform role away. A user who
// doesn't exist is users.ErrNotFound, and a removed one users.ErrRemoved.
//
// The caller must hold every platform permission that the user holds, and
// every permission of each role that the change grants: otherwise the error
// is escalation_denied, which names the roles at fault. Taking admin from
// the last active admin is ErrLastAdmin. In one transaction, the change
// grants and revokes the roles, recording role_binding.granted and
// role_binding.revoked for each. A change that changes nothing writes
// nothing.
func (s *Service) SetPlatformRoles(ctx context.Context, id string, roleIDs []string) (User, error) {
	if err := checkOwnToken(ctx, id); err != nil {
		return User{}, err
	}
	if err := s.rbac.CheckPlatform(ctx, rbac.UsersManage); err != nil {
		return User{}, err
	}
	if err := checkRoleIDs(roleIDs); err != nil {
		return User{}, err
	}
	actor, err := s.rbac.Caller(ctx)
	if err != nil {
		return User{}, err
	}
	var u User
	err = s.db.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		before, err := s.users.Get(ctx, q, id)
		if err != nil {
			return err
		}
		if before.Status == users.Removed {
			return users.ErrRemoved
		}
		wanted, err := s.platformRoles(ctx, q, roleIDs)
		if err != nil {
			return err
		}
		held, err := s.heldRoles(ctx, q, id)
		if err != nil {
			return err
		}
		added, removed := missing(wanted, held), missing(held, wanted)
		if err := mayChange(actor, held, added); err != nil {
			return err
		}
		if err := s.checkLastAdmin(ctx, q, before, removed); err != nil {
			return err
		}
		grantedBy := request.FromContext(ctx).Principal.ID
		for _, r := range added {
			if err := s.rbac.GrantPlatformRole(ctx, q, id, r.ID, grantedBy); err != nil {
				return err
			}
			if err := s.recordBinding(ctx, q, audit.RoleBindingGranted, "", id, r.ID); err != nil {
				return err
			}
		}
		for _, r := range removed {
			if err := s.rbac.RevokePlatformRole(ctx, q, id, r.ID); err != nil {
				return err
			}
			if err := s.recordBinding(ctx, q, audit.RoleBindingRevoked, "", id, r.ID); err != nil {
				return err
			}
		}
		u, err = s.read(ctx, q, actor, id)
		return err
	})
	if err != nil {
		return User{}, fmt.Errorf("useradmin: set the platform roles of the user %s: %w", id, err)
	}
	s.rbac.Invalidate()
	return u, nil
}

// RevokeSessions revokes all the sessions of the user with the ID, as
// revoked_by_admin, recording session.revoked for each. The caller needs
// users.manage, and every platform permission that the user holds:
// otherwise the error is escalation_denied. A user who doesn't exist is
// users.ErrNotFound. A user without sessions, such as a removed one, keeps
// none.
func (s *Service) RevokeSessions(ctx context.Context, id string) error {
	if err := checkOwnToken(ctx, id); err != nil {
		return err
	}
	if err := s.rbac.CheckPlatform(ctx, rbac.UsersManage); err != nil {
		return err
	}
	actor, err := s.rbac.Caller(ctx)
	if err != nil {
		return err
	}
	err = s.db.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		if _, _, err := s.target(ctx, q, actor, id); err != nil {
			return err
		}
		_, err := s.sessions.RevokeSessions(ctx, q, id, "", auth.ReasonRevokedByAdmin)
		return err
	})
	if err != nil {
		return fmt.Errorf("useradmin: revoke the sessions of the user %s: %w", id, err)
	}
	return nil
}

// ListTokens returns up to limit of the personal access tokens of the user
// with the ID, removed or not, in the order of their IDs, from the one after
// the ID after (LATER-01): the active ones, and those that ended in the
// last 30 days. The caller needs users.read. A user who doesn't exist is
// users.ErrNotFound.
func (s *Service) ListTokens(ctx context.Context, id, after string, limit int) ([]pats.Token, error) {
	if err := checkOwnToken(ctx, id); err != nil {
		return nil, err
	}
	if err := s.rbac.CheckPlatform(ctx, rbac.UsersRead); err != nil {
		return nil, err
	}
	q := s.db.Read()
	if _, err := s.users.Get(ctx, q, id); err != nil {
		return nil, err
	}
	return s.tokens.ListUser(ctx, q, id, after, limit)
}

// RevokeToken revokes the personal access token with the ID tokenID of the
// user with the ID, as revoked_by_admin, recording token.revoked
// (LATER-01). The caller needs users.manage, and every platform permission
// that the user holds: otherwise the error is escalation_denied, as for
// their sessions. A user who doesn't exist is users.ErrNotFound, and a
// token that isn't theirs, or that's revoked or expired already,
// pats.ErrNotFound.
func (s *Service) RevokeToken(ctx context.Context, id, tokenID string) error {
	if err := checkOwnToken(ctx, id); err != nil {
		return err
	}
	if err := s.rbac.CheckPlatform(ctx, rbac.UsersManage); err != nil {
		return err
	}
	actor, err := s.rbac.Caller(ctx)
	if err != nil {
		return err
	}
	err = s.db.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		if _, _, err := s.target(ctx, q, actor, id); err != nil {
			return err
		}
		return s.tokens.Revoke(ctx, q, id, tokenID, pats.ReasonRevokedByAdmin)
	})
	if err != nil {
		return fmt.Errorf("useradmin: revoke the token %s of the user %s: %w", tokenID, id, err)
	}
	// What acts on behalf of users looks again, such as the git bindings
	// that the token set up, which pause.
	s.rbac.Invalidate()
	return nil
}

// ListOIDCLinks returns up to limit of the accounts at OpenID Connect
// providers that sign in the user with the ID, in the order of their IDs,
// from the one after the ID after (LATER-06). The caller needs users.read. A
// user who doesn't exist is users.ErrNotFound.
func (s *Service) ListOIDCLinks(ctx context.Context, id, after string, limit int) ([]oidc.Link, error) {
	if err := checkOwnToken(ctx, id); err != nil {
		return nil, err
	}
	if err := s.rbac.CheckPlatform(ctx, rbac.UsersRead); err != nil {
		return nil, err
	}
	if s.sso == nil {
		return nil, errNoSSO
	}
	q := s.db.Read()
	if _, err := s.users.Get(ctx, q, id); err != nil {
		return nil, err
	}
	return s.sso.ListUserLinks(ctx, q, id, after, limit)
}

// UnlinkOIDC deletes the link with the ID linkID of the user with the ID,
// ending their sessions through that provider, and recording
// user.oidc_unlinked (LATER-06). The caller needs users.manage,
// and every platform permission that the user holds: otherwise the error is
// escalation_denied. A user who doesn't exist is users.ErrNotFound, and a
// link that isn't theirs oidc.ErrLinkNotFound.
func (s *Service) UnlinkOIDC(ctx context.Context, id, linkID string) error {
	if err := checkOwnToken(ctx, id); err != nil {
		return err
	}
	if err := s.rbac.CheckPlatform(ctx, rbac.UsersManage); err != nil {
		return err
	}
	if s.sso == nil {
		return errNoSSO
	}
	actor, err := s.rbac.Caller(ctx)
	if err != nil {
		return err
	}
	err = s.db.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		if _, _, err := s.target(ctx, q, actor, id); err != nil {
			return err
		}
		return s.sso.Unlink(ctx, q, id, linkID)
	})
	if err != nil {
		return fmt.Errorf("useradmin: unlink %s from the user %s: %w", linkID, id, err)
	}
	return nil
}

// errNoSSO is a Service without SetSSO.
var errNoSSO = errors.New("useradmin: no single sign-on service")

// errSessionRequired is a personal access token acting on its own user
// through the user administration, which a session alone may do (LATER-01).
var errSessionRequired = apperr.New(apperr.Forbidden, "session_required",
	"a personal access token can't act on its own user: use a session")

// checkOwnToken returns errSessionRequired when the request that ctx
// carries authenticated with a personal access token of the user with the
// ID: a token never manages its own account. A token holds no platform
// permission, so the user administration refuses it anyway; this answers
// it first, as the account's own operations do.
func checkOwnToken(ctx context.Context, id string) error {
	if p := request.FromContext(ctx).Principal; p.Token != nil && p.ID == id {
		return errSessionRequired
	}
	return nil
}

// target returns the user with the ID, removed or not, and the platform
// roles that they hold, sorted by name, read through q, once it has checked
// that the actor, whose effective permissions are actor, may change them:
// that they hold every permission of each of those roles. A user who
// doesn't exist is users.ErrNotFound.
func (s *Service) target(ctx context.Context, q *queries.Queries, actor rbac.Effective, id string) (users.User, []rbac.Role, error) {
	u, err := s.users.Get(ctx, q, id)
	if err != nil {
		return users.User{}, nil, err
	}
	held, err := s.heldRoles(ctx, q, id)
	if err != nil {
		return users.User{}, nil, err
	}
	if err := mayChange(actor, held, nil); err != nil {
		return users.User{}, nil, err
	}
	return u, held, nil
}

// mayChange returns nil when the actor, whose effective permissions are
// actor, may change a user who holds the platform roles held, and grant
// them the roles added (DESIGN §7.3): when they hold every permission of
// each. Otherwise it returns escalation_denied, which names the roles at
// fault, sorted.
func mayChange(actor rbac.Effective, held, added []rbac.Role) error {
	var denied []string
	for _, r := range slices.Concat(held, added) {
		if !actor.MayBindPlatform(r) {
			denied = append(denied, r.Name)
		}
	}
	if len(denied) == 0 {
		return nil
	}
	slices.Sort(denied)
	details := make([]apperr.Detail, len(denied))
	for i, name := range denied {
		details[i] = apperr.Detail{Location: "role", Message: name}
	}
	return apperr.New(apperr.Forbidden, rbac.CodeEscalationDenied,
		"changing a user requires every permission of their platform roles, and of those that the change grants, "+
			"and the caller lacks some of those of "+strings.Join(denied, ", ")).
		WithDetails(details...)
}

// checkLastAdmin returns ErrLastAdmin when the user, who loses the platform
// roles lost, through a change or because they're disabled or removed, is
// the last active admin: when they're active, lose admin, and no other
// active user holds it, as q reads.
func (s *Service) checkLastAdmin(ctx context.Context, q *queries.Queries, u users.User, lost []rbac.Role) error {
	if u.Status != users.Active || !slices.ContainsFunc(lost, isAdmin) {
		return nil
	}
	n, err := s.rbac.ActiveAdmins(ctx, q)
	if err != nil {
		return err
	}
	if n <= 1 {
		return ErrLastAdmin
	}
	return nil
}

// checkNotSelf returns ErrCannotModifySelf when the user with the ID makes
// the request that ctx carries.
func checkNotSelf(ctx context.Context, id string) error {
	if request.FromContext(ctx).Principal.ID == id {
		return ErrCannotModifySelf
	}
	return nil
}

// checkLastOwner returns rbac.ErrLastOwner when the user with the ID is the
// last owner of projects, as q reads: its details name, by ID, those of the
// projects that the actor, whose effective permissions are actor, sees.
// Project names aren't unique.
func checkLastOwner(ctx context.Context, q *queries.Queries, actor rbac.Effective, id string) error {
	owned, err := q.ListLastOwnedProjects(ctx, queries.ListLastOwnedProjectsParams{UserID: id, OwnerRole: rbac.OwnerRole})
	if err != nil {
		return err
	}
	if len(owned) == 0 {
		return nil
	}
	var details []apperr.Detail
	for _, p := range owned {
		if actor.SeesProject(p.ID) {
			details = append(details, apperr.Detail{Location: "project", Message: p.ID})
		}
	}
	return rbac.ErrLastOwner.WithDetails(details...)
}

// record records the action about the user with the ID, through q.
func (s *Service) record(ctx context.Context, q *queries.Queries, action audit.Action, id string, details audit.Details) error {
	return s.audit.Record(ctx, q, audit.Event{
		Action:     action,
		TargetType: TargetType,
		TargetID:   id,
		Details:    details,
	})
}

// recordBinding records the action, role_binding.granted or
// role_binding.revoked, about the binding of the role to the user, through
// q: a platform binding when projectID is "", and otherwise one in the
// project, which the event names, as package members does.
func (s *Service) recordBinding(ctx context.Context, q *queries.Queries, action audit.Action, projectID, userID, roleID string) error {
	details := audit.Details{"scope": string(rbac.ScopePlatform), "user_id": userID, "role_id": roleID}
	if projectID != "" {
		details["scope"] = string(rbac.ScopeProject)
		details["project_id"] = projectID
	}
	return s.audit.Record(ctx, q, audit.Event{
		Action:     action,
		ProjectID:  projectID,
		TargetType: TargetType,
		TargetID:   userID,
		Details:    details,
	})
}

// read returns the user with the ID, as Get does, read through q, with the
// projects that the actor, whose effective permissions are actor, sees.
func (s *Service) read(ctx context.Context, q *queries.Queries, actor rbac.Effective, id string) (User, error) {
	row, err := q.GetUserWithRoles(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return User{}, users.ErrNotFound
	}
	if err != nil {
		return User{}, err
	}
	u, err := userOf(queries.ListUsersWithPlatformRolesRow{
		ID:                row.ID,
		Email:             row.Email,
		DisplayName:       row.DisplayName,
		Status:            row.Status,
		PasswordChangedAt: row.PasswordChangedAt,
		LastSignInAt:      row.LastSignInAt,
		CreatedAt:         row.CreatedAt,
		PlatformRoles:     row.PlatformRoles,
		MfaEnabled:        row.MfaEnabled,
	})
	if err != nil {
		return User{}, err
	}
	var stored []storedProject
	if err := json.Unmarshal([]byte(row.Projects), &stored); err != nil {
		return User{}, fmt.Errorf("useradmin: the projects of the user %s: %w", id, err)
	}
	u.Projects = []Project{}
	for _, p := range stored {
		if actor.SeesProject(p.ProjectID) {
			u.Projects = append(u.Projects, Project{ID: p.ProjectID, Name: p.ProjectName, Roles: rolesOf(p.Roles)})
		}
	}
	slices.SortFunc(u.Projects, func(a, b Project) int {
		return cmp.Or(strings.Compare(a.Name, b.Name), strings.Compare(a.ID, b.ID))
	})
	return u, nil
}

// userOf returns the user of a row of ListUsersWithPlatformRoles.
func userOf(row queries.ListUsersWithPlatformRolesRow) (User, error) {
	var stored []storedRole
	if err := json.Unmarshal([]byte(row.PlatformRoles), &stored); err != nil {
		return User{}, fmt.Errorf("useradmin: the platform roles of the user %s: %w", row.ID, err)
	}
	return User{
		User: users.User{
			ID:                row.ID,
			Email:             row.Email,
			DisplayName:       row.DisplayName,
			Status:            users.Status(row.Status),
			PasswordChangedAt: store.NullTimeFromDB(row.PasswordChangedAt),
			LastSignInAt:      store.NullTimeFromDB(row.LastSignInAt),
			CreatedAt:         store.TimeFromDB(row.CreatedAt),
		},
		PlatformRoles: rolesOf(stored),
		MFAEnabled:    row.MfaEnabled != 0,
	}, nil
}

// rolesOf returns the stored roles, sorted by name.
func rolesOf(stored []storedRole) []Role {
	roles := make([]Role, len(stored))
	for i, r := range stored {
		roles[i] = Role(r)
	}
	slices.SortFunc(roles, func(a, b Role) int { return strings.Compare(a.Name, b.Name) })
	return roles
}

// platformRoles returns the roles with the IDs, read through q, sorted by
// name. The IDs that aren't a role's are rbac.ErrRoleNotFound, and those of
// project roles rbac.ErrNotPlatformRole, with details that name each, by
// its index in ids.
func (s *Service) platformRoles(ctx context.Context, q *queries.Queries, ids []string) ([]rbac.Role, error) {
	var roles []rbac.Role
	var unknown, mismatched []apperr.Detail
	for i, id := range ids {
		r, err := s.rbac.Role(ctx, q, id)
		switch {
		case errors.Is(err, rbac.ErrRoleNotFound):
			unknown = append(unknown, apperr.Detail{Location: roleAt(i), Message: "isn't a role"})
		case err != nil:
			return nil, err
		case r.Scope != rbac.ScopePlatform:
			mismatched = append(mismatched, apperr.Detail{Location: roleAt(i),
				Message: fmt.Sprintf("%s is a %s role", r.Name, r.Scope)})
		default:
			roles = append(roles, r)
		}
	}
	switch {
	case len(unknown) > 0:
		return nil, rbac.ErrRoleNotFound.WithDetails(unknown...)
	case len(mismatched) > 0:
		return nil, rbac.ErrNotPlatformRole.WithDetails(mismatched...)
	}
	sortByName(roles)
	return roles, nil
}

// heldRoles returns the platform roles that the user holds, read through q,
// sorted by name.
func (s *Service) heldRoles(ctx context.Context, q *queries.Queries, userID string) ([]rbac.Role, error) {
	ids, err := q.ListUserPlatformRoleIDs(ctx, userID)
	if err != nil {
		return nil, err
	}
	roles := make([]rbac.Role, len(ids))
	for i, id := range ids {
		if roles[i], err = s.rbac.Role(ctx, q, id); err != nil {
			return nil, err
		}
	}
	sortByName(roles)
	return roles, nil
}

// checkUpdate returns nil when the update's fields are valid, and otherwise
// a validation error about each that isn't.
func checkUpdate(upd Update) error {
	var errs []error
	if upd.Status != nil && *upd.Status != users.Active && *upd.Status != users.Disabled {
		errs = append(errs, invalid("the status is invalid", "body.status", "isn't active or disabled"))
	}
	if upd.DisplayName != nil {
		_, err := users.NormalizeDisplayName(*upd.DisplayName)
		errs = append(errs, err)
	}
	return apperr.JoinValidation(errs...)
}

// checkRoleIDs returns nil when ids holds up to MaxRoles IDs, each once.
// Otherwise the error is a validation error, whose details name each
// repetition by its index in ids.
func checkRoleIDs(ids []string) error {
	if len(ids) > MaxRoles {
		return invalid("a user holds at most "+strconv.Itoa(MaxRoles)+" platform roles", "body.role_ids",
			"has more than "+strconv.Itoa(MaxRoles)+" roles")
	}
	var repeated []apperr.Detail
	for i, id := range ids {
		if slices.Contains(ids[:i], id) {
			repeated = append(repeated, apperr.Detail{Location: roleAt(i), Message: "is already in the list"})
		}
	}
	if len(repeated) > 0 {
		return apperr.New(apperr.Validation, "validation_failed", "a role is repeated").WithDetails(repeated...)
	}
	return nil
}

// roleAt returns the location of the role at index i of a request's
// role_ids.
func roleAt(i int) string {
	return "body.role_ids[" + strconv.Itoa(i) + "]"
}

// invalid returns the validation_failed error with the message, about the
// field at location.
func invalid(message, location, problem string) error {
	return apperr.New(apperr.Validation, "validation_failed", message).
		WithDetails(apperr.Detail{Location: location, Message: problem})
}

// nullable returns s as an optional filter: "" is NULL, which doesn't
// filter.
func nullable(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// isAdmin reports whether r is the built-in admin role: role names are
// unique.
func isAdmin(r rbac.Role) bool {
	return r.Name == rbac.AdminRole
}

// sortByName sorts the roles by name.
func sortByName(roles []rbac.Role) {
	slices.SortFunc(roles, func(a, b rbac.Role) int { return strings.Compare(a.Name, b.Name) })
}

// missing returns the roles of rs that aren't in of, in the order of rs.
func missing(rs, of []rbac.Role) []rbac.Role {
	var out []rbac.Role
	for _, r := range rs {
		if !slices.ContainsFunc(of, func(o rbac.Role) bool { return o.ID == r.ID }) {
			out = append(out, r)
		}
	}
	return out
}
