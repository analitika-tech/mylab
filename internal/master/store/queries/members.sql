-- name: ListProjectMembers :many
-- ListProjectMembers returns up to row_limit of the users who hold a role
-- in the project, in the order of their IDs, from the one after after_id.
-- Each comes with the roles that they hold in the project, as a JSON array
-- of {"id", "name"} objects, read in the same statement, so that they're
-- consistent.
SELECT u.id,
       u.email,
       u.display_name,
       u.status,
       CAST((SELECT json_group_array(json_object('id', r.id, 'name', r.name))
             FROM project_role_bindings rb
             JOIN roles r ON r.id = rb.role_id
             WHERE rb.project_id = @project_id AND rb.user_id = u.id) AS TEXT) AS roles
FROM users u
WHERE u.id IN (SELECT b.user_id FROM project_role_bindings b WHERE b.project_id = @project_id)
  AND u.id > @after_id
ORDER BY u.id
LIMIT @row_limit;

-- name: ListMemberRoleIDs :many
-- ListMemberRoleIDs returns the IDs of the roles that the user holds in the
-- project, in no particular order.
SELECT role_id
FROM project_role_bindings
WHERE project_id = @project_id AND user_id = @user_id;

-- name: ListUserProjectBindings :many
-- ListUserProjectBindings returns the user's project role bindings: the
-- project and the role of each, in the order of their projects and roles.
-- unscoped: a user's bindings span every project in which they hold a role.
SELECT project_id, role_id
FROM project_role_bindings
WHERE user_id = @user_id
ORDER BY project_id, role_id;

-- name: ListLastOwnedProjects :many
-- ListLastOwnedProjects returns the projects of which the user is the last
-- owner, in the order of their IDs, with their names: those in which they
-- hold the role called owner_role, the built-in owner role, and no other
-- user who isn't removed does, as CountOtherProjectOwners counts them. Role
-- names are unique.
-- unscoped: a user may be the last owner of any project.
SELECT p.id, p.name
FROM projects p
JOIN project_role_bindings b ON b.project_id = p.id
JOIN roles r ON r.id = b.role_id
WHERE b.user_id = @user_id
  AND r.name = @owner_role
  AND NOT EXISTS (SELECT 1
                  FROM project_role_bindings o
                  JOIN roles orole ON orole.id = o.role_id
                  JOIN users ou ON ou.id = o.user_id
                  WHERE o.project_id = p.id
                    AND o.user_id <> @user_id
                    AND orole.name = @owner_role
                    AND ou.status <> 'removed')
ORDER BY p.id;

-- name: CountOtherProjectOwners :one
-- CountOtherProjectOwners returns how many users other than the one with
-- user_id, who aren't removed, hold the role called owner_role, the
-- built-in owner role, in the project. Role names are unique.
SELECT count(*)
FROM project_role_bindings b
JOIN roles r ON r.id = b.role_id
JOIN users u ON u.id = b.user_id
WHERE b.project_id = @project_id
  AND b.user_id <> @user_id
  AND r.name = @owner_role
  AND u.status <> 'removed';
