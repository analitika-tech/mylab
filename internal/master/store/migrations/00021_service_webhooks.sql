-- Service webhooks (DESIGN §8, §6.1, DEP-07): the secret URLs that update a
-- service to the image that its tag names now, and the refreshes that they
-- and the API start, in the stacks' deployments.
--
-- webhook_tokens: the projects' webhook tokens, at most one per service
-- name in a project. A token belongs to the service, not to its creator:
-- it ends only when it's revoked or rotated, which deletes it, or with its
-- project.
--   id            the token's ID
--   project_id    the project, whose tokens are removed with it
--   service_name  the service's name, such as hello_web, never its ID,
--                 which Swarm changes when a stack is deployed again
--   token_hash    the SHA-256 of the mlh_ token, in lower-case hex: never
--                 the token, which its URL shows once
--   created_at    when it was created, or rotated, and by whom
--   created_by
--   last_used_at  when a trigger last used it, from which IP address, and
--   last_used_ip  its outcome, started, queued or ignored, with why for
--   last_outcome  ignored
--   last_reason
--
-- stack_deployments gains the action refresh, which names a service and no
-- revision, and the trigger webhook, of a refresh that a webhook started,
-- whose creator is the master: created_by is NULL then, and only then.
--   service_name  the service that a refresh updates; NULL otherwise
--
-- SQLite can't change a table's checks, so the migration rebuilds it, with
-- the foreign keys off, as SQLite's documentation says: deployment_output,
-- which references it, keeps its rows, and the checks of the foreign keys
-- must find nothing before it commits.

-- +goose NO TRANSACTION
-- +goose Up
PRAGMA foreign_keys = OFF;

BEGIN IMMEDIATE;

CREATE TABLE stack_deployments_new (
    id               TEXT    NOT NULL PRIMARY KEY,
    project_id       TEXT    NOT NULL,
    stack_id         TEXT    NOT NULL,
    action           TEXT    NOT NULL CHECK (action IN ('deploy', 'remove', 'refresh')),
    revision_id      TEXT,
    service_name     TEXT    CHECK (length(service_name) BETWEEN 1 AND 63),
    status           TEXT    NOT NULL CHECK (status IN ('queued', 'running', 'succeeded', 'failed', 'cancelled')),
    trigger          TEXT    NOT NULL CHECK (trigger IN ('api', 'cli', 'gitops', 'webhook')),
    worker_id        TEXT    REFERENCES workers (id) ON DELETE SET NULL,
    variables_used   TEXT    NOT NULL DEFAULT '[]' CHECK (json_valid(variables_used)
                                                          AND json_type(variables_used) = 'array'),
    timeout_seconds  INTEGER NOT NULL CHECK (timeout_seconds >= 1),
    output_bytes     INTEGER NOT NULL DEFAULT 0 CHECK (output_bytes >= 0),
    output_truncated INTEGER NOT NULL DEFAULT 0 CHECK (output_truncated IN (0, 1)),
    created_at       INTEGER NOT NULL,
    created_by       TEXT    REFERENCES users (id),
    started_at       INTEGER,
    finished_at      INTEGER,
    cancelled_by     TEXT    REFERENCES users (id),
    -- A deploy applies a revision, and a remove or a refresh none.
    CHECK ((action = 'deploy') = (revision_id IS NOT NULL)),
    -- A refresh names its service, and only a refresh.
    CHECK ((action = 'refresh') = (service_name IS NOT NULL)),
    -- Only a webhook's refresh has no user as its creator.
    CHECK ((trigger = 'webhook') = (created_by IS NULL)),
    CHECK (trigger != 'webhook' OR action = 'refresh'),
    -- A deployment has finished exactly when its status says so, and has
    -- started once it's running.
    CHECK ((status IN ('queued', 'running')) = (finished_at IS NULL)),
    CHECK (status != 'queued' OR started_at IS NULL),
    CHECK (status != 'running' OR started_at IS NOT NULL),
    -- The parent key of the output.
    UNIQUE (project_id, id),
    FOREIGN KEY (project_id, stack_id) REFERENCES stacks (project_id, id) ON DELETE CASCADE,
    -- The revision is the stack's.
    FOREIGN KEY (stack_id, revision_id) REFERENCES stack_revisions (stack_id, id)
) STRICT;

INSERT INTO stack_deployments_new (id, project_id, stack_id, action, revision_id, service_name, status, trigger,
                                   worker_id, variables_used, timeout_seconds, output_bytes, output_truncated,
                                   created_at, created_by, started_at, finished_at, cancelled_by)
SELECT id, project_id, stack_id, action, revision_id, NULL, status, trigger, worker_id, variables_used,
       timeout_seconds, output_bytes, output_truncated, created_at, created_by, started_at, finished_at, cancelled_by
FROM stack_deployments;

DROP TABLE stack_deployments;
ALTER TABLE stack_deployments_new RENAME TO stack_deployments;

-- The indexes of 00019_stacks.sql, as they were.
CREATE UNIQUE INDEX stack_deployments_active ON stack_deployments (stack_id) WHERE status IN ('queued', 'running');
CREATE INDEX stack_deployments_started ON stack_deployments (stack_id, started_at) WHERE started_at IS NOT NULL;
CREATE INDEX stack_deployments_finished_at ON stack_deployments (finished_at) WHERE finished_at IS NOT NULL;
CREATE INDEX stack_deployments_worker ON stack_deployments (worker_id) WHERE worker_id IS NOT NULL;
CREATE INDEX stack_deployments_revision ON stack_deployments (stack_id, revision_id) WHERE revision_id IS NOT NULL;

CREATE TABLE webhook_tokens (
    id           TEXT    NOT NULL PRIMARY KEY,
    project_id   TEXT    NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    service_name TEXT    NOT NULL CHECK (length(service_name) BETWEEN 1 AND 63),
    token_hash   TEXT    NOT NULL UNIQUE CHECK (length(token_hash) = 64),
    created_at   INTEGER NOT NULL,
    created_by   TEXT    NOT NULL REFERENCES users (id),
    last_used_at INTEGER,
    last_used_ip TEXT,
    last_outcome TEXT    CHECK (last_outcome IN ('started', 'queued', 'ignored')),
    last_reason  TEXT,
    -- At most one token per service name in a project.
    UNIQUE (project_id, service_name),
    -- A token that a trigger used has its outcome, and only an ignored
    -- trigger has a reason.
    CHECK ((last_used_at IS NULL) = (last_outcome IS NULL)),
    CHECK ((last_outcome = 'ignored') = (last_reason IS NOT NULL)),
    CHECK (last_outcome IS NOT NULL OR last_reason IS NULL)
) STRICT;

-- The users' foreign key looks up the tokens that a user created.
CREATE INDEX webhook_tokens_created_by ON webhook_tokens (created_by);

-- Every foreign key still holds, since the rebuild changed no row: a
-- violation fails the check below, and the migration with it.
CREATE TEMP TABLE foreign_key_violations (n INTEGER NOT NULL CHECK (n = 0));
INSERT INTO foreign_key_violations SELECT count(*) FROM pragma_foreign_key_check;
DROP TABLE foreign_key_violations;

COMMIT;

PRAGMA foreign_keys = ON;
