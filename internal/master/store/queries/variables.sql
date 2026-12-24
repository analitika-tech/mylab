-- name: CreateVariable :one
-- CreateVariable stores a new variable, whose value is sealed, and returns
-- it.
INSERT INTO variables (id, project_id, name, description, secret, value, version,
                       created_at, created_by, updated_at, updated_by)
VALUES (@id, @project_id, @name, @description, @secret, @value, 1,
        @created_at, @created_by, @updated_at, @updated_by)
RETURNING *;

-- name: CountVariables :one
-- CountVariables returns the number of the project's variables.
SELECT count(*)
FROM variables
WHERE project_id = @project_id;

-- name: GetVariable :one
-- GetVariable returns the project's variable with the name.
SELECT *
FROM variables
WHERE project_id = @project_id AND name = @name;

-- name: ListVariables :many
-- ListVariables returns up to row_limit of the project's variables, in the
-- order of their names, from the one after after_name.
SELECT *
FROM variables
WHERE project_id = @project_id AND name > @after_name
ORDER BY name
LIMIT @row_limit;

-- name: ListVariablesByName :many
-- ListVariablesByName returns the variables that the names may resolve to in
-- the project, in the order of their names: for each name, the project's own
-- variable, whose scope is empty, and the platform's, whose project_id is
-- empty, with its scope. Package variables picks the one that a name
-- resolves to (RES-10). names and platform_names are the same names, since
-- sqlc replaces a slice once. One statement reads both tables, so that a
-- name never falls between two changes.
SELECT v.id, v.project_id, v.name, v.secret, '' AS scope, v.value, v.version
FROM variables AS v
WHERE v.project_id = @project_id AND v.name IN (sqlc.slice(names))
UNION ALL
SELECT p.id, '' AS project_id, p.name, p.secret, p.scope, p.value, p.version
FROM platform_variables AS p
WHERE p.name IN (sqlc.slice(platform_names))
ORDER BY name;

-- name: ListSecretVariableValues :many
-- ListSecretVariableValues returns the IDs, the names and the sealed values
-- of the project's secret variables, in the order of their names.
SELECT id, name, value
FROM variables
WHERE project_id = @project_id AND secret = 1
ORDER BY name;

-- name: UpdateVariable :one
-- UpdateVariable sets the fields of the project's variable with the ID, and
-- who changed them when, and returns the variable. The value is the sealed
-- one, new or stored.
UPDATE variables
SET description = @description,
    secret = @secret,
    value = @value,
    version = @version,
    updated_at = @updated_at,
    updated_by = @updated_by
WHERE project_id = @project_id AND id = @id
RETURNING *;

-- name: DeleteVariable :one
-- DeleteVariable deletes the project's variable with the name, and returns
-- it.
DELETE FROM variables
WHERE project_id = @project_id AND name = @name
RETURNING *;

-- name: ListVariableKinds :many
-- ListVariableKinds returns, of the variables that the names may resolve to
-- in the project, as ListVariablesByName finds them, each one's project,
-- name, scope and whether it's secret: never a value.
SELECT v.project_id, v.name, '' AS scope, v.secret
FROM variables AS v
WHERE v.project_id = @project_id AND v.name IN (sqlc.slice(names))
UNION ALL
SELECT '' AS project_id, p.name, p.scope, p.secret
FROM platform_variables AS p
WHERE p.name IN (sqlc.slice(platform_names))
ORDER BY name;
