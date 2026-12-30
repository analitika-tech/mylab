-- name: CreateCIConnection :exec
-- CreateCIConnection stores a connection, whose webhook has received
-- nothing yet.
INSERT INTO ci_connections (id, project_id, name, forge, forge_url, webhook_secret, secret_set_at, created_at,
                            created_by, updated_at, updated_by)
VALUES (@id, @project_id, @name, @forge, @forge_url, @webhook_secret, @now, @now, @by_user, @now, @by_user);

-- name: GetCIConnection :one
-- GetCIConnection returns the project's connection with the ID.
SELECT * FROM ci_connections WHERE project_id = @project_id AND id = @id;

-- name: GetCIConnectionOfHook :one
-- GetCIConnectionOfHook returns the connection whose webhook's URL has the
-- ID.
-- unscoped: a delivery names the connection alone, and its signature is
-- its credential.
SELECT * FROM ci_connections WHERE id = @id;

-- name: ListCIConnections :many
-- ListCIConnections returns up to row_limit of the project's connections,
-- by their IDs, after the one with the ID after_id.
SELECT * FROM ci_connections
WHERE project_id = @project_id AND id > @after_id
ORDER BY id
LIMIT @row_limit;

-- name: UpdateCIConnection :one
-- UpdateCIConnection changes the connection's name and its forge's address,
-- those that are set, and returns it.
UPDATE ci_connections
SET name       = coalesce(sqlc.narg('name'), name),
    forge_url  = coalesce(sqlc.narg('forge_url'), forge_url),
    updated_at = @now,
    updated_by = @by_user
WHERE project_id = @project_id AND id = @id
RETURNING *;

-- name: SetCIConnectionSecret :one
-- SetCIConnectionSecret replaces the connection's secret, and forgets the
-- problems of the old one.
UPDATE ci_connections
SET webhook_secret = @webhook_secret, secret_set_at = @now, last_problem_at = NULL, last_problem = NULL,
    updated_at = @now, updated_by = @by_user
WHERE project_id = @project_id AND id = @id
RETURNING *;

-- name: DeleteCIConnection :execrows
-- DeleteCIConnection deletes the connection, with its runs and their jobs.
DELETE FROM ci_connections WHERE project_id = @project_id AND id = @id;

-- name: RecordCIDelivery :exec
-- RecordCIDelivery records that a delivery with a valid signature came, and
-- whether it told of a job or a run.
UPDATE ci_connections
SET last_delivery_at    = @now,
    last_delivery_event = @event,
    last_job_at         = CASE WHEN CAST(@told AS INTEGER) = 1 THEN @now ELSE last_job_at END
WHERE project_id = @project_id AND id = @id;

-- name: RecordCIProblem :exec
-- RecordCIProblem records that a delivery was refused, or couldn't be used,
-- at most once a minute for the same reason, so that whoever posts to the
-- URL can't make the master write for each request.
UPDATE ci_connections
SET last_problem_at = @now, last_problem = @problem
WHERE project_id = @project_id AND id = @id
  AND (last_problem_at IS NULL OR last_problem IS NOT @problem OR last_problem_at <= @before);

-- name: GetCIRunOfForge :one
-- GetCIRunOfForge returns the connection's run with the forge's ID.
SELECT * FROM ci_runs
WHERE project_id = @project_id AND connection_id = @connection_id AND forge_run_id = @forge_run_id;

-- name: CreateCIRun :exec
-- CreateCIRun stores a run that a delivery told of first, which
-- UpdateCIRun then fills in.
INSERT INTO ci_runs (id, project_id, connection_id, forge_run_id, repository, workflow, branch, event, url, attempt,
                     status, created_at, updated_at)
VALUES (@id, @project_id, @connection_id, @forge_run_id, @repository, '', '', '', '', 1, 'waiting', @now, @now);

-- name: UpdateCIRun :exec
-- UpdateCIRun stores what a delivery changed of the run.
UPDATE ci_runs
SET repository        = @repository,
    workflow          = @workflow,
    branch            = @branch,
    event             = @event,
    url               = @url,
    attempt           = @attempt,
    forge_status      = sqlc.narg('forge_status'),
    forge_result      = sqlc.narg('forge_result'),
    forge_ended_at    = sqlc.narg('forge_ended_at'),
    status            = @status,
    result            = sqlc.narg('result'),
    jobs_total        = @jobs_total,
    jobs_done         = @jobs_done,
    started_at        = sqlc.narg('started_at'),
    ended_at          = sqlc.narg('ended_at'),
    times_approximate = @times_approximate,
    updated_at        = @updated_at
WHERE project_id = @project_id AND id = @id;

-- name: CountCIJobs :one
-- CountCIJobs sums up the run's current jobs, each one's latest attempt: how
-- many there are, how many have ended, and with which results; and, of the
-- run's latest attempt, whether one has started, the first start, the last
-- end, and whether their times are approximate.
SELECT count(*)                                                                       AS total,
       CAST(coalesce(sum(j.status = 'completed'), 0) AS INTEGER)                      AS done,
       CAST(coalesce(sum(j.result = 'failure'), 0) AS INTEGER)                        AS failed,
       CAST(coalesce(sum(j.result = 'timed_out'), 0) AS INTEGER)                      AS timed_out,
       CAST(coalesce(sum(j.result = 'cancelled'), 0) AS INTEGER)                      AS cancelled,
       CAST(coalesce(sum(j.result = 'other'), 0) AS INTEGER)                          AS other,
       CAST(coalesce(sum(j.result = 'skipped'), 0) AS INTEGER)                        AS skipped,
       CAST(coalesce(sum(j.attempt = @attempt AND (j.status = 'running'
           OR (j.status = 'completed' AND j.result <> 'skipped'))), 0) AS INTEGER)    AS begun,
       CAST(coalesce(min(CASE WHEN j.attempt = @attempt THEN j.started_at END), 0) AS INTEGER) AS first_start,
       CAST(coalesce(max(CASE WHEN j.attempt = @attempt THEN j.ended_at END), 0) AS INTEGER)   AS last_end,
       CAST(coalesce(max(j.times_approximate), 0) AS INTEGER)                         AS approximate
FROM ci_jobs AS j
WHERE j.project_id = @project_id AND j.run_id = @run_id AND j.superseded = 0;

-- name: GetCIRun :one
-- GetCIRun returns the project's run with the ID, with its connection's name
-- and forge.
SELECT sqlc.embed(r), c.name AS connection_name, c.forge
FROM ci_runs AS r
JOIN ci_connections AS c ON c.project_id = r.project_id AND c.id = r.connection_id
WHERE r.project_id = @project_id AND r.id = @id;

-- name: ListCIRuns :many
-- ListCIRuns returns up to row_limit of the project's runs, newest first,
-- before the one with the ID before_id, or from the newest for "~", which is
-- after every ID, that every filter that's set selects. The filters read
-- the index ci_runs_list alone, from before_id on.
SELECT sqlc.embed(r), c.name AS connection_name, c.forge
FROM ci_runs AS r
JOIN ci_connections AS c ON c.project_id = r.project_id AND c.id = r.connection_id
WHERE r.project_id = @project_id AND r.id IN (
    SELECT f.id FROM ci_runs AS f
    WHERE f.project_id = @project_id
      AND f.id < @before_id
      AND (sqlc.narg('status') IS NULL OR f.status = sqlc.narg('status'))
      AND (sqlc.narg('result') IS NULL OR f.result = sqlc.narg('result'))
      AND (sqlc.narg('connection_id') IS NULL OR f.connection_id = sqlc.narg('connection_id'))
      AND (sqlc.narg('forge') IS NULL OR f.connection_id IN (
          SELECT fc.id FROM ci_connections AS fc
          WHERE fc.project_id = @project_id AND fc.forge = sqlc.narg('forge')))
      AND (sqlc.narg('since') IS NULL OR f.created_at >= sqlc.narg('since'))
      AND (sqlc.narg('until') IS NULL OR f.created_at < sqlc.narg('until'))
      AND (sqlc.narg('repository') IS NULL OR instr(lower(f.repository), lower(sqlc.narg('repository'))) > 0)
    ORDER BY f.id DESC
    LIMIT @row_limit)
ORDER BY r.id DESC;

-- name: GetCIJobOfForge :one
-- GetCIJobOfForge returns the attempt of the run's job with the forge's ID.
SELECT * FROM ci_jobs
WHERE project_id = @project_id AND run_id = @run_id AND forge_job_id = @forge_job_id AND attempt = @attempt;

-- name: LatestCIJobAttempt :one
-- LatestCIJobAttempt returns the latest attempt of the run's job that's
-- stored, or 0.
SELECT CAST(coalesce(max(attempt), 0) AS INTEGER) FROM ci_jobs
WHERE project_id = @project_id AND run_id = @run_id AND job_key = @job_key;

-- name: SupersedeCIJobs :exec
-- SupersedeCIJobs marks the attempts of the run's job before the one.
UPDATE ci_jobs SET superseded = 1
WHERE project_id = @project_id AND run_id = @run_id AND job_key = @job_key AND attempt < @attempt AND superseded = 0;

-- name: CreateCIJob :exec
-- CreateCIJob stores an attempt of a job that a delivery told of first.
INSERT INTO ci_jobs (id, project_id, run_id, forge_job_id, job_key, attempt, superseded, name, labels, runner, url,
                     status, result, queued_at, started_at, ended_at, times_approximate, steps, created_at, updated_at)
VALUES (@id, @project_id, @run_id, @forge_job_id, @job_key, @attempt, @superseded, @name, @labels,
        sqlc.narg('runner'), @url, @status, sqlc.narg('result'), sqlc.narg('queued_at'), sqlc.narg('started_at'),
        sqlc.narg('ended_at'), @times_approximate, @steps, @now, @now);

-- name: UpdateCIJob :exec
-- UpdateCIJob stores what a delivery changed of the attempt of a job.
UPDATE ci_jobs
SET labels            = @labels,
    runner            = sqlc.narg('runner'),
    url               = @url,
    status            = @status,
    result            = sqlc.narg('result'),
    queued_at         = sqlc.narg('queued_at'),
    started_at        = sqlc.narg('started_at'),
    ended_at          = sqlc.narg('ended_at'),
    steps             = @steps,
    updated_at        = @updated_at
WHERE project_id = @project_id AND id = @id;

-- name: ListCIJobs :many
-- ListCIJobs returns up to row_limit of the run's jobs, in the order that
-- they came, the current ones before the attempts that later ones replaced,
-- after the one with after_superseded and after_id.
SELECT * FROM ci_jobs
WHERE project_id = @project_id AND run_id = @run_id
  AND (superseded, id) > (CAST(@after_superseded AS INTEGER), CAST(@after_id AS TEXT))
ORDER BY superseded, id
LIMIT @row_limit;

-- name: LoseCIRuns :many
-- LoseCIRuns marks up to row_limit of the runs that haven't ended, and that
-- no delivery has told of since the time, as unknown, and returns them. A
-- later delivery about one counts it again.
-- unscoped: the master's sweep reads the runs of every project.
UPDATE ci_runs SET status = 'unknown'
WHERE id IN (
    SELECT old.id FROM ci_runs AS old
    WHERE old.status IN ('waiting', 'running') AND old.updated_at < @before
    ORDER BY old.updated_at
    LIMIT @row_limit)
RETURNING id, project_id;

-- name: DeleteOldCIRuns :execrows
-- DeleteOldCIRuns deletes up to row_limit of the runs that no delivery has
-- told of since the time, with their jobs, the oldest first.
-- unscoped: retention deletes the old runs of every project.
DELETE FROM ci_runs
WHERE id IN (
    SELECT old.id FROM ci_runs AS old
    WHERE old.updated_at < @before
    ORDER BY old.updated_at
    LIMIT @row_limit);
