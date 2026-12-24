-- name: CreateNamespace :one
-- CreateNamespace stores a new namespace of a project, and returns it.
INSERT INTO namespaces (id, project_id, name, description, created_at, created_by, updated_at, updated_by)
VALUES (@id, @project_id, @name, @description, @created_at, @created_by, @updated_at, @updated_by)
RETURNING *;

-- name: GetNamespace :one
-- GetNamespace returns the namespace of the project with the ID.
SELECT *
FROM namespaces
WHERE project_id = @project_id AND id = @id;

-- name: NamespaceNameTaken :one
-- NamespaceNameTaken reports whether the project has a namespace with the
-- name.
SELECT EXISTS (SELECT 1 FROM namespaces WHERE project_id = @project_id AND name = @name);

-- name: ListNamespaces :many
-- ListNamespaces returns up to row_limit of the project's namespaces, in
-- the order of their IDs, from the one after after_id.
SELECT *
FROM namespaces
WHERE project_id = @project_id AND id > @after_id
ORDER BY id
LIMIT @row_limit;

-- name: ProjectNamespaces :many
-- ProjectNamespaces returns the IDs and names of the project's namespaces,
-- in the order of their names, as for its delete guard.
SELECT id, name
FROM namespaces
WHERE project_id = @project_id
ORDER BY name;

-- name: UpdateNamespace :one
-- UpdateNamespace sets the description of the project's namespace with the
-- ID, and who changed it when, and returns the namespace.
UPDATE namespaces
SET description = @description,
    updated_at = @updated_at,
    updated_by = @updated_by
WHERE project_id = @project_id AND id = @id
RETURNING *;

-- name: DeleteNamespace :one
-- DeleteNamespace deletes the project's namespace with the ID, and returns
-- it.
DELETE FROM namespaces
WHERE project_id = @project_id AND id = @id
RETURNING *;
