-- name: CreateRole :one
-- CreateRole stores a new role, and returns it.
INSERT INTO roles (id, name, description, scope, kind, created_at, created_by, updated_at, updated_by)
VALUES (@id, @name, @description, @scope, @kind, @created_at, @created_by, @updated_at, @updated_by)
RETURNING *;

-- name: GetRole :one
-- GetRole returns the role with the ID.
SELECT *
FROM roles
WHERE id = @id;

-- name: GetRoleByName :one
-- GetRoleByName returns the role called name.
SELECT *
FROM roles
WHERE name = @name;

-- name: ListRoles :many
-- ListRoles returns every role, ordered by name.
SELECT *
FROM roles
ORDER BY name;

-- name: ListRolesWithPermissions :many
-- ListRolesWithPermissions returns up to row_limit roles, of the scope
-- unless it's NULL, in the order of their IDs, from the one after after_id.
-- Each comes with the names of the permissions that it stores, as a JSON
-- array, read in the same statement, so that they're consistent.
SELECT sqlc.embed(r),
       CAST((SELECT json_group_array(p.permission)
             FROM role_permissions p
             WHERE p.role_id = r.id) AS TEXT) AS permissions
FROM roles r
WHERE r.id > @after_id
  AND (sqlc.narg('scope') IS NULL OR r.scope = sqlc.narg('scope'))
ORDER BY r.id
LIMIT @row_limit;

-- name: GetRoleWithPermissions :one
-- GetRoleWithPermissions returns the role with the ID, with the names of
-- the permissions that it stores, as a JSON array, read in the same
-- statement, so that they're consistent.
SELECT sqlc.embed(r),
       CAST((SELECT json_group_array(p.permission)
             FROM role_permissions p
             WHERE p.role_id = r.id) AS TEXT) AS permissions
FROM roles r
WHERE r.id = @id;

-- name: UpdateRole :one
-- UpdateRole sets the role's name and description, and who changed the
-- role when, and returns the role.
UPDATE roles
SET name = @name,
    description = @description,
    updated_at = @updated_at,
    updated_by = @updated_by
WHERE id = @id
RETURNING *;

-- name: CountRoleBindings :one
-- CountRoleBindings returns how many platform bindings, and how many
-- project bindings, grant the role, and how many pending invites give it:
-- only those have grants.
-- unscoped: a role's bindings and invites are counted in every project.
SELECT (SELECT count(*) FROM platform_role_bindings pb WHERE pb.role_id = @role_id) AS platform_bindings,
       (SELECT count(*) FROM project_role_bindings b WHERE b.role_id = @role_id) AS project_bindings,
       (SELECT count(DISTINCT g.invite_id) FROM invite_grants g WHERE g.role_id = @role_id) AS pending_invites;

-- name: DeleteExpiredInviteGrants :exec
-- DeleteExpiredInviteGrants deletes the role's grants of the invites that
-- expire at or before now. Only pending invites have grants, and those
-- count as expired already: their grants mustn't keep the role from being
-- deleted until the expiry job deletes them.
-- unscoped: a role's invites span projects.
DELETE FROM invite_grants
WHERE role_id = @role_id
  AND invite_id IN (SELECT id FROM invites WHERE expires_at <= @now);

-- name: DeleteRole :execrows
-- DeleteRole deletes the role with the ID, and its permissions. It fails
-- while a binding references the role.
DELETE FROM roles
WHERE id = @id;

-- name: AddRolePermission :exec
-- AddRolePermission adds the permission, a name of the catalog, to the role.
INSERT INTO role_permissions (role_id, permission)
VALUES (@role_id, @permission);

-- name: RemoveRolePermission :execrows
-- RemoveRolePermission removes the permission from the role.
DELETE FROM role_permissions
WHERE role_id = @role_id AND permission = @permission;

-- name: ClearRolePermissions :exec
-- ClearRolePermissions removes every permission from the role.
DELETE FROM role_permissions
WHERE role_id = @role_id;

-- name: ListRolePermissions :many
-- ListRolePermissions returns the names of the permissions that the role
-- stores, ordered by name.
SELECT permission
FROM role_permissions
WHERE role_id = @role_id
ORDER BY permission;

-- name: CreatePlatformRoleBinding :exec
-- CreatePlatformRoleBinding grants the user the platform role.
INSERT INTO platform_role_bindings (user_id, role_id, granted_by, granted_at)
VALUES (@user_id, @role_id, @granted_by, @granted_at);

-- name: DeletePlatformRoleBinding :execrows
-- DeletePlatformRoleBinding revokes the platform role from the user.
DELETE FROM platform_role_bindings
WHERE user_id = @user_id AND role_id = @role_id;

-- name: ListUserPlatformRoleIDs :many
-- ListUserPlatformRoleIDs returns the IDs of the platform roles that the
-- user holds, in no particular order.
SELECT role_id
FROM platform_role_bindings
WHERE user_id = @user_id;

-- name: ListUserGrants :many
-- ListUserGrants returns, in one statement so that they're consistent, the
-- user's status and what their platform and project roles grant: a row for
-- each permission that each role stores, with the role's name and kind and,
-- for a project role, the project's ID; and a row with a NULL permission
-- for a role that stores none, as the built-in roles don't. A user without
-- platform roles has a row whose project and role are NULL too, and a user
-- who doesn't exist no row.
-- unscoped: a user's effective permissions cover every project in which
-- they hold a role.
SELECT u.status,
       CAST(NULL AS TEXT) AS project_id,
       r.name AS role_name,
       r.kind AS role_kind,
       p.permission
FROM users u
LEFT JOIN platform_role_bindings b ON b.user_id = u.id
LEFT JOIN roles r ON r.id = b.role_id
LEFT JOIN role_permissions p ON p.role_id = r.id
WHERE u.id = @user_id
UNION ALL
SELECT u.status,
       b.project_id,
       r.name,
       r.kind,
       p.permission
FROM users u
JOIN project_role_bindings b ON b.user_id = u.id
JOIN roles r ON r.id = b.role_id
LEFT JOIN role_permissions p ON p.role_id = r.id
WHERE u.id = @user_id;

-- name: CountActiveAdmins :one
-- CountActiveAdmins returns how many active users hold the built-in role
-- called admin_role: the admin role.
SELECT count(*)
FROM platform_role_bindings b
JOIN roles r ON r.id = b.role_id
JOIN users u ON u.id = b.user_id
WHERE r.name = @admin_role AND r.kind = 'builtin' AND u.status = 'active';
