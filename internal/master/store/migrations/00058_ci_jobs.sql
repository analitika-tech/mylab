-- CI jobs (DESIGN §8.1, P46): the jobs of GitHub's and Forgejo's workflows
-- that a bare-metal project's connections receive, by the forges' signed
-- webhooks. They go with their connection, and with their project, and
-- otherwise 30 days after the last delivery about their run.
--
-- ci_connections: a project's connections, each the webhook of one forge.
--   id                    the connection's ID, which its webhook's URL names
--   project_id            its project
--   name                  its name in the project, for people
--   forge                 github or forgejo
--   forge_url             the forge's address: links go only there
--   webhook_secret        what the forge signs with, sealed with the
--                         project's DEK for this row and column. Shown
--                         once, when it's made
--   secret_set_at         when the secret was made
--   last_delivery_at      when the last delivery with a valid signature
--   last_delivery_event   came, whatever its event; NULL before the first.
--                         last_job_at is the last one that told of a job
--   last_job_at           or a run
--   last_problem_at       when a delivery was last refused, or couldn't be
--   last_problem          used, and why, a code; NULL when none was since
--                         the secret was made
--   created_at, created_by, updated_at, updated_by
--
-- ci_runs: a workflow run, one row for all of its attempts.
--   forge_run_id          the forge's ID of the run, unique in the forge
--   repository, workflow, branch, event, url
--                         as the forge sent them, bounded; empty for what
--                         it didn't
--   attempt               the latest attempt that a delivery told of
--   forge_status          what the forge said of that attempt as a whole,
--   forge_result          GitHub's workflow_run, NULL without it
--   forge_ended_at
--   status, result        what the master made of it and of the jobs:
--                         unknown once no delivery has told of a run that
--                         hasn't ended for a day
--   jobs_total, jobs_done the current jobs: each one's latest attempt
--   started_at, ended_at  the first start and the last end of the latest
--                         attempt's jobs
--   times_approximate     1 when these are when deliveries came, since the
--                         forge sends no times
--   created_at            when the first delivery about it came
--   updated_at            when the last one did, which retention counts from
--
-- ci_jobs: a job of a run, one row for each attempt.
--   forge_job_id          the forge's ID of the job: GitHub gives each
--                         attempt its own, Forgejo keeps it
--   job_key               what a job keeps over its attempts: GitHub's
--                         name, Forgejo's ID
--   superseded            1 once a later attempt of the job came
--   labels, steps         JSON arrays: the labels that it asked for, and
--                         its steps where the forge sends them
--   runner                the runner's name; NULL where the forge doesn't
--                         say, as Forgejo
--   status                blocked, waiting, running or completed: it never
--                         goes back
--   queued_at, started_at, ended_at, times_approximate
--                         as the run's; NULL for what's unknown

-- +goose Up
CREATE TABLE ci_connections (
    id                  TEXT    NOT NULL PRIMARY KEY,
    project_id          TEXT    NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    name                TEXT    NOT NULL CHECK (length(name) BETWEEN 1 AND 100),
    forge               TEXT    NOT NULL CHECK (forge IN ('github', 'forgejo')),
    forge_url           TEXT    NOT NULL CHECK (length(forge_url) BETWEEN 1 AND 2048),
    webhook_secret      BLOB    NOT NULL,
    secret_set_at       INTEGER NOT NULL,
    last_delivery_at    INTEGER,
    last_delivery_event TEXT    CHECK (length(last_delivery_event) <= 64),
    last_job_at         INTEGER,
    last_problem_at     INTEGER,
    last_problem        TEXT    CHECK (length(last_problem) <= 64),
    created_at          INTEGER NOT NULL,
    created_by          TEXT    NOT NULL REFERENCES users (id),
    updated_at          INTEGER NOT NULL,
    updated_by          TEXT    NOT NULL REFERENCES users (id),
    UNIQUE (project_id, name),
    CHECK ((last_problem_at IS NULL) = (last_problem IS NULL))
) STRICT;

CREATE TABLE ci_runs (
    id                TEXT    NOT NULL PRIMARY KEY,
    project_id        TEXT    NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    connection_id     TEXT    NOT NULL REFERENCES ci_connections (id) ON DELETE CASCADE,
    forge_run_id      TEXT    NOT NULL CHECK (length(forge_run_id) BETWEEN 1 AND 32),
    repository        TEXT    NOT NULL CHECK (length(repository) BETWEEN 1 AND 255),
    workflow          TEXT    NOT NULL CHECK (length(workflow) <= 255),
    branch            TEXT    NOT NULL CHECK (length(branch) <= 255),
    event             TEXT    NOT NULL CHECK (length(event) <= 64),
    url               TEXT    NOT NULL CHECK (length(url) <= 2048),
    attempt           INTEGER NOT NULL CHECK (attempt >= 1),
    forge_status      TEXT    CHECK (forge_status IN ('waiting', 'running', 'completed')),
    forge_result      TEXT,
    forge_ended_at    INTEGER,
    status            TEXT    NOT NULL CHECK (status IN ('waiting', 'running', 'completed', 'unknown')),
    result            TEXT    CHECK (result IN ('success', 'failure', 'cancelled', 'skipped', 'timed_out', 'other')),
    jobs_total        INTEGER NOT NULL DEFAULT 0,
    jobs_done         INTEGER NOT NULL DEFAULT 0,
    started_at        INTEGER,
    ended_at          INTEGER,
    times_approximate INTEGER NOT NULL DEFAULT 0 CHECK (times_approximate IN (0, 1)),
    created_at        INTEGER NOT NULL,
    updated_at        INTEGER NOT NULL,
    UNIQUE (connection_id, forge_run_id),
    CHECK ((status = 'completed') = (result IS NOT NULL))
) STRICT;

-- The list, newest first, with every filter: it holds all that they read,
-- so that a filter that few runs pass reads no other row of the table.
CREATE INDEX ci_runs_list ON ci_runs (project_id, id, status, result, connection_id, created_at, repository);
-- What retention deletes, and what no delivery has told of for a day.
CREATE INDEX ci_runs_updated ON ci_runs (updated_at);
CREATE INDEX ci_runs_open ON ci_runs (updated_at) WHERE status IN ('waiting', 'running');

CREATE TABLE ci_jobs (
    id                TEXT    NOT NULL PRIMARY KEY,
    project_id        TEXT    NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    run_id            TEXT    NOT NULL REFERENCES ci_runs (id) ON DELETE CASCADE,
    forge_job_id      TEXT    NOT NULL CHECK (length(forge_job_id) BETWEEN 1 AND 32),
    job_key           TEXT    NOT NULL CHECK (length(job_key) BETWEEN 1 AND 255),
    attempt           INTEGER NOT NULL CHECK (attempt >= 1),
    superseded        INTEGER NOT NULL DEFAULT 0 CHECK (superseded IN (0, 1)),
    name              TEXT    NOT NULL CHECK (length(name) <= 255),
    labels            TEXT    NOT NULL DEFAULT '[]' CHECK (json_valid(labels) AND json_type(labels) = 'array'),
    runner            TEXT    CHECK (length(runner) <= 255),
    url               TEXT    NOT NULL CHECK (length(url) <= 2048),
    status            TEXT    NOT NULL CHECK (status IN ('blocked', 'waiting', 'running', 'completed')),
    result            TEXT    CHECK (result IN ('success', 'failure', 'cancelled', 'skipped', 'timed_out', 'other')),
    queued_at         INTEGER,
    started_at        INTEGER,
    ended_at          INTEGER,
    times_approximate INTEGER NOT NULL DEFAULT 0 CHECK (times_approximate IN (0, 1)),
    steps             TEXT    NOT NULL DEFAULT '[]' CHECK (json_valid(steps) AND json_type(steps) = 'array'),
    created_at        INTEGER NOT NULL,
    updated_at        INTEGER NOT NULL,
    UNIQUE (run_id, forge_job_id, attempt),
    CHECK ((status = 'completed') = (result IS NOT NULL))
) STRICT;

-- A run's jobs, the current ones first, and the project's deletion.
CREATE INDEX ci_jobs_run ON ci_jobs (project_id, run_id, superseded, id);
