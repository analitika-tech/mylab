package rbac

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/analitika-tech/mylab/internal/master/apperr"
	"github.com/analitika-tech/mylab/internal/master/ids"
	"github.com/analitika-tech/mylab/internal/master/store"
	"github.com/analitika-tech/mylab/internal/master/store/queries"
	"github.com/analitika-tech/mylab/internal/master/users"
)

// Kind is how a role came to be.
type Kind string

// The kinds of roles.
const (
	// Builtin roles, admin and owner, come with the master. They store no
	// permissions: theirs are computed from the catalog, so new
	// permissions apply to them without a migration. They can't change.
	Builtin Kind = "builtin"
	// Seeded roles are created once, at the first startup. Admins may edit
	// and delete them like custom roles.
	Seeded Kind = "seeded"
	// Custom roles are created by admins.
	Custom Kind = "custom"
)

// The names of the default roles (DESIGN §7.2).
const (
	// AdminRole is the built-in platform role that holds every platform
	// permission, and acts as owner in every project.
	AdminRole = "admin"
	// ProjectCreatorRole is the seeded platform role that creates
	// projects.
	ProjectCreatorRole = "project-creator"
	// OwnerRole is the built-in project role that holds every project
	// permission.
	OwnerRole = "owner"
	// MaintainerRole is the seeded project role that holds every project
	// permission but deleting the project and managing its members.
	MaintainerRole = "maintainer"
	// OperatorRole is the seeded project role of viewers who also run
	// playbooks, deploy, read logs and open container sessions.
	OperatorRole = "operator"
	// ViewerRole is the seeded project role that sees the project and its
	// resources without changing them.
	ViewerRole = "viewer"
)

// Role is a role: a set of permissions of one scope, which bindings grant.
type Role struct {
	ID          string
	Name        string
	Description string
	Scope       Scope
	Kind        Kind
	// Permissions are the permissions that the role holds, in catalog
	// order. A built-in role's are computed from the catalog.
	Permissions []Permission
	CreatedAt   time.Time
	// CreatedBy is the ID of the user who created the role, or "" for the
	// master, which creates the built-in and seeded roles.
	CreatedBy string
	UpdatedAt time.Time
	// UpdatedBy is the ID of the user who last changed the role, or "" for
	// the master.
	UpdatedBy string
}

// CodeRoleScopeMismatch is the code of the error for a role of the other
// scope than a binding's: a project role in a platform binding, or a
// platform role in a project binding. A 422.
const CodeRoleScopeMismatch = "role_scope_mismatch"

// The errors about roles and bindings.
var (
	// ErrRoleNotFound is a role that doesn't exist.
	ErrRoleNotFound = apperr.New(apperr.NotFound, "role_not_found", "the role doesn't exist")
	// ErrNotPlatformRole is a project role where a platform role is
	// needed, as in a platform binding.
	ErrNotPlatformRole = apperr.New(apperr.Validation, CodeRoleScopeMismatch, "the role isn't a platform role")
	// ErrNotProjectRole is a platform role where a project role is needed,
	// as in a project binding.
	ErrNotProjectRole = apperr.New(apperr.Validation, CodeRoleScopeMismatch, "the role isn't a project role")
	// ErrRoleAlreadyGranted is a binding that the user already holds.
	ErrRoleAlreadyGranted = apperr.New(apperr.Conflict, "role_already_granted", "the user already holds the role")
	// ErrRoleNotGranted is a binding that the user doesn't hold.
	ErrRoleNotGranted = apperr.New(apperr.NotFound, "role_not_granted", "the user doesn't hold the role")
)

// roleErrors translates the errors of the roles queries.
var roleErrors = store.ErrorMap{
	NotFound: ErrRoleNotFound,
	Unique:   map[string]*apperr.Error{"roles.name": ErrRoleNameTaken},
}

// bindingErrors translates the errors of the bindings queries.
var bindingErrors = store.ErrorMap{
	Unique: map[string]*apperr.Error{
		"platform_role_bindings.user_id, platform_role_bindings.role_id": ErrRoleAlreadyGranted,
		"project_role_bindings.project_id, project_role_bindings.user_id, " +
			"project_role_bindings.role_id": ErrRoleAlreadyGranted,
	},
}

// defaultRole is a built-in or seeded role, as seeding creates it.
type defaultRole struct {
	name        string
	description string
	scope       Scope
	kind        Kind
	// permissions are a seeded role's.
	permissions []Permission
}

// viewer is what the viewer role holds, which operator extends.
var viewer = []Permission{
	ProjectRead, MembersRead, SSHKeysRead, ServersRead, RegistriesRead, VariablesRead, PlaybooksRead,
	PlaybookRunsRead, WorkersRead, StacksRead, DeploymentsRead, MonitoringRead, NamespacesRead, ResourcesRead, AlertsRead,
	NotesRead, JobsRead,
}

// defaultRoles are the roles of DESIGN §7.2.
var defaultRoles = []defaultRole{
	{
		name:        AdminRole,
		description: "Administers the platform: every platform permission, and owner of every project.",
		scope:       ScopePlatform,
		kind:        Builtin,
	},
	{
		name:        ProjectCreatorRole,
		description: "Creates projects, and owns the projects they create.",
		scope:       ScopePlatform,
		kind:        Seeded,
		permissions: []Permission{ProjectsCreate},
	},
	{
		name:        OwnerRole,
		description: "Owns a project: every project permission.",
		scope:       ScopeProject,
		kind:        Builtin,
	},
	{
		name:        MaintainerRole,
		description: "Maintains a project: every project permission except deleting the project and managing its members.",
		scope:       ScopeProject,
		kind:        Seeded,
		permissions: except(InScope(ScopeProject), ProjectDelete, MembersManage),
	},
	{
		name:        OperatorRole,
		description: "Operates a project: what a viewer sees, plus running playbooks, deploying, reading logs and opening container sessions.",
		scope:       ScopeProject,
		kind:        Seeded,
		permissions: append(append([]Permission(nil), viewer...),
			LogsRead, PlaybookRunsExecute, PlaybookRunsCancel, DeploymentsCreate, DeploymentsCancel, ContainerSessionsCreate,
			NotesManage),
	},
	{
		name:        ViewerRole,
		description: "Sees a project and its resources, without changing them.",
		scope:       ScopeProject,
		kind:        Seeded,
		permissions: viewer,
	},
}

// except returns ps without the permissions of drop.
func except(ps []Permission, drop ...Permission) []Permission {
	var kept []Permission
	for _, p := range ps {
		if !slices.Contains(drop, p) {
			kept = append(kept, p)
		}
	}
	return kept
}

// builtinPermissions returns the permissions of a built-in role of the
// scope, computed from the catalog: every permission of the scope.
func builtinPermissions(scope Scope) []Permission {
	return InScope(scope)
}

// seededMarker is the instance metadata value that records when seeding
// created the seeded roles.
const seededMarker = "roles_seeded_at"

// Seed creates the default roles (DESIGN §7.2) at startup, after the
// migrations, and returns the names of those it created. It creates the
// built-in roles whenever they're missing. It creates the seeded roles only
// once, and records that it did, so that they're never created again: an
// admin's edits and deletions stick across restarts. It never gives a role
// a restricted permission, or one of another scope.
func (s *Service) Seed(ctx context.Context) ([]string, error) {
	var created []string
	err := s.db.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		created = nil
		_, err := q.GetInstanceMetadata(ctx, seededMarker)
		seeded := err == nil
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		now := store.TimeToDB(s.now())
		for _, d := range defaultRoles {
			if d.kind == Seeded && seeded {
				continue
			}
			row, err := q.GetRoleByName(ctx, d.name)
			if err == nil {
				if d.kind == Builtin && (Kind(row.Kind) != Builtin || Scope(row.Scope) != d.scope) {
					return fmt.Errorf("rbac: the role %s is a %s %s role, not the built-in %s role",
						d.name, row.Kind, row.Scope, d.scope)
				}
				continue
			}
			if !errors.Is(err, sql.ErrNoRows) {
				return err
			}
			if err := createDefault(ctx, q, d, now); err != nil {
				return err
			}
			created = append(created, d.name)
		}
		if !seeded {
			return q.CreateInstanceMetadata(ctx, queries.CreateInstanceMetadataParams{
				Name:  seededMarker,
				Value: strconv.FormatInt(now, 10),
			})
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("rbac: seed the default roles: %w", err)
	}
	if len(created) > 0 {
		s.Invalidate()
	}
	return created, nil
}

// createDefault creates the default role d, created by the master at now.
func createDefault(ctx context.Context, q *queries.Queries, d defaultRole, now int64) error {
	for _, p := range d.permissions {
		def, ok := Lookup(p)
		switch {
		case !ok:
			return fmt.Errorf("the %s role holds %s, which isn't in the catalog", d.name, p)
		case def.Restricted:
			return fmt.Errorf("the %s role holds %s, which is restricted to the built-in admin role", d.name, p)
		case def.Scope != d.scope:
			return fmt.Errorf("the %s role, of the %s scope, holds %s, of the %s scope", d.name, d.scope, p, def.Scope)
		}
	}
	row, err := q.CreateRole(ctx, queries.CreateRoleParams{
		ID:          ids.New(),
		Name:        d.name,
		Description: d.description,
		Scope:       string(d.scope),
		Kind:        string(d.kind),
		CreatedAt:   now,
		UpdatedAt:   now,
	})
	if err != nil {
		return err
	}
	return addPermissions(ctx, q, row.ID, d.permissions)
}

// Role returns the role with the ID, or ErrRoleNotFound, reading through q.
func (s *Service) Role(ctx context.Context, q *queries.Queries, id string) (Role, error) {
	row, err := q.GetRole(ctx, id)
	if err != nil {
		return Role{}, roleErrors.Translate(err)
	}
	return roleFromRow(ctx, q, row)
}

// RoleByName returns the role called name, or ErrRoleNotFound, reading
// through q.
func (s *Service) RoleByName(ctx context.Context, q *queries.Queries, name string) (Role, error) {
	row, err := q.GetRoleByName(ctx, name)
	if err != nil {
		return Role{}, roleErrors.Translate(err)
	}
	return roleFromRow(ctx, q, row)
}

// ActiveAdmins returns how many active users hold the built-in admin role,
// reading through q. Setup is open while there's none (DESIGN §6.3).
func (s *Service) ActiveAdmins(ctx context.Context, q *queries.Queries) (int, error) {
	n, err := q.CountActiveAdmins(ctx, AdminRole)
	return int(n), err
}

// roleFromRow returns the role that a row of the roles table stores, with
// its permissions, which it reads through q.
func roleFromRow(ctx context.Context, q *queries.Queries, row queries.Role) (Role, error) {
	names, err := q.ListRolePermissions(ctx, row.ID)
	if err != nil {
		return Role{}, err
	}
	return roleOf(row, names), nil
}

// roleOf returns the role that a row of the roles table stores, which
// stores the permissions with the names. Of those, it keeps the ones that
// the catalog has in the role's scope: a permission that a newer master
// removed from the catalog grants nothing. A built-in role holds the
// permissions that the catalog gives it, whatever the names.
func roleOf(row queries.Role, names []string) Role {
	r := Role{
		ID:          row.ID,
		Name:        row.Name,
		Description: row.Description,
		Scope:       Scope(row.Scope),
		Kind:        Kind(row.Kind),
		CreatedAt:   store.TimeFromDB(row.CreatedAt),
		CreatedBy:   deref(row.CreatedBy),
		UpdatedAt:   store.TimeFromDB(row.UpdatedAt),
		UpdatedBy:   deref(row.UpdatedBy),
	}
	if r.Kind == Builtin {
		r.Permissions = builtinPermissions(r.Scope)
		return r
	}
	perms := set{}
	for _, name := range names {
		if def, ok := Lookup(Permission(name)); ok && def.Scope == r.Scope {
			perms[def.Name] = struct{}{}
		}
	}
	r.Permissions = perms.sorted()
	return r
}

// GrantPlatformRole grants the user the platform role with the ID, in the
// caller's write transaction, whose queries are q. grantedBy is the ID of
// the user who grants it, or "" for the master, as for the bootstrap
// admin's admin. The errors are ErrRoleNotFound, ErrNotPlatformRole,
// ErrRoleAlreadyGranted, users.ErrNotFound and users.ErrRemoved.
//
// The caller invalidates the cached permissions (Invalidate) once the
// transaction commits.
func (s *Service) GrantPlatformRole(ctx context.Context, q *queries.Queries, userID, roleID, grantedBy string) error {
	// References to missing rows would fail as in_use (DESIGN §8), so
	// each is checked first.
	role, err := q.GetRole(ctx, roleID)
	if err != nil {
		return roleErrors.Translate(err)
	}
	if Scope(role.Scope) != ScopePlatform {
		return ErrNotPlatformRole
	}
	by, err := s.checkGrant(ctx, q, userID, grantedBy)
	if err != nil {
		return err
	}
	return bindingErrors.Translate(q.CreatePlatformRoleBinding(ctx, queries.CreatePlatformRoleBindingParams{
		UserID:    userID,
		RoleID:    roleID,
		GrantedBy: by,
		GrantedAt: store.TimeToDB(s.now()),
	}))
}

// GrantProjectRole grants the user the project role with the ID in the
// project, in the caller's write transaction, whose queries are q.
// grantedBy is the ID of the user who grants it, or "" for the master. The
// errors are ErrProjectNotFound, ErrRoleNotFound, ErrNotProjectRole,
// ErrRoleAlreadyGranted, users.ErrNotFound and users.ErrRemoved. Whether
// the caller may grant it is the caller's to check.
//
// The caller invalidates the cached permissions (Invalidate) once the
// transaction commits.
func (s *Service) GrantProjectRole(ctx context.Context, q *queries.Queries, projectID, userID, roleID, grantedBy string) error {
	// References to missing rows would fail as in_use (DESIGN §8), so
	// each is checked first.
	exists, err := q.ProjectExists(ctx, projectID)
	if err != nil {
		return err
	}
	if !exists {
		return ErrProjectNotFound
	}
	role, err := q.GetRole(ctx, roleID)
	if err != nil {
		return roleErrors.Translate(err)
	}
	if Scope(role.Scope) != ScopeProject {
		return ErrNotProjectRole
	}
	by, err := s.checkGrant(ctx, q, userID, grantedBy)
	if err != nil {
		return err
	}
	return bindingErrors.Translate(q.CreateProjectRoleBinding(ctx, queries.CreateProjectRoleBindingParams{
		ProjectID: projectID,
		UserID:    userID,
		RoleID:    roleID,
		GrantedBy: by,
		GrantedAt: store.TimeToDB(s.now()),
	}))
}

// checkGrant checks, through q, that the user with the ID may be granted a
// role: that they exist and aren't removed. It returns the binding's
// granted_by: nil for the master, when grantedBy is "", and otherwise
// grantedBy, once it has checked that that user exists.
func (s *Service) checkGrant(ctx context.Context, q *queries.Queries, userID, grantedBy string) (*string, error) {
	u, err := s.users.Get(ctx, q, userID)
	if err != nil {
		return nil, err
	}
	if u.Status == users.Removed {
		return nil, users.ErrRemoved
	}
	if grantedBy == "" {
		return nil, nil
	}
	if _, err := s.users.Get(ctx, q, grantedBy); err != nil {
		return nil, fmt.Errorf("rbac: the granting user %s: %w", grantedBy, err)
	}
	return &grantedBy, nil
}

// RevokePlatformRole revokes the platform role with the ID from the user, in
// the caller's write transaction, whose queries are q. When the user
// doesn't hold the role, the error is ErrRoleNotGranted.
//
// The caller invalidates the cached permissions (Invalidate) once the
// transaction commits.
func (s *Service) RevokePlatformRole(ctx context.Context, q *queries.Queries, userID, roleID string) error {
	n, err := q.DeletePlatformRoleBinding(ctx, queries.DeletePlatformRoleBindingParams{UserID: userID, RoleID: roleID})
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrRoleNotGranted
	}
	return nil
}

// RevokeProjectRole revokes the project role with the ID from the user in
// the project, in the caller's write transaction, whose queries are q. When
// the user doesn't hold the role there, the error is ErrRoleNotGranted.
// Whether the caller may revoke it is the caller's to check.
//
// The caller invalidates the cached permissions (Invalidate) once the
// transaction commits.
func (s *Service) RevokeProjectRole(ctx context.Context, q *queries.Queries, projectID, userID, roleID string) error {
	n, err := q.DeleteProjectRoleBinding(ctx, queries.DeleteProjectRoleBindingParams{
		ProjectID: projectID,
		UserID:    userID,
		RoleID:    roleID,
	})
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrRoleNotGranted
	}
	return nil
}

// deref returns *s, or "" when s is nil.
func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}
