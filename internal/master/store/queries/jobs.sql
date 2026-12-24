-- name: CreateJob :exec
-- CreateJob stores a project's job.
INSERT INTO jobs (
    id, project_id, name, description, playbook_id, platform_playbook_id, builtin_key, playbook_content_hash,
    playbook_version, server_ids, mode, extra_vars, extra_var_keys, timeout_seconds, schedule, time_zone, owner_id,
    pat_id, paused_at, paused_by, paused_reason, next_run_at, created_at, created_by, updated_at, updated_by
) VALUES (
    @id, @project_id, @name, @description, sqlc.narg(playbook_id), sqlc.narg(platform_playbook_id),
    sqlc.narg(builtin_key), @playbook_content_hash, sqlc.narg(playbook_version), @server_ids, @mode,
    sqlc.narg(extra_vars), @extra_var_keys, sqlc.narg(timeout_seconds), @schedule, @time_zone, @owner_id,
    sqlc.narg(pat_id), sqlc.narg(paused_at), sqlc.narg(paused_by), sqlc.narg(paused_reason), sqlc.narg(next_run_at),
    @created_at, @created_by, @created_at, @created_by
);

-- name: CountProjectJobs :one
-- CountProjectJobs returns how many jobs the project has.
SELECT count(*)
FROM jobs
WHERE project_id = @project_id;

-- name: GetJob :one
-- GetJob returns the project's job with the ID, with its owner's email
-- address, and its saved playbook's name, or "" for a built-in.
SELECT sqlc.embed(jobs), users.email AS owner_email, CAST(coalesce(p.name, pp.name, '') AS TEXT) AS playbook_name
FROM jobs
JOIN users ON users.id = jobs.owner_id
LEFT JOIN playbooks AS p ON p.project_id = jobs.project_id AND p.id = jobs.playbook_id
LEFT JOIN platform_playbooks AS pp ON pp.id = jobs.platform_playbook_id
WHERE jobs.project_id = @project_id AND jobs.id = @id;

-- name: ListJobs :many
-- ListJobs returns up to row_limit of the project's jobs, with their owners'
-- email addresses, in the order of their names, from the one after
-- after_name: those of the project's playbook, of the platform playbook, of
-- the built-in, and paused or not, or all of them for the filters that are
-- NULL. A saved playbook's name comes with each, or "" for a built-in.
SELECT sqlc.embed(jobs), users.email AS owner_email, CAST(coalesce(p.name, pp.name, '') AS TEXT) AS playbook_name
FROM jobs
JOIN users ON users.id = jobs.owner_id
LEFT JOIN playbooks AS p ON p.project_id = jobs.project_id AND p.id = jobs.playbook_id
LEFT JOIN platform_playbooks AS pp ON pp.id = jobs.platform_playbook_id
WHERE jobs.project_id = @project_id
  AND jobs.name > @after_name
  AND (sqlc.narg('playbook_id') IS NULL OR jobs.playbook_id = sqlc.narg('playbook_id'))
  AND (sqlc.narg('platform_playbook_id') IS NULL OR jobs.platform_playbook_id = sqlc.narg('platform_playbook_id'))
  AND (sqlc.narg('builtin_key') IS NULL OR jobs.builtin_key = sqlc.narg('builtin_key'))
  AND (sqlc.narg('paused') IS NULL OR (jobs.paused_at IS NOT NULL) = CAST(sqlc.narg('paused') AS INTEGER))
ORDER BY jobs.name
LIMIT @row_limit;

-- name: UpdateJob :execrows
-- UpdateJob replaces the project's job's fields, unless it changed since
-- updated_at was read, which each change moves on, by a millisecond at
-- least: the caller, with the personal access token pat_id or
-- a session, takes it over, with the playbook content that it approves, the
-- job's own unless it names another, and it fires next at next_run_at, or
-- stays paused.
UPDATE jobs
SET name = @name, description = @description, playbook_id = sqlc.narg(playbook_id),
    platform_playbook_id = sqlc.narg(platform_playbook_id), builtin_key = sqlc.narg(builtin_key),
    playbook_content_hash = @playbook_content_hash, playbook_version = sqlc.narg(playbook_version),
    server_ids = @server_ids, mode = @mode, extra_vars = sqlc.narg(extra_vars), extra_var_keys = @extra_var_keys,
    timeout_seconds = sqlc.narg(timeout_seconds), schedule = @schedule, time_zone = @time_zone, owner_id = @owner_id,
    pat_id = sqlc.narg(pat_id), next_run_at = CASE WHEN paused_at IS NULL THEN CAST(@next_run_at AS INTEGER) END,
    updated_at = max(CAST(@now AS INTEGER), updated_at + 1), updated_by = @owner_id
WHERE project_id = @project_id AND id = @id AND updated_at = @was_updated_at;

-- name: PauseJob :execrows
-- PauseJob pauses the project's job, as a user: by_user pauses it, for the
-- reason user.
UPDATE jobs
SET paused_at = @now, paused_by = @by_user, paused_reason = 'user', next_run_at = NULL
WHERE project_id = @project_id AND id = @id;

-- name: PauseJobAutomatically :execrows
-- PauseJobAutomatically pauses the project's job, as the master, for the
-- reason, unless it's paused already, or changed since updated_at was read.
UPDATE jobs
SET paused_at = @now, paused_by = NULL, paused_reason = @reason, next_run_at = NULL
WHERE project_id = @project_id AND id = @id AND paused_at IS NULL AND updated_at = @was_updated_at;

-- name: ResumeJob :execrows
-- ResumeJob resumes the project's job, which fires next at next_run_at,
-- unless it changed since updated_at was read: the caller, with the
-- personal access token pat_id or a session, takes it over, with the playbook
-- content that it approves, the job's own unless it approves another.
UPDATE jobs
SET paused_at = NULL, paused_by = NULL, paused_reason = NULL, next_run_at = @next_run_at, owner_id = @owner_id,
    pat_id = sqlc.narg(pat_id), playbook_content_hash = @playbook_content_hash,
    playbook_version = sqlc.narg(playbook_version), updated_at = max(CAST(@now AS INTEGER), updated_at + 1),
    updated_by = @owner_id
WHERE project_id = @project_id AND id = @id AND updated_at = @was_updated_at;

-- name: RecordJobFire :execrows
-- RecordJobFire records how the project's job fired at the time at, and
-- makes it due next at next_run_at, unless it changed since was_due_at and
-- was_updated_at were read, or was paused: then the fire is not its own,
-- and nothing is recorded. A started fire records it in the transaction
-- that creates its run, which it claims.
UPDATE jobs
SET last_fire_at = @at, last_fire_outcome = @outcome, last_fire_run_id = sqlc.narg(run_id),
    last_fire_error_code = sqlc.narg(error_code), last_fire_error_message = sqlc.narg(error_message),
    next_run_at = @next_run_at
WHERE project_id = @project_id AND id = @id AND paused_at IS NULL AND next_run_at = @was_due_at
  AND updated_at = @was_updated_at;

-- name: DeleteJob :one
-- DeleteJob deletes the project's job with the ID, and returns it: its runs
-- stay, and their job_id is cleared.
DELETE FROM jobs
WHERE project_id = @project_id AND id = @id
RETURNING *;

-- name: ListDueJobs :many
-- ListDueJobs returns up to row_limit of the jobs that are due at the time
-- now and not paused, with their owners' email addresses, the most overdue
-- first.
-- unscoped: the master fires every project's jobs.
SELECT sqlc.embed(jobs), users.email AS owner_email
FROM jobs
JOIN users ON users.id = jobs.owner_id
WHERE jobs.next_run_at <= @now
ORDER BY jobs.next_run_at, jobs.id
LIMIT @row_limit;

-- name: JobNames :many
-- JobNames returns the IDs and names of the project's jobs with the IDs.
SELECT id, name
FROM jobs
WHERE project_id = @project_id AND id IN (sqlc.slice('ids'));

-- name: JobExists :one
-- JobExists reports whether the project's job with the ID exists.
SELECT EXISTS (
    SELECT 1
    FROM jobs
    WHERE project_id = @project_id AND id = @id
);

-- name: ListPlaybookJobs :many
-- ListPlaybookJobs returns the IDs and names of the project's jobs that run
-- its playbook with the ID, in the order of their names.
SELECT id, name
FROM jobs
WHERE project_id = @project_id AND playbook_id = @playbook_id
ORDER BY name;

-- name: ListPlatformPlaybookJobs :many
-- ListPlatformPlaybookJobs returns the jobs that run the platform playbook
-- with the ID, with their projects' names, in the order of those, then of
-- their names.
-- unscoped: a platform playbook is every project's, and its deletion looks
-- for the jobs of each.
SELECT jobs.id, jobs.name, jobs.project_id, projects.name AS project_name
FROM jobs
JOIN projects ON projects.id = jobs.project_id
WHERE jobs.platform_playbook_id = @platform_playbook_id
ORDER BY projects.name, jobs.name;

-- name: GetPlaybookPin :one
-- GetPlaybookPin returns the SHA-256 of the content of the project's
-- playbook with the ID, and its version.
SELECT content_hash, version
FROM playbooks
WHERE project_id = @project_id AND id = @id;

-- name: GetPlatformPlaybookPin :one
-- GetPlatformPlaybookPin returns the SHA-256 of the content of the platform
-- playbook with the ID, and its version.
SELECT content_hash, version
FROM platform_playbooks
WHERE id = @id;
