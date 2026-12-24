-- name: CreateJoinToken :one
-- CreateJoinToken stores a new join token, and returns it.
INSERT INTO join_tokens (id, project_id, token_hash, description, expires_at, max_uses, playbook_run_id,
                         created_at, created_by, pat_id)
VALUES (@id, @project_id, @token_hash, @description, @expires_at, @max_uses, @playbook_run_id,
        @created_at, @created_by, sqlc.narg(pat_id))
RETURNING *;

-- name: RevokePATJoinTokens :many
-- RevokePATJoinTokens revokes, at now, by revoked_by, the join tokens that
-- the personal access token pat_id created and that aren't revoked yet, and
-- returns them: a token's join tokens go with it (LATER-01).
-- unscoped: a token's join tokens, of any of its projects.
UPDATE join_tokens
SET revoked_at = @now, revoked_by = sqlc.narg(revoked_by)
WHERE pat_id = @pat_id AND revoked_at IS NULL
RETURNING id, project_id;

-- name: GetJoinToken :one
-- GetJoinToken returns the project's join token with the ID.
SELECT *
FROM join_tokens
WHERE project_id = @project_id AND id = @id;

-- name: GetJoinTokenByHash :one
-- GetJoinTokenByHash returns the join token whose token has the hash.
-- unscoped: authentication finds a token by its hash, and the token names its project.
SELECT *
FROM join_tokens
WHERE token_hash = @token_hash;

-- name: ListJoinTokens :many
-- ListJoinTokens returns up to row_limit of the project's join tokens, in
-- the order of their IDs, from the one after after_id: the revoked ones
-- too when include_revoked is 1.
SELECT *
FROM join_tokens
WHERE project_id = @project_id
  AND id > @after_id
  AND (CAST(@include_revoked AS INTEGER) = 1 OR revoked_at IS NULL)
ORDER BY id
LIMIT @row_limit;

-- name: RevokeJoinToken :one
-- RevokeJoinToken revokes the project's join token with the ID, unless it
-- is already, and returns it.
UPDATE join_tokens
SET revoked_at = @revoked_at,
    revoked_by = @revoked_by
WHERE project_id = @project_id AND id = @id AND revoked_at IS NULL
RETURNING *;

-- name: UseJoinToken :many
-- UseJoinToken counts a use of the project's join token with the ID, if
-- it still works at now: not revoked, not expired, and not used up. It
-- returns the token's ID when it did.
UPDATE join_tokens
SET uses = uses + 1,
    last_used_at = @now
WHERE project_id = @project_id AND id = @id
  AND revoked_at IS NULL
  AND expires_at > @now
  AND (max_uses IS NULL OR uses < max_uses)
RETURNING id;

-- name: DeleteJoinTokensExpiredBefore :execrows
-- DeleteJoinTokensExpiredBefore deletes up to row_limit of the join tokens
-- that expired before a time, the oldest first.
-- unscoped: the cleanup deletes the old tokens of every project.
DELETE FROM join_tokens
WHERE id IN (
    SELECT old.id
    FROM join_tokens AS old
    WHERE old.expires_at < @before
    ORDER BY old.expires_at
    LIMIT @row_limit
);

-- name: CreateWorker :one
-- CreateWorker stores a new worker, active, and returns it: a host's, for
-- a server, or one inside a connected cluster, with its machine ID and no
-- server (K8S-11).
INSERT INTO workers (id, project_id, credential_hash, status, server_id, join_token_id, hostname, os, arch,
                     worker_version, engine_id, registered_at, machine_id, in_cluster)
VALUES (@id, @project_id, @credential_hash, 'active', @server_id, @join_token_id, @hostname, @os, @arch,
        @worker_version, @engine_id, @registered_at, @machine_id, @in_cluster)
RETURNING *;

-- name: GetWorker :one
-- GetWorker returns the project's worker with the ID, with the current name
-- of its server, if it still has one.
SELECT w.*, s.name AS server_name
FROM workers AS w
LEFT JOIN servers AS s ON s.project_id = w.project_id AND s.id = w.server_id
WHERE w.project_id = @project_id AND w.id = @id;

-- name: ListWorkers :many
-- ListWorkers returns up to row_limit of the project's workers, in the
-- order of their IDs, from the one after after_id, with the current names
-- of their servers: those with the status, and of the server, or all of
-- them for the filters that are NULL.
SELECT w.*, s.name AS server_name
FROM workers AS w
LEFT JOIN servers AS s ON s.project_id = w.project_id AND s.id = w.server_id
WHERE w.project_id = @project_id
  AND w.id > @after_id
  AND (sqlc.narg('status') IS NULL OR w.status = sqlc.narg('status'))
  AND (sqlc.narg('server_id') IS NULL OR w.server_id = sqlc.narg('server_id'))
ORDER BY w.id
LIMIT @row_limit;

-- name: GetWorkerByCredential :one
-- GetWorkerByCredential returns the worker whose credential has the hash.
-- unscoped: authentication finds a worker by its credential's hash, and the worker names its project.
SELECT id, project_id, server_id, status
FROM workers
WHERE credential_hash = @credential_hash;

-- name: ActiveWorkersOfServer :many
-- ActiveWorkersOfServer returns the IDs of the project's active workers of
-- the server: one at most.
SELECT id
FROM workers
WHERE project_id = @project_id AND server_id = @server_id AND status = 'active';

-- name: ActiveWorkersOfMachine :many
-- ActiveWorkersOfMachine returns the IDs and projects of the active
-- workers, in any project, with the machine ID: one at most.
-- unscoped: a machine, or a cluster's pod, is one active worker's, which registration checks across the projects.
SELECT id, project_id
FROM workers
WHERE machine_id = @machine_id AND status = 'active';

-- name: InClusterWorkersOfProject :many
-- InClusterWorkersOfProject returns the IDs of the project's active
-- workers inside its connected cluster (K8S-11).
SELECT id
FROM workers
WHERE project_id = @project_id AND status = 'active' AND in_cluster = 1
ORDER BY id;

-- name: EngineProjects :many
-- EngineProjects returns the projects, other than the one with project_id,
-- in which an active worker has the Docker engine with the ID.
-- unscoped: an engine belongs to one project, which registration checks across them.
SELECT DISTINCT project_id
FROM workers
WHERE engine_id = @engine_id AND status = 'active' AND project_id != @project_id;

-- name: RevokeWorker :one
-- RevokeWorker revokes the project's worker with the ID, unless it is
-- already, and returns it.
UPDATE workers
SET status = 'revoked',
    revoked_at = @revoked_at,
    revoked_by = @revoked_by,
    revoked_reason = @revoked_reason
WHERE project_id = @project_id AND id = @id AND status = 'active'
RETURNING *;

-- name: UpdateWorkerFacts :one
-- UpdateWorkerFacts stores what the project's active worker with the ID
-- says of its host, and when it connected, unless last_connected_at is
-- null, and returns its ID: none when it isn't active.
UPDATE workers
SET hostname = @hostname,
    os = @os,
    arch = @arch,
    worker_version = @worker_version,
    engine_id = sqlc.narg(engine_id),
    machine_id = sqlc.narg(machine_id),
    last_connected_at = COALESCE(sqlc.narg(last_connected_at), last_connected_at)
WHERE project_id = @project_id AND id = @id AND status = 'active'
RETURNING id;

-- name: EngineInUse :one
-- EngineInUse reports whether an active worker other than the one with
-- the ID, in any project, has the Docker engine with the ID.
-- unscoped: an engine is one active worker's, which a connection checks across the projects.
SELECT EXISTS (
    SELECT 1 FROM workers
    WHERE engine_id = @engine_id AND status = 'active' AND id != @id
) AS in_use;

-- name: MachineInUse :one
-- MachineInUse reports whether an active worker other than the one with
-- the ID, in any project, has the host's machine ID (WRK-08).
-- unscoped: a host is one active worker's, which a connection checks across the projects.
SELECT EXISTS (
    SELECT 1 FROM workers
    WHERE machine_id = @machine_id AND status = 'active' AND id != @id
) AS in_use;

-- name: ActiveWorkersOfProject :many
-- ActiveWorkersOfProject returns the project's active workers of servers,
-- with their servers' IDs.
SELECT id, server_id
FROM workers
WHERE project_id = @project_id AND status = 'active' AND server_id IS NOT NULL;
