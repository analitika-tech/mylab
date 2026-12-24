-- name: CreateRegistry :one
-- CreateRegistry stores a new registry, whose password is sealed, and
-- returns it.
INSERT INTO registries (id, project_id, name, description, url, host, username, password,
                        created_at, created_by, updated_at, updated_by)
VALUES (@id, @project_id, @name, @description, @url, @host, @username, @password,
        @created_at, @created_by, @updated_at, @updated_by)
RETURNING *;

-- name: GetRegistry :one
-- GetRegistry returns the registry of the project with the ID.
SELECT *
FROM registries
WHERE project_id = @project_id AND id = @id;

-- name: ListRegistries :many
-- ListRegistries returns up to row_limit of the project's registries, in
-- the order of their IDs, from the one after after_id.
SELECT *
FROM registries
WHERE project_id = @project_id AND id > @after_id
ORDER BY id
LIMIT @row_limit;

-- name: ListRegistriesByHost :many
-- ListRegistriesByHost returns the project's registries of the hosts, in
-- the order of their hosts: at most one for each host.
SELECT *
FROM registries
WHERE project_id = @project_id AND host IN (sqlc.slice(hosts))
ORDER BY host;

-- name: ListRegistryPasswords :many
-- ListRegistryPasswords returns the IDs and the sealed passwords of every
-- registry of the project, in the order of their IDs.
SELECT id, password
FROM registries
WHERE project_id = @project_id
ORDER BY id;

-- name: UpdateRegistry :one
-- UpdateRegistry sets the fields of the project's registry with the ID,
-- and who changed them when, and returns the registry. The password is the
-- sealed one, new or stored.
UPDATE registries
SET name = @name,
    description = @description,
    url = @url,
    host = @host,
    username = @username,
    password = @password,
    updated_at = @updated_at,
    updated_by = @updated_by
WHERE project_id = @project_id AND id = @id
RETURNING *;

-- name: DeleteRegistry :one
-- DeleteRegistry deletes the project's registry with the ID, and returns
-- it.
DELETE FROM registries
WHERE project_id = @project_id AND id = @id
RETURNING *;
