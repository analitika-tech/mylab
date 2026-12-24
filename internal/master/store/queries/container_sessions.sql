-- name: InsertContainerSession :exec
-- InsertContainerSession stores a session that started, as active.
-- A Swarm task's names its service, task, node and container; a
-- Kubernetes pod's its namespace, pod and container (K8S-08).
INSERT INTO container_sessions (id, project_id, user_id, service_id, service_name, task_id, node_id, container_id,
                                namespace, pod, container, worker_id, server_id, program, tty, status, started_at)
VALUES (@id, @project_id, @user_id, sqlc.narg('service_id'), sqlc.narg('service_name'), sqlc.narg('task_id'),
        sqlc.narg('node_id'), sqlc.narg('container_id'), sqlc.narg('namespace'), sqlc.narg('pod'),
        sqlc.narg('container'), @worker_id, @server_id, @program, @tty, 'active', @started_at);

-- name: EndContainerSession :execrows
-- EndContainerSession ends the project's active session: its end time and
-- reason, its exit code, its counts, and who ended it.
UPDATE container_sessions
SET status     = 'ended',
    ended_at   = @ended_at,
    end_reason = @end_reason,
    exit_code  = sqlc.narg('exit_code'),
    bytes_in   = @bytes_in,
    bytes_out  = @bytes_out,
    ended_by   = sqlc.narg('ended_by')
WHERE project_id = @project_id AND id = @id AND status = 'active';

-- name: GetContainerSession :one
-- GetContainerSession returns the project's session with the ID, with its
-- server's name.
SELECT cs.*, s.name AS server_name
FROM container_sessions AS cs
LEFT JOIN servers AS s ON s.project_id = cs.project_id AND s.id = cs.server_id
WHERE cs.project_id = @project_id AND cs.id = @id;

-- name: ListContainerSessions :many
-- ListContainerSessions returns up to row_limit of the project's sessions,
-- newest first, before the one with the ID before_id when it's set: those
-- of the status and the user, when they're set, with their servers' names.
SELECT cs.*, s.name AS server_name
FROM container_sessions AS cs
LEFT JOIN servers AS s ON s.project_id = cs.project_id AND s.id = cs.server_id
WHERE cs.project_id = @project_id
  AND (sqlc.narg('before_id') IS NULL OR cs.id < sqlc.narg('before_id'))
  AND (sqlc.narg('status') IS NULL OR cs.status = sqlc.narg('status'))
  AND (sqlc.narg('user_id') IS NULL OR cs.user_id = sqlc.narg('user_id'))
ORDER BY cs.id DESC
LIMIT @row_limit;

-- name: EndRestartedContainerSessions :many
-- EndRestartedContainerSessions ends the sessions still active, of every
-- project, as a restart left them, with master_restarted, and returns them.
-- unscoped: the startup's recovery ends the sessions of every project.
UPDATE container_sessions
SET status = 'ended', ended_at = @ended_at, end_reason = 'master_restarted'
WHERE status = 'active'
RETURNING *;

-- name: DeleteEndedContainerSessions :execrows
-- DeleteEndedContainerSessions deletes up to row_limit of the sessions that
-- ended before the time, the oldest first.
-- unscoped: the retention job deletes the old sessions of every project.
DELETE FROM container_sessions
WHERE id IN (
    SELECT old.id FROM container_sessions AS old
    WHERE old.ended_at < @before
    ORDER BY old.ended_at
    LIMIT @row_limit);
