// Package rbacapi is the HTTP API of authorization (DESIGN §5, §7): the
// permission catalog, the roles, and the signed-in user's own permissions,
// which package rbac serves.
package rbacapi

import (
	"context"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/analitika-tech/mylab/internal/master/api"
	"github.com/analitika-tech/mylab/internal/master/rbac"
)

// The paths of the operations.
const (
	// PermissionsPath is the path of the permission catalog.
	PermissionsPath = api.BasePath + "/permissions"
	// MePermissionsPath is the path of the signed-in user's permissions.
	MePermissionsPath = api.BasePath + "/me/permissions"
	// RolesPath is the path of the roles.
	RolesPath = api.BasePath + "/roles"
	// RolePath is the path of a role.
	RolePath = RolesPath + "/{role_id}"
)

// Permission is a permission of the catalog as the API shows it.
type Permission struct {
	Name        rbac.Permission `json:"name" example:"servers.read" doc:"The permission's name."`
	Scope       rbac.Scope      `json:"scope" enum:"platform,project" doc:"Where the permission applies: the whole platform, or one project. A role holds permissions of its own scope only."`
	Description string          `json:"description" doc:"What the permission grants."`
	Sensitive   bool            `json:"sensitive" doc:"Whether the permission is root-equivalent or destructive. Its denials are recorded in the audit log."`
	Restricted  bool            `json:"restricted" doc:"Whether only the built-in admin role holds the permission. No other role may."`
}

// Role is a role as the API shows it.
type Role struct {
	ID          string            `json:"id" doc:"The role's ID."`
	Name        string            `json:"name" example:"deployer" doc:"The role's name, unique across both scopes."`
	Description string            `json:"description" doc:"What the role is for: empty for nothing."`
	Scope       rbac.Scope        `json:"scope" enum:"platform,project" doc:"Where the role is granted: to a user for the whole platform, or in one project. It never changes."`
	Kind        rbac.Kind         `json:"kind" enum:"builtin,seeded,custom" doc:"How the role came to be: builtin roles (admin and owner) come with the master and never change; seeded roles are created at the first startup, and admins may change them; custom roles are created by admins."`
	Permissions []rbac.Permission `json:"permissions" nullable:"false" doc:"The permissions that the role holds, in catalog order. A built-in role holds every permission of its scope."`
	CreatedAt   time.Time         `json:"created_at" doc:"When the role was created."`
	CreatedBy   *string           `json:"created_by" doc:"The ID of the user who created the role, or null for the master, which creates the built-in and seeded roles."`
	UpdatedAt   time.Time         `json:"updated_at" doc:"When the role last changed."`
	UpdatedBy   *string           `json:"updated_by" doc:"The ID of the user who last changed the role, or null for the master."`
}

// RoleOf returns r as the API shows it.
func RoleOf(r rbac.Role) Role {
	return Role{
		ID:          r.ID,
		Name:        r.Name,
		Description: r.Description,
		Scope:       r.Scope,
		Kind:        r.Kind,
		Permissions: nonNil(r.Permissions),
		CreatedAt:   r.CreatedAt.UTC(),
		CreatedBy:   optional(r.CreatedBy),
		UpdatedAt:   r.UpdatedAt.UTC(),
		UpdatedBy:   optional(r.UpdatedBy),
	}
}

// MyPermissions is what the signed-in user may do.
type MyPermissions struct {
	IsAdmin  bool                `json:"is_admin" doc:"Whether the user holds the built-in admin role, which holds every platform permission and acts as owner in every project."`
	Platform []rbac.Permission   `json:"platform" nullable:"false" doc:"The user's platform permissions, in catalog order."`
	Project  *ProjectPermissions `json:"project,omitempty" required:"false" doc:"What the user may do in the project of project_id, when the request names one."`
}

// ProjectPermissions is what the signed-in user may do in a project.
type ProjectPermissions struct {
	ProjectID   string            `json:"project_id" doc:"The project's ID."`
	Roles       []string          `json:"roles" nullable:"false" doc:"The names of the roles that the user holds in the project, sorted. An admin acts as owner without holding it, so holds none unless granted one."`
	Permissions []rbac.Permission `json:"permissions" nullable:"false" doc:"The user's permissions in the project, in catalog order: the union of their roles' there, and every project permission for an owner or an admin."`
}

// CreateRoleRequest is the body of POST /api/v1/roles.
type CreateRoleRequest struct {
	Name        string            `json:"name" pattern:"^[a-z][a-z0-9-]{1,62}$" example:"deployer" doc:"The role's name: 2 to 63 lower-case letters, digits and hyphens, starting with a letter, which no other role has, of either scope."`
	Description string            `json:"description,omitempty" required:"false" maxLength:"1000" doc:"What the role is for, up to 1,000 characters."`
	Scope       rbac.Scope        `json:"scope" enum:"platform,project" doc:"Where the role is granted, which never changes: platform or project."`
	Permissions []rbac.Permission `json:"permissions" nullable:"false" minItems:"1" uniqueItems:"true" example:"[\"project.read\",\"deployments.create\"]" doc:"The permissions that the role holds, from the catalog (GET /api/v1/permissions), each once. Each must be of the role's scope (422 permission_scope_mismatch) and not restricted (422 permission_restricted). A project role must hold project.read (422 project_read_required). A name that isn't in the catalog is a 422 unknown_permission."`
}

// ReplaceRoleRequest is the body of PUT /api/v1/roles/{role_id}.
type ReplaceRoleRequest struct {
	Name        string            `json:"name" pattern:"^[a-z][a-z0-9-]{1,62}$" example:"deployer" doc:"The role's name: 2 to 63 lower-case letters, digits and hyphens, starting with a letter, which no other role has, of either scope."`
	Description string            `json:"description,omitempty" required:"false" maxLength:"1000" doc:"What the role is for, up to 1,000 characters. Without it, the description is empty."`
	Scope       rbac.Scope        `json:"scope,omitempty" required:"false" enum:"platform,project" doc:"The role's scope, which never changes: when it's given, it must be the role's, or the request is a 422 scope_immutable."`
	Permissions []rbac.Permission `json:"permissions" nullable:"false" minItems:"1" uniqueItems:"true" example:"[\"project.read\",\"deployments.create\"]" doc:"The permissions that the role holds from now on, with the rules of creating a role."`
}

type listPermissionsOutput struct {
	Body api.Page[Permission]
}

type myPermissionsInput struct {
	ProjectID string `query:"project_id" doc:"A project's ID, to get the user's roles and permissions in it too. A project that the user doesn't see is a 404 project_not_found."`
}

type myPermissionsOutput struct {
	Body MyPermissions
}

type listRolesInput struct {
	api.ListParams
	Scope rbac.Scope `query:"scope" enum:"platform,project" doc:"Lists only the roles of the scope."`
}

type listRolesOutput struct {
	Body api.Page[Role]
}

type roleInput struct {
	RoleID string `path:"role_id" doc:"The role's ID."`
}

type createRoleInput struct {
	Body CreateRoleRequest
}

type replaceRoleInput struct {
	RoleID string `path:"role_id" doc:"The role's ID."`
	Body   ReplaceRoleRequest
}

type roleOutput struct {
	Body Role
}

// RegisterRBAC registers on a the operations of authorization, which s
// serves. s is nil when a serves no requests, as for the OpenAPI document.
func RegisterRBAC(a *api.API, s *rbac.Service) {
	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "list-permissions",
			Method:      http.MethodGet,
			Path:        PermissionsPath,
			Summary:     "List the permission catalog",
			Description: "Lists every permission of the catalog, from which roles are made, in the catalog's order. " +
				"The catalog is short, so it comes whole, in one page whose next_cursor is null.",
			Tags: []string{"Roles"},
		},
		Permission: api.Authenticated,
	}, func(ctx context.Context, _ *struct{}) (*listPermissionsOutput, error) {
		defs, err := s.ListPermissions(ctx)
		if err != nil {
			return nil, err
		}
		items := make([]Permission, len(defs))
		for i, d := range defs {
			items[i] = Permission{
				Name:        d.Name,
				Scope:       d.Scope,
				Description: d.Description,
				Sensitive:   d.Sensitive,
				Restricted:  d.Restricted,
			}
		}
		return &listPermissionsOutput{Body: api.Page[Permission]{Items: items}}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "get-my-permissions",
			Method:      http.MethodGet,
			Path:        MePermissionsPath,
			Summary:     "Get my permissions",
			Description: "Returns what the signed-in user may do: whether they're an admin, and their platform " +
				"permissions. With project_id, it adds their roles and permissions in that project, which must be " +
				"one that they see. Permission changes apply from the next request.",
			Tags:   []string{"Me"},
			Errors: []int{http.StatusNotFound},
		},
		Permission: api.Authenticated,
	}, func(ctx context.Context, in *myPermissionsInput) (*myPermissionsOutput, error) {
		p, err := s.CallerPermissions(ctx, in.ProjectID)
		if err != nil {
			return nil, err
		}
		out := MyPermissions{IsAdmin: p.Admin, Platform: nonNil(p.Platform)}
		if p.Project != nil {
			roles := p.Project.Roles
			if roles == nil {
				roles = []string{}
			}
			out.Project = &ProjectPermissions{
				ProjectID:   p.Project.ProjectID,
				Roles:       roles,
				Permissions: nonNil(p.Project.Permissions),
			}
		}
		return &myPermissionsOutput{Body: out}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "list-roles",
			Method:      http.MethodGet,
			Path:        RolesPath,
			Summary:     "List roles",
			Description: "Lists the roles, of both scopes or of one, in the order of their IDs.",
			Tags:        []string{"Roles"},
		},
		Permission: api.Authenticated,
	}, func(ctx context.Context, in *listRolesInput) (*listRolesOutput, error) {
		after, err := in.After()
		if err != nil {
			return nil, err
		}
		list, err := s.ListRoles(ctx, in.Scope, after, in.Limit+1)
		if err != nil {
			return nil, err
		}
		items := make([]Role, len(list))
		for i, r := range list {
			items[i] = RoleOf(r)
		}
		return &listRolesOutput{Body: api.NewPage(items, in.Limit, func(r Role) string { return r.ID })}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "get-role",
			Method:      http.MethodGet,
			Path:        RolePath,
			Summary:     "Get a role",
			Description: "Returns the role.",
			Tags:        []string{"Roles"},
			Errors:      []int{http.StatusNotFound},
		},
		Permission: api.Authenticated,
	}, func(ctx context.Context, in *roleInput) (*roleOutput, error) {
		r, err := s.GetRole(ctx, in.RoleID)
		if err != nil {
			return nil, err
		}
		return &roleOutput{Body: RoleOf(r)}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "create-role",
			Method:      http.MethodPost,
			Path:        RolesPath,
			Summary:     "Create a role",
			Description: "Creates a custom role from permissions of the catalog. A name that another role has is a " +
				"409 role_name_taken. Only admins may: roles.manage is restricted to the built-in admin role, so that " +
				"roles can't be used to escalate.",
			Tags:          []string{"Roles"},
			DefaultStatus: http.StatusCreated,
			Errors:        []int{http.StatusConflict},
		},
		Permission: string(rbac.RolesManage),
	}, func(ctx context.Context, in *createRoleInput) (*roleOutput, error) {
		r, err := s.CreateRole(ctx, rbac.RoleSpec{
			Name:        in.Body.Name,
			Description: in.Body.Description,
			Scope:       in.Body.Scope,
			Permissions: in.Body.Permissions,
		})
		if err != nil {
			return nil, err
		}
		return &roleOutput{Body: RoleOf(r)}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "replace-role",
			Method:      http.MethodPut,
			Path:        RolePath,
			Summary:     "Replace a role",
			Description: "Replaces the role's name, description and permissions, with the rules of creating a role. " +
				"The scope never changes. The built-in roles, admin and owner, are a 409 role_immutable. The users " +
				"who hold the role have its new permissions from their next request.",
			Tags:   []string{"Roles"},
			Errors: []int{http.StatusNotFound, http.StatusConflict},
		},
		Permission: string(rbac.RolesManage),
	}, func(ctx context.Context, in *replaceRoleInput) (*roleOutput, error) {
		r, err := s.ReplaceRole(ctx, in.RoleID, rbac.RoleSpec{
			Name:        in.Body.Name,
			Description: in.Body.Description,
			Scope:       in.Body.Scope,
			Permissions: in.Body.Permissions,
		})
		if err != nil {
			return nil, err
		}
		return &roleOutput{Body: RoleOf(r)}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "delete-role",
			Method:      http.MethodDelete,
			Path:        RolePath,
			Summary:     "Delete a role",
			Description: "Deletes the role. The built-in roles, admin and owner, are a 409 role_immutable. A role " +
				"that a user holds, or that a pending invite gives, is a 409 role_in_use, whose errors give the " +
				"numbers of platform_bindings and project_bindings that grant it, and of pending_invites that give " +
				"it: revoke them first.",
			Tags:   []string{"Roles"},
			Errors: []int{http.StatusNotFound, http.StatusConflict},
		},
		Permission: string(rbac.RolesManage),
	}, func(ctx context.Context, in *roleInput) (*struct{}, error) {
		if err := s.DeleteRole(ctx, in.RoleID); err != nil {
			return nil, err
		}
		return &struct{}{}, nil
	})
}

// nonNil returns ps, or an empty list when it's nil, so that the API shows
// [] rather than null.
func nonNil(ps []rbac.Permission) []rbac.Permission {
	if ps == nil {
		return []rbac.Permission{}
	}
	return ps
}

// optional returns a pointer to s, or nil when it's "".
func optional(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}
