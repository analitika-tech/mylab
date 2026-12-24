// Package members is the members of the projects (DESIGN §7.3): the users
// who hold roles in a project, and the changes to their roles there.
//
// Changes follow the rules of DESIGN §7.3. The actor needs members.manage
// in the project, and every permission of each role that the change grants
// or revokes there: otherwise the change is a 403 escalation_denied. A
// change that would leave the project without an owner is a 409
// last_owner. Users change their own roles under the same rules. Each grant
// and revoke is recorded in the audit log, and the cached permissions are
// invalidated once the change commits, so that it applies from the next
// request. People without an account join through invites (RBAC-04).
package members

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/analitika-tech/myLab/internal/master/apperr"
	"github.com/analitika-tech/myLab/internal/master/audit"
	"github.com/analitika-tech/myLab/internal/master/rbac"
	"github.com/analitika-tech/myLab/internal/master/request"
	"github.com/analitika-tech/myLab/internal/master/store"
	"github.com/analitika-tech/myLab/internal/master/store/queries"
	"github.com/analitika-tech/myLab/internal/master/users"
)

// MaxRoles is the most roles that a change may give a member: more than a
// member needs, and few enough that checking them keeps the write
// transaction short.
const MaxRoles = 100

// TargetType is the target type of the audit events about a member's roles:
// they're about the user.
const TargetType = "user"

// The errors about members, besides those of packages rbac and users.
var (
	// ErrMemberNotFound is a user who holds no role in the project.
	ErrMemberNotFound = apperr.New(apperr.NotFound, "member_not_found", "the user holds no role in the project")
	// ErrUserNotActive is a disabled user, who can't be given roles while
	// they're disabled.
	ErrUserNotActive = apperr.New(apperr.Conflict, "user_not_active", "the user isn't active: enable them first")
)

// Member is a user who holds roles in a project.
type Member struct {
	UserID      string
	Email       string
	DisplayName string
	Status      users.Status
	// Roles are the roles that the user holds in the project, sorted by
	// name.
	Roles []Role
}

// Role is a role that a member holds.
type Role struct {
	ID   string
	Name string
}

// Service manages the members of the projects. It's safe for concurrent
// use.
type Service struct {
	db    *store.DB
	rbac  *rbac.Service
	users *users.Service
	audit *audit.Recorder
}

// New returns a Service of the members of the projects in db, which
// authorizes, grants and revokes with roles, and records its events with
// recorder.
func New(db *store.DB, roles *rbac.Service, recorder *audit.Recorder) *Service {
	return &Service{db: db, rbac: roles, users: users.NewService(), audit: recorder}
}

// storedRole is a role as ListProjectMembers returns it, in JSON.
type storedRole struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// List returns up to limit of the members of the project with the ID, in
// the order of their user IDs, from the one after the ID after, or from the
// first when it's "". The caller needs members.read in the project.
func (s *Service) List(ctx context.Context, projectID, after string, limit int) ([]Member, error) {
	if err := s.rbac.CheckProject(ctx, rbac.MembersRead, projectID); err != nil {
		return nil, err
	}
	rows, err := s.db.Read().ListProjectMembers(ctx, queries.ListProjectMembersParams{
		ProjectID: projectID,
		AfterID:   after,
		RowLimit:  int64(limit),
	})
	if err != nil {
		return nil, fmt.Errorf("members: list the members of the project %s: %w", projectID, err)
	}
	members := make([]Member, len(rows))
	for i, row := range rows {
		var stored []storedRole
		if err := json.Unmarshal([]byte(row.Roles), &stored); err != nil {
			return nil, fmt.Errorf("members: the roles of the user %s in the project %s: %w", row.ID, projectID, err)
		}
		roles := make([]Role, len(stored))
		for j, r := range stored {
			roles[j] = Role(r)
		}
		slices.SortFunc(roles, func(a, b Role) int { return strings.Compare(a.Name, b.Name) })
		members[i] = Member{
			UserID:      row.ID,
			Email:       row.Email,
			DisplayName: row.DisplayName,
			Status:      users.Status(row.Status),
			Roles:       roles,
		}
	}
	return members, nil
}

// SetRoles sets the roles of the user with the ID in the project with the
// ID: from now on, they hold there the roles with the IDs, and no other.
// It returns the member. The caller needs members.manage in the project.
//
// roleIDs holds 1 to MaxRoles IDs, each once, of project roles: the IDs
// that aren't a role's are rbac.ErrRoleNotFound, and those of platform
// roles rbac.ErrNotProjectRole, with details that name each, by its index
// in role_ids. The user must exist and not be removed, or the error is
// users.ErrNotFound, and be active, or it's ErrUserNotActive.
//
// The caller must hold, in the project, every permission of each role that
// the change grants or revokes (rbac.Effective.MayBindProject): otherwise
// the error is rbac's escalation_denied, which names those roles. A change
// that takes owner from the project's last owner is rbac.ErrLastOwner. In
// one transaction, the change grants and revokes the roles, recording
// role_binding.granted and role_binding.revoked for each. A change that
// changes nothing writes nothing.
func (s *Service) SetRoles(ctx context.Context, projectID, userID string, roleIDs []string) (Member, error) {
	if err := s.rbac.CheckProject(ctx, rbac.MembersManage, projectID); err != nil {
		return Member{}, err
	}
	if err := checkRoleIDs(roleIDs); err != nil {
		return Member{}, err
	}
	actor, err := s.rbac.Caller(ctx)
	if err != nil {
		return Member{}, err
	}
	var m Member
	err = s.db.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		u, err := s.users.Get(ctx, q, userID)
		if err != nil {
			return err
		}
		switch u.Status {
		case users.Removed:
			return users.ErrNotFound
		case users.Disabled:
			return ErrUserNotActive
		}
		wanted, err := s.projectRoles(ctx, q, roleIDs)
		if err != nil {
			return err
		}
		held, err := s.heldRoles(ctx, q, projectID, userID)
		if err != nil {
			return err
		}
		if err := s.change(ctx, q, actor, projectID, userID, missing(wanted, held), missing(held, wanted)); err != nil {
			return err
		}
		m = Member{UserID: u.ID, Email: u.Email, DisplayName: u.DisplayName, Status: u.Status, Roles: make([]Role, len(wanted))}
		for i, r := range wanted {
			m.Roles[i] = Role{ID: r.ID, Name: r.Name}
		}
		return nil
	})
	if err != nil {
		return Member{}, fmt.Errorf("members: set the roles of the user %s in the project %s: %w", userID, projectID, err)
	}
	s.rbac.Invalidate()
	return m, nil
}

// Remove revokes every role of the user with the ID in the project with the
// ID, so that they're no longer a member. The caller needs members.manage
// in the project. A user who holds no role there is ErrMemberNotFound. The
// rules, and the records, are those of SetRoles: the caller must hold every
// permission of each of the user's roles there, and the project's last
// owner can't be removed.
func (s *Service) Remove(ctx context.Context, projectID, userID string) error {
	if err := s.rbac.CheckProject(ctx, rbac.MembersManage, projectID); err != nil {
		return err
	}
	actor, err := s.rbac.Caller(ctx)
	if err != nil {
		return err
	}
	err = s.db.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		held, err := s.heldRoles(ctx, q, projectID, userID)
		if err != nil {
			return err
		}
		if len(held) == 0 {
			return ErrMemberNotFound
		}
		return s.change(ctx, q, actor, projectID, userID, nil, held)
	})
	if err != nil {
		return fmt.Errorf("members: remove the user %s from the project %s: %w", userID, projectID, err)
	}
	s.rbac.Invalidate()
	return nil
}

// change grants the user the added roles in the project, and revokes the
// removed ones, through q, once it has checked that the actor, whose
// effective permissions are actor, may (DESIGN §7.3): that they may bind
// each role there, and that the project keeps an owner. It records each
// grant and revoke.
func (s *Service) change(ctx context.Context, q *queries.Queries, actor rbac.Effective, projectID, userID string, added, removed []rbac.Role) error {
	var denied []string
	for _, r := range slices.Concat(added, removed) {
		if !actor.MayBindProject(projectID, r) {
			denied = append(denied, r.Name)
		}
	}
	if len(denied) > 0 {
		slices.Sort(denied)
		return rbac.EscalationDenied(denied...)
	}
	if slices.ContainsFunc(removed, isOwner) {
		others, err := q.CountOtherProjectOwners(ctx, queries.CountOtherProjectOwnersParams{
			ProjectID: projectID,
			UserID:    userID,
			OwnerRole: rbac.OwnerRole,
		})
		if err != nil {
			return err
		}
		if others == 0 {
			return rbac.ErrLastOwner
		}
	}
	grantedBy := request.FromContext(ctx).Principal.ID
	for _, r := range added {
		if err := s.rbac.GrantProjectRole(ctx, q, projectID, userID, r.ID, grantedBy); err != nil {
			return err
		}
		if err := s.record(ctx, q, audit.RoleBindingGranted, projectID, userID, r.ID); err != nil {
			return err
		}
	}
	for _, r := range removed {
		if err := s.rbac.RevokeProjectRole(ctx, q, projectID, userID, r.ID); err != nil {
			return err
		}
		if err := s.record(ctx, q, audit.RoleBindingRevoked, projectID, userID, r.ID); err != nil {
			return err
		}
	}
	return nil
}

// record records the action, role_binding.granted or role_binding.revoked,
// about the binding of the role to the user in the project, through q.
func (s *Service) record(ctx context.Context, q *queries.Queries, action audit.Action, projectID, userID, roleID string) error {
	return s.audit.Record(ctx, q, audit.Event{
		Action:     action,
		ProjectID:  projectID,
		TargetType: TargetType,
		TargetID:   userID,
		Details: audit.Details{
			"scope":      string(rbac.ScopeProject),
			"project_id": projectID,
			"user_id":    userID,
			"role_id":    roleID,
		},
	})
}

// projectRoles returns the roles with the IDs, read through q, sorted by
// name. The IDs that aren't a role's are rbac.ErrRoleNotFound, and those of
// platform roles rbac.ErrNotProjectRole, with details that name each, by its
// index in ids.
func (s *Service) projectRoles(ctx context.Context, q *queries.Queries, ids []string) ([]rbac.Role, error) {
	var roles []rbac.Role
	var unknown, mismatched []apperr.Detail
	for i, id := range ids {
		r, err := s.rbac.Role(ctx, q, id)
		switch {
		case errors.Is(err, rbac.ErrRoleNotFound):
			unknown = append(unknown, apperr.Detail{Location: roleAt(i), Message: "isn't a role"})
		case err != nil:
			return nil, err
		case r.Scope != rbac.ScopeProject:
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
		return nil, rbac.ErrNotProjectRole.WithDetails(mismatched...)
	}
	sortByName(roles)
	return roles, nil
}

// heldRoles returns the roles that the user holds in the project, read
// through q, sorted by name.
func (s *Service) heldRoles(ctx context.Context, q *queries.Queries, projectID, userID string) ([]rbac.Role, error) {
	ids, err := q.ListMemberRoleIDs(ctx, queries.ListMemberRoleIDsParams{ProjectID: projectID, UserID: userID})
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

// checkRoleIDs returns nil when ids holds 1 to MaxRoles IDs, each once.
// Otherwise the error is a validation error, whose details name each
// repetition by its index in ids.
func checkRoleIDs(ids []string) error {
	switch {
	case len(ids) == 0:
		return invalid("a member holds at least one role: remove the member instead", "body.role_ids", "is empty")
	case len(ids) > MaxRoles:
		return invalid("a member holds at most "+strconv.Itoa(MaxRoles)+" roles", "body.role_ids",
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

// isOwner reports whether r is the built-in owner role: role names are
// unique.
func isOwner(r rbac.Role) bool {
	return r.Name == rbac.OwnerRole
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
