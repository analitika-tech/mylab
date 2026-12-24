-- name: CreatePlaybookRun :one
-- CreatePlaybookRun stores a new run, queued, and returns it.
INSERT INTO playbook_runs (id, project_id, playbook_id, platform_playbook_id, builtin_key, playbook_name,
                           playbook_version, playbook_content, playbook_content_hash, mode, status, server_ids,
                           extra_var_keys, variables_used, timeout_seconds, created_at, created_by, job_id)
VALUES (@id, @project_id, @playbook_id, @platform_playbook_id, @builtin_key, @playbook_name,
        @playbook_version, @playbook_content, @playbook_content_hash, @mode, 'queued', @server_ids,
        @extra_var_keys, @variables_used, @timeout_seconds, @created_at, @created_by, sqlc.narg(job_id))
RETURNING *;

-- name: ActivePlaybookRunIDs :many
-- ActivePlaybookRunIDs returns the IDs of the project's runs that are
-- queued or running, of any playbook.
SELECT id
FROM playbook_runs
WHERE project_id = @project_id AND status IN ('queued', 'running');

-- name: ActiveRunIDsOfPlaybook :many
-- ActiveRunIDsOfPlaybook returns the IDs of the project's runs of one
-- playbook that are queued or running, one at most (RUN-09): a project's
-- playbook, a platform playbook or a built-in, whichever is given.
SELECT id
FROM playbook_runs
WHERE project_id = @project_id AND status IN ('queued', 'running')
  AND (playbook_id = sqlc.narg(playbook_id) OR platform_playbook_id = sqlc.narg(platform_playbook_id)
       OR builtin_key = sqlc.narg(builtin_key));

-- name: GetPlaybookRun :one
-- GetPlaybookRun returns the project's run with the ID.
SELECT *
FROM playbook_runs
WHERE project_id = @project_id AND id = @id;

-- name: GetPlaybookRunState :one
-- GetPlaybookRunState returns the status of the project's run with the ID,
-- and how it ended, without its playbook.
SELECT status, exit_code, error_code, error_message
FROM playbook_runs
WHERE project_id = @project_id AND id = @id;

-- name: ListPlaybookRuns :many
-- ListPlaybookRuns returns up to row_limit of the project's runs, without
-- their playbooks' content, newest first, from the one before before_id:
-- those of the project's playbook, of the platform playbook, of the built-in
-- playbook, of the job and of the status, or all of them for the filters
-- that are NULL.
SELECT id, project_id, playbook_id, platform_playbook_id, builtin_key, playbook_name, playbook_version,
       playbook_content_hash, mode, status, server_ids, extra_var_keys, variables_used, timeout_seconds,
       exit_code, error_code, error_message, output_bytes, output_truncated, created_at, created_by, started_at,
       finished_at, cancelled_by, job_id
FROM playbook_runs
WHERE project_id = @project_id
  AND id < @before_id
  AND (sqlc.narg('playbook_id') IS NULL OR playbook_id = sqlc.narg('playbook_id'))
  AND (sqlc.narg('platform_playbook_id') IS NULL OR platform_playbook_id = sqlc.narg('platform_playbook_id'))
  AND (sqlc.narg('builtin_key') IS NULL OR builtin_key = sqlc.narg('builtin_key'))
  AND (sqlc.narg('job_id') IS NULL OR job_id = sqlc.narg('job_id'))
  AND (sqlc.narg('status') IS NULL OR status = sqlc.narg('status'))
ORDER BY id DESC
LIMIT @row_limit;

-- name: ListLatestPlaybookRuns :many
-- ListLatestPlaybookRuns returns the latest run of each playbook that the
-- project has run, without its playbook's content, newest first: of each of
-- the project's, of the platform's and of the built-in ones, and of those
-- deleted since, which their runs only name, by that name.
SELECT r.id, r.project_id, r.playbook_id, r.platform_playbook_id, r.builtin_key, r.playbook_name, r.playbook_version,
       r.playbook_content_hash, r.mode, r.status, r.server_ids, r.extra_var_keys, r.variables_used, r.timeout_seconds,
       r.exit_code, r.error_code, r.error_message, r.output_bytes, r.output_truncated, r.created_at, r.created_by,
       r.started_at, r.finished_at, r.cancelled_by, r.job_id
FROM playbook_runs AS r
WHERE r.project_id = @project_id
  AND r.id IN (
      SELECT max(l.id)
      FROM playbook_runs AS l
      WHERE l.project_id = @project_id
      GROUP BY l.playbook_id, l.platform_playbook_id, l.builtin_key,
               CASE WHEN coalesce(l.playbook_id, l.platform_playbook_id, l.builtin_key) IS NULL
                    THEN l.playbook_name END)
ORDER BY r.id DESC;

-- name: StartPlaybookRun :one
-- StartPlaybookRun marks the project's run with the ID running, if it's
-- still queued, and returns it.
UPDATE playbook_runs
SET status = 'running',
    started_at = @started_at
WHERE project_id = @project_id AND id = @id AND status = 'queued'
RETURNING *;

-- name: FinishPlaybookRun :one
-- FinishPlaybookRun sets how the project's run with the ID ended, if it's
-- still queued or running, and returns it.
UPDATE playbook_runs
SET status = @status,
    exit_code = @exit_code,
    error_code = @error_code,
    error_message = @error_message,
    finished_at = @finished_at
WHERE project_id = @project_id AND id = @id AND status IN ('queued', 'running')
RETURNING *;

-- name: CancelPlaybookRun :one
-- CancelPlaybookRun records who cancelled the project's run with the ID, if
-- it's still queued or running, and returns it: a queued run is cancelled at
-- once, and a running one when its processes are gone.
UPDATE playbook_runs
SET cancelled_by = @cancelled_by,
    status = CASE status WHEN 'queued' THEN 'cancelled' ELSE status END,
    finished_at = CASE status WHEN 'queued' THEN @finished_at ELSE finished_at END
WHERE project_id = @project_id AND id = @id AND status IN ('queued', 'running')
RETURNING *;

-- name: AppendPlaybookRunOutput :exec
-- AppendPlaybookRunOutput stores a chunk of the output of the project's
-- run.
INSERT INTO playbook_run_output (project_id, run_id, seq, text)
VALUES (@project_id, @run_id, @seq, @text);

-- name: AddPlaybookRunOutputBytes :exec
-- AddPlaybookRunOutputBytes adds n to the size of the output of the
-- project's run with the ID, and marks its output truncated when truncated
-- is 1.
UPDATE playbook_runs
SET output_bytes = output_bytes + @n,
    output_truncated = max(output_truncated, CAST(@truncated AS INTEGER))
WHERE project_id = @project_id AND id = @id;

-- name: LastPlaybookRunOutput :many
-- LastPlaybookRunOutput returns the number of the last chunk of the output
-- of the project's run, and its last character, if it has a chunk.
SELECT seq, CAST(substr(text, -1) AS TEXT) AS last_char
FROM playbook_run_output
WHERE project_id = @project_id AND run_id = @run_id
ORDER BY seq DESC
LIMIT 1;

-- name: ListPlaybookRunOutput :many
-- ListPlaybookRunOutput returns up to row_limit of the chunks of the output
-- of the project's run, in order, from the one after after_seq.
SELECT seq, text
FROM playbook_run_output
WHERE project_id = @project_id AND run_id = @run_id AND seq > @after_seq
ORDER BY seq
LIMIT @row_limit;

-- name: ListUnfinishedPlaybookRuns :many
-- ListUnfinishedPlaybookRuns returns the IDs and the projects of the runs
-- still queued or running, as at startup, when a restart interrupted them.
-- unscoped: the recovery at startup ends the runs of every project.
SELECT id, project_id
FROM playbook_runs
WHERE status IN ('queued', 'running')
ORDER BY id;

-- name: DeleteFinishedPlaybookRunsBefore :execrows
-- DeleteFinishedPlaybookRunsBefore deletes up to row_limit of the runs that
-- finished before a time, the oldest first, with their output.
-- unscoped: retention applies to the runs of every project.
DELETE FROM playbook_runs
WHERE id IN (
    SELECT old.id
    FROM playbook_runs AS old
    WHERE old.finished_at < @before
    ORDER BY old.finished_at
    LIMIT @row_limit
);
