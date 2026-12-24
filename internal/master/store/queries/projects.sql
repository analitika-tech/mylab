-- name: CreateProject :one
-- CreateProject stores a new project, and returns it.
INSERT INTO projects (id, name, description, cluster_type, cluster_source, created_at, created_by, updated_at, updated_by)
VALUES (@id, @name, @description, @cluster_type, @cluster_source, @created_at, @created_by, @updated_at, @updated_by)
RETURNING *;

-- name: GetProject :one
-- GetProject returns the project with the ID.
SELECT *
FROM projects
WHERE id = @id;

-- name: ProjectExists :one
-- ProjectExists returns whether the project with the ID exists.
SELECT EXISTS (SELECT 1 FROM projects WHERE id = @id);

-- name: ListProjects :many
-- ListProjects returns up to row_limit projects, in the order of their IDs,
-- from the one after after_id.
SELECT *
FROM projects
WHERE id > @after_id
ORDER BY id
LIMIT @row_limit;

-- name: ListUserProjects :many
-- ListUserProjects returns up to row_limit of the projects in which the
-- user holds a role, in the order of their IDs, from the one after
-- after_id.
-- unscoped: the projects that a user sees are those of their bindings, in
-- every project.
SELECT p.*
FROM projects p
WHERE p.id IN (SELECT b.project_id FROM project_role_bindings b WHERE b.user_id = @user_id)
  AND p.id > @after_id
ORDER BY p.id
LIMIT @row_limit;

-- name: UpdateProject :one
-- UpdateProject sets the project's name and description, its server_exec
-- setting when server_exec is set, and its cluster_kinds, a JSON array,
-- when cluster_kinds is set, and who changed them when, and returns the
-- project.
UPDATE projects
SET name = @name,
    description = @description,
    server_exec = coalesce(sqlc.narg('server_exec'), server_exec),
    cluster_kinds = coalesce(sqlc.narg('cluster_kinds'), cluster_kinds),
    updated_at = @updated_at,
    updated_by = @updated_by
WHERE id = @id
RETURNING *;

-- name: DeleteProject :exec
-- DeleteProject deletes the project with the ID, and what it owns: its
-- role bindings, and the rows of later tickets' project tables.
DELETE FROM projects
WHERE id = @id;

-- name: DeleteProjectWorkers :exec
-- DeleteProjectWorkers deletes the project's workers, before the project.
-- SQLite runs the actions of the foreign keys that reference a deleted row
-- table by table, the table created last first: since 00052 rebuilt
-- servers, the project's servers would go before its workers, and set an
-- active worker's server_id to NULL, which workers' check refuses.
DELETE FROM workers
WHERE project_id = @project_id;

-- name: CreateProjectRoleBinding :exec
-- CreateProjectRoleBinding grants the user the project role in the project.
INSERT INTO project_role_bindings (project_id, user_id, role_id, granted_by, granted_at)
VALUES (@project_id, @user_id, @role_id, @granted_by, @granted_at);

-- name: DeleteProjectRoleBinding :execrows
-- DeleteProjectRoleBinding revokes the project role from the user in the
-- project.
DELETE FROM project_role_bindings
WHERE project_id = @project_id AND user_id = @user_id AND role_id = @role_id;

-- name: ListProjectRoleBindings :many
-- ListProjectRoleBindings returns the role bindings of the project, in the
-- order of their users and roles.
SELECT *
FROM project_role_bindings
WHERE project_id = @project_id
ORDER BY user_id, role_id;
