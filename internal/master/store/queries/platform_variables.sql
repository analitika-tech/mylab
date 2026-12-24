-- name: CreatePlatformVariable :one
-- CreatePlatformVariable stores a new platform variable, whose value is
-- sealed, and returns it.
INSERT INTO platform_variables (id, name, description, secret, scope, value, version,
                                created_at, created_by, updated_at, updated_by)
VALUES (@id, @name, @description, @secret, @scope, @value, 1,
        @created_at, @created_by, @updated_at, @updated_by)
RETURNING *;

-- name: CountPlatformVariables :one
-- CountPlatformVariables returns the number of platform variables.
SELECT count(*)
FROM platform_variables;

-- name: GetPlatformVariable :one
-- GetPlatformVariable returns the platform variable with the name.
SELECT *
FROM platform_variables
WHERE name = @name;

-- name: ListPlatformVariables :many
-- ListPlatformVariables returns up to row_limit of the platform variables,
-- in the order of their names, from the one after after_name.
SELECT *
FROM platform_variables
WHERE name > @after_name
ORDER BY name
LIMIT @row_limit;

-- name: ListProjectPlatformVariables :many
-- ListProjectPlatformVariables returns up to row_limit of the platform
-- variables that every project can use, in the order of their names, from
-- the one after after_name, each with whether the project has a variable of
-- its own with that name. Those for platform playbooks alone (RES-10) don't
-- exist for a project.
SELECT sqlc.embed(p),
       EXISTS (SELECT 1 FROM variables AS v WHERE v.project_id = @project_id AND v.name = p.name) AS overridden
FROM platform_variables AS p
WHERE p.scope = 'every_project' AND p.name > @after_name
ORDER BY p.name
LIMIT @row_limit;

-- name: ListSecretPlatformVariableValues :many
-- ListSecretPlatformVariableValues returns the IDs, the names and the sealed
-- values of the secret platform variables that every project may use, in
-- the order of their names: those of the platform playbooks are in no
-- project's mask set (RES-10).
SELECT id, name, value
FROM platform_variables
WHERE secret = 1 AND scope = 'every_project'
ORDER BY name;

-- name: ListSecretPlatformPlaybooksValues :many
-- ListSecretPlatformPlaybooksValues returns the IDs, the names and the
-- sealed values of the secret platform variables of the platform playbooks
-- that have the names, in the order of their names, for the mask set of a
-- run of a platform playbook that declares them (RES-10).
SELECT id, name, value
FROM platform_variables
WHERE secret = 1 AND scope = 'platform_playbooks' AND name IN (sqlc.slice(names))
ORDER BY name;

-- name: UpdatePlatformVariable :one
-- UpdatePlatformVariable sets the fields of the platform variable with the
-- ID, and who changed them when, and returns the variable. The value is the
-- sealed one, new or stored.
UPDATE platform_variables
SET description = @description,
    secret = @secret,
    scope = @scope,
    value = @value,
    version = @version,
    updated_at = @updated_at,
    updated_by = @updated_by
WHERE id = @id
RETURNING *;

-- name: DeletePlatformVariable :one
-- DeletePlatformVariable deletes the platform variable with the name, and
-- returns it.
DELETE FROM platform_variables
WHERE name = @name
RETURNING *;
