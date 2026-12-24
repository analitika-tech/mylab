-- Jobs (DESIGN §8.1, RUN-10, P43): a project's playbook on a schedule. A
-- job is a saved run with a schedule: at the times that its cron expression
-- names, in its time zone, the master starts the run that POST
-- …/playbook-runs would start, with the same body and the same checks, on
-- behalf of its owner. Its runs are ordinary runs. Jobs are a project's
-- only, deleted with it.
--
-- jobs: a project's jobs.
--   id                       the job's ID
--   project_id               its project
--   name                     its name in the project, a DNS label
--   description              Markdown, for people
--   playbook_id              its playbook: the project's, a platform
--   platform_playbook_id     playbook, or a built-in, exactly one. A saved
--   builtin_key              playbook that a job uses can't be deleted
--                            (409 playbook_has_jobs): the foreign keys
--                            refuse it too, but a project's deletion,
--                            which deletes its jobs in the same statement
--   playbook_content_hash    the playbook as the owner approved it: the
--   playbook_version         SHA-256 of its content, and its version, NULL
--                            for a built-in, when the job was created,
--                            changed or resumed. A fire whose playbook's
--                            content differs is refused (playbook_changed):
--                            nothing runs that its owner didn't approve
--   server_ids               the servers that each run targets, a JSON
--                            array of IDs; empty for every server of the
--                            project as it is at each run
--   mode                     run, or check for a dry run
--   extra_vars               the extra vars of each run, a JSON object
--                            sealed with the project's DEK for this row and
--                            column, as a variable's value; NULL for none.
--                            Runs keep only the keys, but a job keeps the
--                            values to run again. Only holders of
--                            jobs.manage read them
--   extra_var_keys           their top-level keys, a JSON array, sorted
--   timeout_seconds          each run's timeout; NULL for the most,
--                            MYLAB_RUN_MAX_DURATION at each run
--   schedule                 a standard 5-field cron expression, or
--                            @hourly, @daily, @weekly, @monthly or @yearly
--   time_zone                an IANA name, in which the schedule runs
--   owner_id                 on whose behalf the runs start: who created
--                            it, or who last changed or resumed it
--   pat_id                   the personal access token with which the owner
--                            did that, or NULL for a session: while it's
--                            revoked or expired, the job pauses with
--                            token_ended (LATER-01)
--   paused_at                when it paused, who paused it, NULL for the
--   paused_by                master, and why: user, permission_lost (its
--   paused_reason            owner no longer holds what it needs) or
--                            token_ended. NULL while it runs
--   next_run_at              when it fires next: NULL while it's paused
--   last_fire_at             when it last fired, and how that went: started
--   last_fire_outcome        a run; waiting, while a run of the same
--   last_fire_run_id         playbook was in flight (RUN-09), which
--   last_fire_error_code     last_fire_run_id names, so the job tries again
--   last_fire_error_message  at the next tick without moving next_run_at;
--                            or refused, with the start's error code and
--                            message. The run ID is history: retention
--                            deletes runs
--   created_at, created_by   when it was created, and by whom
--   updated_at, updated_by   when it last changed, and by whom: the master
--                            pausing it doesn't change them
--
-- A project has 50 jobs at most, which the service checks.
--
-- playbook_runs gains job_id: the job that started the run, at its time or
-- by Run now; NULL for a run that a person or CI started. It's history, and
-- a job's deletion clears it (DESIGN §8).
--
-- jobs.read and jobs.manage are new permissions of the catalog (RBAC-08):
-- seeding gave the seeded roles their permissions once, so a database that
-- was seeded before has them without these. A seeded viewer, operator and
-- maintainer get jobs.read while they hold playbook_runs.read, and a seeded
-- maintainer gets jobs.manage while it holds both playbook_runs.execute and
-- playbooks.create: an admin who took runs away from a role keeps that
-- choice.

-- +goose Up
CREATE TABLE jobs (
    id                      TEXT    NOT NULL PRIMARY KEY,
    project_id              TEXT    NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    name                    TEXT    NOT NULL CHECK (length(name) BETWEEN 1 AND 63),
    description             TEXT    NOT NULL DEFAULT '' CHECK (length(description) <= 10000),
    playbook_id             TEXT    REFERENCES playbooks (id),
    platform_playbook_id    TEXT    REFERENCES platform_playbooks (id),
    builtin_key             TEXT    CHECK (length(builtin_key) BETWEEN 1 AND 100),
    playbook_content_hash   TEXT    NOT NULL CHECK (length(playbook_content_hash) = 64
                                                    AND NOT playbook_content_hash GLOB '*[^0-9a-f]*'),
    playbook_version        INTEGER CHECK (playbook_version >= 1),
    server_ids              TEXT    NOT NULL DEFAULT '[]' CHECK (json_valid(server_ids) AND json_type(server_ids) = 'array'),
    mode                    TEXT    NOT NULL CHECK (mode IN ('run', 'check')),
    extra_vars              BLOB,
    extra_var_keys          TEXT    NOT NULL DEFAULT '[]' CHECK (json_valid(extra_var_keys)
                                                                 AND json_type(extra_var_keys) = 'array'),
    timeout_seconds         INTEGER CHECK (timeout_seconds >= 60),
    schedule                TEXT    NOT NULL CHECK (length(schedule) BETWEEN 1 AND 200),
    time_zone               TEXT    NOT NULL CHECK (length(time_zone) BETWEEN 1 AND 100),
    owner_id                TEXT    NOT NULL REFERENCES users (id),
    pat_id                  TEXT,
    paused_at               INTEGER,
    paused_by               TEXT,
    paused_reason           TEXT    CHECK (paused_reason IN ('user', 'permission_lost', 'token_ended')),
    next_run_at             INTEGER,
    last_fire_at            INTEGER,
    last_fire_outcome       TEXT    CHECK (last_fire_outcome IN ('started', 'waiting', 'refused')),
    last_fire_run_id        TEXT,
    last_fire_error_code    TEXT    CHECK (length(last_fire_error_code) <= 100),
    last_fire_error_message TEXT    CHECK (length(last_fire_error_message) <= 1024),
    created_at              INTEGER NOT NULL,
    created_by              TEXT    NOT NULL REFERENCES users (id),
    updated_at              INTEGER NOT NULL,
    updated_by              TEXT    NOT NULL REFERENCES users (id),
    UNIQUE (project_id, name),
    CHECK ((playbook_id IS NOT NULL) + (platform_playbook_id IS NOT NULL) + (builtin_key IS NOT NULL) = 1),
    CHECK ((builtin_key IS NULL) = (playbook_version IS NOT NULL)),
    -- Paused, with its time and reason, a user's pause by them, and without
    -- a next run; or running, with a next run.
    CHECK ((paused_at IS NULL) = (paused_reason IS NULL)),
    CHECK ((paused_reason = 'user') IS (paused_by IS NOT NULL) OR paused_reason IS NULL),
    CHECK (paused_by IS NULL OR paused_at IS NOT NULL),
    CHECK ((paused_at IS NULL) = (next_run_at IS NOT NULL)),
    CHECK ((last_fire_at IS NULL) = (last_fire_outcome IS NULL)),
    CHECK ((last_fire_outcome = 'refused') IS (last_fire_error_code IS NOT NULL) OR last_fire_outcome IS NULL),
    CHECK ((last_fire_error_code IS NULL) = (last_fire_error_message IS NULL)),
    CHECK (last_fire_outcome IS NOT 'started' OR last_fire_run_id IS NOT NULL)
) STRICT;

-- The jobs that are due, which the master's loop claims.
CREATE INDEX jobs_due ON jobs (next_run_at) WHERE next_run_at IS NOT NULL;
-- The jobs of a playbook, which keep it from being deleted, and the
-- foreign keys.
CREATE INDEX jobs_playbook ON jobs (playbook_id) WHERE playbook_id IS NOT NULL;
CREATE INDEX jobs_platform_playbook ON jobs (platform_playbook_id) WHERE platform_playbook_id IS NOT NULL;

ALTER TABLE playbook_runs ADD COLUMN job_id TEXT REFERENCES jobs (id) ON DELETE SET NULL;

-- The runs of a job: its list, and the foreign key.
CREATE INDEX playbook_runs_job ON playbook_runs (job_id) WHERE job_id IS NOT NULL;

WITH grants (role, permission, counterpart) AS (
    VALUES
        ('viewer',     'jobs.read',   'playbook_runs.read'),
        ('operator',   'jobs.read',   'playbook_runs.read'),
        ('maintainer', 'jobs.read',   'playbook_runs.read'),
        ('maintainer', 'jobs.manage', 'playbook_runs.execute')
)
INSERT INTO role_permissions (role_id, permission)
SELECT r.id, g.permission
FROM grants AS g
JOIN roles AS r ON r.name = g.role AND r.kind = 'seeded' AND r.scope = 'project'
WHERE EXISTS (SELECT 1 FROM role_permissions AS p WHERE p.role_id = r.id AND p.permission = g.counterpart)
  AND (g.permission <> 'jobs.manage'
       OR EXISTS (SELECT 1 FROM role_permissions AS p WHERE p.role_id = r.id AND p.permission = 'playbooks.create'))
  AND NOT EXISTS (SELECT 1 FROM role_permissions AS p WHERE p.role_id = r.id AND p.permission = g.permission);
