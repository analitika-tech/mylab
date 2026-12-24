package rbac

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/analitika-tech/mylab/internal/master/apperr"
	"github.com/analitika-tech/mylab/internal/master/audit"
	"github.com/analitika-tech/mylab/internal/master/ids"
	"github.com/analitika-tech/mylab/internal/master/request"
	"github.com/analitika-tech/mylab/internal/master/store"
	"github.com/analitika-tech/mylab/internal/master/store/queries"
)

// RoleTargetType is the target type of the audit events about roles.
const RoleTargetType = "role"

// RoleNamePattern is the form of a role's name: 2 to 63 lower-case letters,
// digits and hyphens, starting with a letter.
const RoleNamePattern = `^[a-z][a-z0-9-]{1,62}$`

// MaxRoleDescriptionLength is the length of the longest description of a
// role, in Unicode code points.
const MaxRoleDescriptionLength = 1000

var roleName = regexp.MustCompile(RoleNamePattern)

// The codes of the validation errors about the permissions of a role that's
// created or replaced: 422s, whose details name each permission at fault.
const (
	// CodeUnknownPermission is a permission that isn't in the catalog.
	CodeUnknownPermission = "unknown_permission"
	// CodePermissionScopeMismatch is a permission of the other scope than
	// the role's.
	CodePermissionScopeMismatch = "permission_scope_mismatch"
	// CodePermissionRestricted is a restricted permission, which only the
	// built-in admin role holds.
	CodePermissionRestricted = "permission_restricted"
	// CodeProjectReadRequired is a project role without project.read,
	// which every project role holds.
	CodeProjectReadRequired = "project_read_required"
)

// CodeRoleInUse is the code of the error for the deletion of a role that
// bindings grant, or pending invites give: a 409, whose details count them,
// as platform_bindings, project_bindings and pending_invites.
const CodeRoleInUse = "role_in_use"

// The errors about changes to roles.
var (
	// ErrRoleNameTaken is a name that another role has, of either scope.
	ErrRoleNameTaken = apperr.New(apperr.Conflict, "role_name_taken", "a role with this name already exists").
				WithDetails(apperr.Detail{Location: "body.name", Message: "is taken"})
	// ErrRoleImmutable is a change to a built-in role, or its deletion.
	ErrRoleImmutable = apperr.New(apperr.Conflict, "role_immutable", "a built-in role can't be changed or deleted")
	// ErrScopeImmutable is a change to a role's scope, which is set when
	// the role is created.
	ErrScopeImmutable = apperr.New(apperr.Validation, "scope_immutable", "a role's scope can't change").
				WithDetails(apperr.Detail{Location: "body.scope", Message: "can't change"})
)

// RoleSpec is what a role is made of, as CreateRole and ReplaceRole take
// it.
type RoleSpec struct {
	// Name matches RoleNamePattern. No other role, of either scope, has
	// it.
	Name string
	// Description says what the role is for, in up to
	// MaxRoleDescriptionLength characters, or is "".
	Description string
	// Scope is the role's scope. ReplaceRole takes "" for the role's own,
	// which never changes.
	Scope Scope
	// Permissions are those that the role holds: at least one, each once.
	// Each is in the catalog, of the role's scope, and not restricted. A
	// project role holds project.read.
	Permissions []Permission
}

// Permissions is what a user may do, as they see it: whether they hold the
// built-in admin role, their platform permissions, and what they may do in
// a project.
type Permissions struct {
	Admin bool
	// Platform are the user's platform permissions, in catalog order:
	// every one for an admin.
	Platform []Permission
	// Project is set when the user asked about a project.
	Project *ProjectPermissions
}

// ProjectPermissions is what a user may do in a project.
type ProjectPermissions struct {
	ProjectID string
	// Roles are the names of the roles that the user holds in the
	// project, sorted. An admin acts as owner without holding it.
	Roles []string
	// Permissions are the user's permissions in the project, in catalog
	// order: every project permission for an admin, and for an owner.
	Permissions []Permission
}

// ListPermissions returns the permission catalog, in its order. Every
// signed-in user may read it.
func (s *Service) ListPermissions(ctx context.Context) ([]Definition, error) {
	if _, err := s.resolveCaller(ctx); err != nil {
		return nil, err
	}
	return Catalog(), nil
}

// CallerPermissions returns what the caller may do, from the cache that the
// checks use: whether they hold admin, and their platform permissions. When
// projectID isn't "", it adds their roles and permissions in that project,
// which must be one that they see: otherwise the error is
// ErrProjectNotFound. Every signed-in user may read theirs.
func (s *Service) CallerPermissions(ctx context.Context, projectID string) (Permissions, error) {
	e, err := s.resolveCaller(ctx)
	if err != nil {
		return Permissions{}, err
	}
	p := Permissions{Admin: e.Admin, Platform: e.Platform()}
	if projectID == "" {
		return p, nil
	}
	if err := s.checkSees(ctx, e, projectID); err != nil {
		return Permissions{}, err
	}
	p.Project = &ProjectPermissions{
		ProjectID:   projectID,
		Roles:       e.ProjectRoles(projectID),
		Permissions: e.Project(projectID),
	}
	return p, nil
}

// ListRoles returns up to limit roles, of the scope unless it's "", in the
// order of their IDs, from the one after the ID after, or from the first
// when it's "". Every signed-in user may read them, as they may read the
// catalog: only who grants roles is restricted.
func (s *Service) ListRoles(ctx context.Context, scope Scope, after string, limit int) ([]Role, error) {
	if _, err := s.resolveCaller(ctx); err != nil {
		return nil, err
	}
	var scopeArg any
	if scope != "" {
		if err := checkRoleScope(scope, "query.scope"); err != nil {
			return nil, err
		}
		scopeArg = string(scope)
	}
	rows, err := s.db.Read().ListRolesWithPermissions(ctx, queries.ListRolesWithPermissionsParams{
		AfterID:  after,
		Scope:    scopeArg,
		RowLimit: int64(limit),
	})
	if err != nil {
		return nil, fmt.Errorf("rbac: list the roles: %w", err)
	}
	roles := make([]Role, len(rows))
	for i, row := range rows {
		if roles[i], err = roleWith(row.Role, row.Permissions); err != nil {
			return nil, err
		}
	}
	return roles, nil
}

// GetRole returns the role with the ID, or ErrRoleNotFound. Every signed-in
// user may read it.
func (s *Service) GetRole(ctx context.Context, id string) (Role, error) {
	if _, err := s.resolveCaller(ctx); err != nil {
		return Role{}, err
	}
	row, err := s.db.Read().GetRoleWithPermissions(ctx, id)
	if err != nil {
		return Role{}, fmt.Errorf("rbac: get the role %s: %w", id, roleErrors.Translate(err))
	}
	return roleWith(row.Role, row.Permissions)
}

// CreateRole creates a custom role, and returns it. The caller needs
// roles.manage, which only admins hold, as it's restricted. The spec must
// be valid (RoleSpec): a name that another role has is ErrRoleNameTaken.
// In one transaction, it stores the role, with its permissions, and records
// role.created.
func (s *Service) CreateRole(ctx context.Context, spec RoleSpec) (Role, error) {
	if err := s.CheckPlatform(ctx, RolesManage); err != nil {
		return Role{}, err
	}
	if err := checkSpec(spec, checkRoleScope(spec.Scope, "body.scope")); err != nil {
		return Role{}, err
	}
	perms, err := checkRules(spec.Scope, spec.Permissions)
	if err != nil {
		return Role{}, err
	}
	creator := request.FromContext(ctx).Principal.ID
	now := store.TimeToDB(s.now())
	var role Role
	err = s.db.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		row, err := q.CreateRole(ctx, queries.CreateRoleParams{
			ID:          ids.New(),
			Name:        spec.Name,
			Description: spec.Description,
			Scope:       string(spec.Scope),
			Kind:        string(Custom),
			CreatedAt:   now,
			CreatedBy:   &creator,
			UpdatedAt:   now,
			UpdatedBy:   &creator,
		})
		if err != nil {
			return roleErrors.Translate(err)
		}
		if err := addPermissions(ctx, q, row.ID, perms); err != nil {
			return err
		}
		if role, err = roleFromRow(ctx, q, row); err != nil {
			return err
		}
		return s.audit.Record(ctx, q, audit.Event{
			Action:     audit.RoleCreated,
			TargetType: RoleTargetType,
			TargetID:   row.ID,
			Details:    audit.Details{"name": row.Name, "scope": row.Scope, "permissions": perms},
		})
	})
	if err != nil {
		return Role{}, fmt.Errorf("rbac: create a role: %w", err)
	}
	s.Invalidate()
	return role, nil
}

// ReplaceRole replaces the name, the description and the permissions of the
// role with the ID, and returns the role. The caller needs roles.manage. A
// built-in role can't change: the error is ErrRoleImmutable. Neither can a
// role's scope: spec.Scope is "" or the role's own, or the error is
// ErrScopeImmutable. The rest of the spec must be valid (RoleSpec).
//
// A replacement that changes nothing writes nothing. Another, in one
// transaction, stores the role and records role.updated, with the fields
// that changed and the permissions added and removed. The users who hold
// the role have its new permissions from their next request.
func (s *Service) ReplaceRole(ctx context.Context, id string, spec RoleSpec) (Role, error) {
	if err := s.CheckPlatform(ctx, RolesManage); err != nil {
		return Role{}, err
	}
	if err := checkSpec(spec, nil); err != nil {
		return Role{}, err
	}
	updater := request.FromContext(ctx).Principal.ID
	var role Role
	err := s.db.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		row, err := q.GetRoleWithPermissions(ctx, id)
		if err != nil {
			return roleErrors.Translate(err)
		}
		if Kind(row.Role.Kind) == Builtin {
			return ErrRoleImmutable
		}
		scope := Scope(row.Role.Scope)
		if spec.Scope != "" && spec.Scope != scope {
			return ErrScopeImmutable
		}
		perms, err := checkRules(scope, spec.Permissions)
		if err != nil {
			return err
		}
		if role, err = roleWith(row.Role, row.Permissions); err != nil {
			return err
		}
		added, removed := missing(perms, role.Permissions), missing(role.Permissions, perms)
		var fields []string
		if spec.Name != role.Name {
			fields = append(fields, "name")
		}
		if spec.Description != role.Description {
			fields = append(fields, "description")
		}
		if len(added) > 0 || len(removed) > 0 {
			fields = append(fields, "permissions")
		}
		if len(fields) == 0 {
			return nil
		}
		updated, err := q.UpdateRole(ctx, queries.UpdateRoleParams{
			ID:          id,
			Name:        spec.Name,
			Description: spec.Description,
			UpdatedAt:   store.TimeToDB(s.now()),
			UpdatedBy:   &updater,
		})
		if err != nil {
			return roleErrors.Translate(err)
		}
		if len(added) > 0 || len(removed) > 0 {
			// The permissions are replaced whole, which also drops those
			// that a newer master removed from the catalog.
			if err := q.ClearRolePermissions(ctx, id); err != nil {
				return err
			}
			if err := addPermissions(ctx, q, id, perms); err != nil {
				return err
			}
		}
		if role, err = roleFromRow(ctx, q, updated); err != nil {
			return err
		}
		return s.audit.Record(ctx, q, audit.Event{
			Action:     audit.RoleUpdated,
			TargetType: RoleTargetType,
			TargetID:   id,
			Details:    audit.Details{"name": updated.Name, "fields": fields, "added": added, "removed": removed},
		})
	})
	if err != nil {
		return Role{}, fmt.Errorf("rbac: replace the role %s: %w", id, err)
	}
	s.Invalidate()
	return role, nil
}

// DeleteRole deletes the role with the ID, with its permissions. The caller
// needs roles.manage. A built-in role can't be deleted: the error is
// ErrRoleImmutable. Neither can a role while a binding grants it, or a
// pending invite that isn't past its expiry gives it: the error is a
// role_in_use conflict, whose details count them. In one transaction, it
// deletes the role and records role.deleted.
func (s *Service) DeleteRole(ctx context.Context, id string) error {
	if err := s.CheckPlatform(ctx, RolesManage); err != nil {
		return err
	}
	err := s.db.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		row, err := q.GetRole(ctx, id)
		if err != nil {
			return roleErrors.Translate(err)
		}
		if Kind(row.Kind) == Builtin {
			return ErrRoleImmutable
		}
		// A pending invite past its expiry counts as expired (DESIGN §6.3),
		// before the expiry job deletes its grants: its grant of the role
		// goes now. The foreign keys of the bindings and of the other grants
		// would refuse the deletion as in_use (DESIGN §8): they're counted
		// first, to tell how many there are.
		expired := queries.DeleteExpiredInviteGrantsParams{RoleID: id, Now: store.TimeToDB(s.now())}
		if err := q.DeleteExpiredInviteGrants(ctx, expired); err != nil {
			return err
		}
		n, err := q.CountRoleBindings(ctx, id)
		if err != nil {
			return err
		}
		if n.PlatformBindings > 0 || n.ProjectBindings > 0 || n.PendingInvites > 0 {
			return roleInUse(n)
		}
		if _, err := q.DeleteRole(ctx, id); err != nil {
			return roleErrors.Translate(err)
		}
		return s.audit.Record(ctx, q, audit.Event{
			Action:     audit.RoleDeleted,
			TargetType: RoleTargetType,
			TargetID:   id,
			Details:    audit.Details{"name": row.Name},
		})
	})
	if err != nil {
		return fmt.Errorf("rbac: delete the role %s: %w", id, err)
	}
	s.Invalidate()
	return nil
}

// roleInUse returns the role_in_use error of a role that n counts the
// platform bindings, project bindings and pending invites of.
func roleInUse(n queries.CountRoleBindingsRow) error {
	return apperr.New(apperr.Conflict, CodeRoleInUse, fmt.Sprintf(
		"the role is granted by %d platform bindings and %d project bindings, and given by %d pending invites: "+
			"revoke them first", n.PlatformBindings, n.ProjectBindings, n.PendingInvites)).
		WithDetails(
			apperr.Detail{Location: "platform_bindings", Message: strconv.FormatInt(n.PlatformBindings, 10)},
			apperr.Detail{Location: "project_bindings", Message: strconv.FormatInt(n.ProjectBindings, 10)},
			apperr.Detail{Location: "pending_invites", Message: strconv.FormatInt(n.PendingInvites, 10)},
		)
}

// checkSpec checks what doesn't depend on the role's scope in a spec: the
// name, the description, and that the permissions are a list of at least
// one, each once. scopeErr is the error about the spec's scope, if any. The
// errors are joined (apperr.JoinValidation), so that the caller learns
// about every field at fault at once. The rules of the catalog come next
// (checkRules).
func checkSpec(spec RoleSpec, scopeErr error) error {
	return apperr.JoinValidation(
		checkRoleName(spec.Name),
		checkRoleDescription(spec.Description),
		scopeErr,
		checkPermissionList(spec.Permissions),
	)
}

// checkRoleName returns nil when name is a valid name for a role, and
// otherwise a validation error about body.name.
func checkRoleName(name string) error {
	if roleName.MatchString(name) {
		return nil
	}
	return invalid("the name is invalid", "body.name",
		"must be 2 to 63 lower-case letters, digits and hyphens, starting with a letter")
}

// checkRoleDescription returns nil when s is a valid description for a
// role: up to MaxRoleDescriptionLength Unicode code points, in UTF-8,
// without control characters but tabs and line breaks. Otherwise the
// error is a validation error about body.description.
func checkRoleDescription(s string) error {
	var problem string
	switch {
	case !utf8.ValidString(s):
		problem = "must be valid UTF-8"
	case utf8.RuneCountInString(s) > MaxRoleDescriptionLength:
		problem = fmt.Sprintf("is longer than %d characters", MaxRoleDescriptionLength)
	case strings.ContainsFunc(s, func(r rune) bool { return unicode.IsControl(r) && !strings.ContainsRune("\t\n\r", r) }):
		problem = "has a control character other than a tab or a line break"
	default:
		return nil
	}
	return invalid("the description is invalid", "body.description", problem)
}

// checkRoleScope returns nil when scope is a scope, and otherwise a validation
// error about the field at location.
func checkRoleScope(scope Scope, location string) error {
	if scope == ScopePlatform || scope == ScopeProject {
		return nil
	}
	return invalid("the scope is invalid", location, "must be platform or project")
}

// checkPermissionList returns nil when ps holds at least one permission,
// and each once. Otherwise the error is a validation error, whose details
// name each repetition by its index in ps.
func checkPermissionList(ps []Permission) error {
	if len(ps) == 0 {
		return invalid("the role holds no permission", "body.permissions", "is empty")
	}
	var repeated []apperr.Detail
	for i, p := range ps {
		if slices.Contains(ps[:i], p) {
			repeated = append(repeated, apperr.Detail{Location: permissionAt(i), Message: string(p) + " is already in the list"})
		}
	}
	if len(repeated) > 0 {
		return apperr.New(apperr.Validation, "validation_failed", "a permission is repeated").WithDetails(repeated...)
	}
	return nil
}

// checkRules checks that ps, the permissions of a role of the scope, follow
// the rules of the catalog, in this order: each is in the catalog
// (unknown_permission), of the scope (permission_scope_mismatch), and not
// restricted (permission_restricted); and a project role holds
// project.read (project_read_required). The error is the first broken
// rule's, a validation error with the rule's code, whose details name each
// permission that breaks it, by its index in ps. Otherwise checkRules
// returns ps in catalog order.
func checkRules(scope Scope, ps []Permission) ([]Permission, error) {
	var unknown, mismatched, restricted []apperr.Detail
	held := set{}
	for i, p := range ps {
		def, ok := Lookup(p)
		switch {
		case !ok:
			unknown = append(unknown, apperr.Detail{Location: permissionAt(i), Message: string(p) + " isn't in the catalog"})
		case def.Scope != scope:
			mismatched = append(mismatched, apperr.Detail{Location: permissionAt(i),
				Message: fmt.Sprintf("%s is a %s permission, and the role a %s role", p, def.Scope, scope)})
		case def.Restricted:
			restricted = append(restricted, apperr.Detail{Location: permissionAt(i),
				Message: string(p) + " belongs to the built-in admin role only"})
		}
		held[p] = struct{}{}
	}
	switch {
	case len(unknown) > 0:
		return nil, apperr.New(apperr.Validation, CodeUnknownPermission, "a permission isn't in the catalog").
			WithDetails(unknown...)
	case len(mismatched) > 0:
		return nil, apperr.New(apperr.Validation, CodePermissionScopeMismatch, "a permission isn't of the role's scope").
			WithDetails(mismatched...)
	case len(restricted) > 0:
		return nil, apperr.New(apperr.Validation, CodePermissionRestricted,
			"a permission is restricted to the built-in admin role").WithDetails(restricted...)
	case scope == ScopeProject && !held.has(ProjectRead):
		return nil, apperr.New(apperr.Validation, CodeProjectReadRequired, "a project role must hold project.read").
			WithDetails(apperr.Detail{Location: "body.permissions", Message: "lacks project.read"})
	}
	return held.sorted(), nil
}

// permissionAt returns the location of the permission at index i of a
// request's list.
func permissionAt(i int) string {
	return "body.permissions[" + strconv.Itoa(i) + "]"
}

// invalid returns the validation_failed error with the message, about the
// field at location.
func invalid(message, location, problem string) error {
	return apperr.New(apperr.Validation, "validation_failed", message).
		WithDetails(apperr.Detail{Location: location, Message: problem})
}

// roleWith returns the role that a row of the roles table stores, whose
// stored permissions are stored, a JSON array of their names.
func roleWith(row queries.Role, stored string) (Role, error) {
	var names []string
	if err := json.Unmarshal([]byte(stored), &names); err != nil {
		return Role{}, fmt.Errorf("rbac: the permissions of the role %s: %w", row.ID, err)
	}
	return roleOf(row, names), nil
}

// addPermissions adds the permissions to the role with the ID, through q.
func addPermissions(ctx context.Context, q *queries.Queries, roleID string, ps []Permission) error {
	for _, p := range ps {
		err := q.AddRolePermission(ctx, queries.AddRolePermissionParams{RoleID: roleID, Permission: string(p)})
		if err != nil {
			return err
		}
	}
	return nil
}

// missing returns the permissions of ps that aren't in of, in the order of
// ps. It never returns nil, so that the audit details show an empty list.
func missing(ps, of []Permission) []Permission {
	out := []Permission{}
	for _, p := range ps {
		if !slices.Contains(of, p) {
			out = append(out, p)
		}
	}
	return out
}
