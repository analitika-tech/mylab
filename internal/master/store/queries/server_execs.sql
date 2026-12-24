-- name: InsertServerExec :exec
-- InsertServerExec stores a command that started, as running.
INSERT INTO server_execs (id, project_id, user_id, command, no_root, timeout_seconds, status, started_at)
VALUES (@id, @project_id, @user_id, @command, @no_root, @timeout_seconds, 'running', @started_at);

-- name: InsertServerExecServer :exec
-- InsertServerExecServer stores a server of a command, without a result.
INSERT INTO server_exec_servers (project_id, exec_id, position, server_id, server_name)
VALUES (@project_id, @exec_id, @position, @server_id, @server_name);

-- name: SetServerExecResult :exec
-- SetServerExecResult sets the result of a command's server: its exit
-- code, or its error and message.
UPDATE server_exec_servers
SET exit_code = sqlc.narg('exit_code'),
    error     = sqlc.narg('error'),
    message   = sqlc.narg('message')
WHERE project_id = @project_id AND exec_id = @exec_id AND position = @position;

-- name: EndServerExec :execrows
-- EndServerExec ends the project's running command, with its end time and
-- reason.
UPDATE server_execs
SET status     = 'ended',
    ended_at   = @ended_at,
    end_reason = @end_reason
WHERE project_id = @project_id AND id = @id AND status = 'running';

-- name: GetServerExec :one
-- GetServerExec returns the project's command with the ID.
SELECT *
FROM server_execs
WHERE project_id = @project_id AND id = @id;

-- name: ListServerExecs :many
-- ListServerExecs returns up to row_limit of the project's commands,
-- newest first, before the one with the ID before_id when it's set: those
-- of the status and the user, and those that ran on the server, when
-- they're set.
SELECT e.*
FROM server_execs AS e
WHERE e.project_id = @project_id
  AND (sqlc.narg('before_id') IS NULL OR e.id < sqlc.narg('before_id'))
  AND (sqlc.narg('status') IS NULL OR e.status = sqlc.narg('status'))
  AND (sqlc.narg('user_id') IS NULL OR e.user_id = sqlc.narg('user_id'))
  AND (sqlc.narg('server_id') IS NULL OR EXISTS (
      SELECT 1 FROM server_exec_servers AS s
      WHERE s.project_id = e.project_id AND s.exec_id = e.id AND s.server_id = sqlc.narg('server_id')))
ORDER BY e.id DESC
LIMIT @row_limit;

-- name: ListServerExecServers :many
-- ListServerExecServers returns the servers of the project's commands with
-- the IDs, each command's in its order.
SELECT *
FROM server_exec_servers
WHERE project_id = @project_id AND exec_id IN (sqlc.slice('exec_ids'))
ORDER BY exec_id, position;

-- name: CancelRestartedServerExecServers :exec
-- CancelRestartedServerExecServers sets the result of the servers without
-- one of the commands still running, of every project, as a restart left
-- them: cancelled.
-- unscoped: the startup's recovery ends the commands of every project.
UPDATE server_exec_servers
SET error = 'cancelled', message = @message
WHERE exit_code IS NULL AND error IS NULL
  AND exec_id IN (SELECT e.id FROM server_execs AS e WHERE e.status = 'running');

-- name: EndRestartedServerExecs :many
-- EndRestartedServerExecs ends the commands still running, of every
-- project, as a restart left them, with master_restarted, and returns them.
-- unscoped: the startup's recovery ends the commands of every project.
UPDATE server_execs
SET status = 'ended', ended_at = @ended_at, end_reason = 'master_restarted'
WHERE status = 'running'
RETURNING *;

-- name: DeleteEndedServerExecs :execrows
-- DeleteEndedServerExecs deletes up to row_limit of the commands that ended
-- before the time, the oldest first, and their servers with them.
-- unscoped: the retention job deletes the old commands of every project.
DELETE FROM server_execs
WHERE id IN (
    SELECT old.id FROM server_execs AS old
    WHERE old.ended_at < @before
    ORDER BY old.ended_at
    LIMIT @row_limit);
