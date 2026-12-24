-- name: CreateAlertCheck :exec
-- CreateAlertCheck stores a project's check.
INSERT INTO alert_checks (
    id, project_id, name, description, kind, method, url, expected_status, command, server_ids, all_servers, no_root,
    timeout_seconds, interval_seconds, for_seconds, severity, next_run_at, created_by, created_at, pat_id
) VALUES (
    @id, @project_id, @name, @description, @kind, @method, @url, @expected_status, @command, @server_ids, @all_servers,
    @no_root, @timeout_seconds, @interval_seconds, @for_seconds, @severity, @next_run_at, @created_by, @created_at,
    sqlc.narg(pat_id)
);

-- name: CountProjectAlertChecks :one
-- CountProjectAlertChecks returns how many checks the project has.
SELECT count(*)
FROM alert_checks
WHERE project_id = @project_id;

-- name: ListProjectAlertChecks :many
-- ListProjectAlertChecks returns up to row_limit of the project's checks, in
-- the order of their names, from the one after after_name.
SELECT *
FROM alert_checks
WHERE project_id = @project_id AND name > @after_name
ORDER BY name
LIMIT @row_limit;

-- name: GetProjectAlertCheck :one
-- GetProjectAlertCheck returns the project's check with the ID.
SELECT *
FROM alert_checks
WHERE project_id = @project_id AND id = @id;

-- name: DeleteProjectAlertCheck :one
-- DeleteProjectAlertCheck deletes the project's check with the ID, and
-- returns it.
DELETE FROM alert_checks
WHERE project_id = @project_id AND id = @id
RETURNING *;

-- name: ListDueAlertChecks :many
-- ListDueAlertChecks returns up to row_limit of the checks that are due at
-- the time now, the most overdue first.
-- unscoped: the engine runs every project's checks.
SELECT *
FROM alert_checks
WHERE next_run_at <= @now
ORDER BY next_run_at, id
LIMIT @row_limit;

-- name: ClaimAlertCheck :execrows
-- ClaimAlertCheck makes the check due next at next_run_at, unless another
-- claim moved it from was_due_at first.
UPDATE alert_checks
SET next_run_at = @next_run_at
WHERE project_id = @project_id AND id = @id AND next_run_at = @was_due_at;

-- name: RecordAlertCheckRun :exec
-- RecordAlertCheckRun records how the check's run at the time at went: it
-- ran, so it isn't skipped any more.
UPDATE alert_checks
SET last_run_at = @at, last_ok = @ok, last_summary = @summary, skipped_at = NULL, skipped_reason = NULL
WHERE project_id = @project_id AND id = @id;

-- name: AlertCheckExists :one
-- AlertCheckExists reports whether the project's check with the ID exists.
SELECT EXISTS (
    SELECT 1
    FROM alert_checks
    WHERE project_id = @project_id AND id = @id
);

-- name: UpdateAlertCheck :execrows
-- UpdateAlertCheck changes the project's check with the ID, of its kind,
-- which doesn't change, and makes it due at next_run_at: the credential of
-- the change, the personal access token pat_id or a session, takes it over,
-- and it isn't skipped any more.
UPDATE alert_checks
SET name = @name, description = @description, method = @method, url = @url, expected_status = @expected_status,
    command = @command, server_ids = @server_ids, all_servers = @all_servers, no_root = @no_root,
    timeout_seconds = @timeout_seconds, interval_seconds = @interval_seconds, for_seconds = @for_seconds,
    severity = @severity, next_run_at = @next_run_at, pat_id = sqlc.narg(pat_id), skipped_at = NULL,
    skipped_reason = NULL
WHERE project_id = @project_id AND id = @id;

-- name: SkipAlertCheck :exec
-- SkipAlertCheck records that the project's check with the ID was skipped
-- at skipped_at, and why: the personal access token pat_id that set it up
-- is revoked or expired (LATER-01). A check that a change took over since,
-- whose token is another or none, is left alone.
UPDATE alert_checks
SET skipped_at = @skipped_at, skipped_reason = @skipped_reason
WHERE project_id = @project_id AND id = @id AND pat_id = @pat_id;

-- name: RunAlertCheckNow :one
-- RunAlertCheckNow makes the project's check with the ID due at
-- next_run_at, and returns it.
UPDATE alert_checks
SET next_run_at = @next_run_at
WHERE project_id = @project_id AND id = @id
RETURNING *;
