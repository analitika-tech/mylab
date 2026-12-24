-- name: CreateServer :one
-- CreateServer stores a new server, with its pinned host key, and returns
-- it.
INSERT INTO servers (id, project_id, name, description, address, port, ssh_user, ssh_key_id, cluster_role,
                     host_key_type, host_key, host_key_fingerprint, created_at, created_by, updated_at, updated_by)
VALUES (@id, @project_id, @name, @description, @address, @port, @ssh_user, @ssh_key_id, @cluster_role,
        @host_key_type, @host_key, @host_key_fingerprint, @created_at, @created_by, @updated_at, @updated_by)
RETURNING *;

-- name: GetServer :one
-- GetServer returns the server of the project with the ID.
SELECT *
FROM servers
WHERE project_id = @project_id AND id = @id;

-- name: ServerNameTaken :one
-- ServerNameTaken reports whether a server of the project other than the
-- one with the ID has the name.
SELECT EXISTS (SELECT 1 FROM servers WHERE project_id = @project_id AND name = @name AND id != @id);

-- name: ListServers :many
-- ListServers returns up to row_limit of the project's servers, in the
-- order of their IDs, from the one after after_id: those of the cluster
-- role, or all of them when it's NULL.
SELECT *
FROM servers
WHERE project_id = @project_id
  AND id > @after_id
  AND (sqlc.narg('cluster_role') IS NULL OR cluster_role = sqlc.narg('cluster_role'))
ORDER BY id
LIMIT @row_limit;

-- name: ListServersByID :many
-- ListServersByID returns the project's servers with the IDs, in the order
-- of their names.
SELECT *
FROM servers
WHERE project_id = @project_id AND id IN (sqlc.slice('ids'))
ORDER BY name;

-- name: ListProjectServers :many
-- ListProjectServers returns every server of the project, in the order of
-- their names.
SELECT *
FROM servers
WHERE project_id = @project_id
ORDER BY name;

-- name: ListSSHKeyServers :many
-- ListSSHKeyServers returns the IDs and the names of the project's servers
-- that use the SSH key with the ID, in the order of their names.
SELECT id, name
FROM servers
WHERE project_id = @project_id AND ssh_key_id = @ssh_key_id
ORDER BY name;

-- name: UpdateServer :one
-- UpdateServer sets the fields of the project's server with the ID, its
-- pinned and pending host keys, and who changed it when, and returns the
-- server.
UPDATE servers
SET name = @name,
    description = @description,
    address = @address,
    port = @port,
    ssh_user = @ssh_user,
    ssh_key_id = @ssh_key_id,
    cluster_role = @cluster_role,
    host_key_type = @host_key_type,
    host_key = @host_key,
    host_key_fingerprint = @host_key_fingerprint,
    pending_host_key_type = @pending_host_key_type,
    pending_host_key = @pending_host_key,
    pending_host_key_fingerprint = @pending_host_key_fingerprint,
    pending_host_key_seen_at = @pending_host_key_seen_at,
    updated_at = @updated_at,
    updated_by = @updated_by
WHERE project_id = @project_id AND id = @id
RETURNING *;

-- name: DeleteServer :one
-- DeleteServer deletes the project's server with the ID, and returns it.
DELETE FROM servers
WHERE project_id = @project_id AND id = @id
RETURNING *;

-- name: ServerSSHKeyExists :one
-- ServerSSHKeyExists reports whether the project has the SSH key with the
-- ID, which a server is about to use.
SELECT EXISTS (SELECT 1 FROM ssh_keys WHERE project_id = @project_id AND id = @id);
