-- Stacks (DESIGN §8, §11, DEP-01): each project's stacks, their revisions,
-- which are never changed, and their deployments, one record per attempt,
-- with their output. Nothing here holds observed cluster state: health,
-- services, tasks or logs come from live queries.
--
-- stacks: the projects' stacks, by name, which is the stack's namespace in
-- the cluster, and never changes.
--   id           the stack's ID
--   project_id   the project, whose stacks are removed with it
--   name         unique in the project: lower-case letters, digits and
--                hyphens, from 1 to 24 characters, starting and ending
--                with a letter or a digit
--   description  free text; empty for none
--   created_at   when the stack was created, and by whom
--   created_by
--   updated_at   when it, or its revisions, last changed, and by whom
--   updated_by
--
-- stack_revisions: the stacks' revisions, which are immutable: a trigger
-- refuses every update. The highest number is the stack's desired state.
--   id                the revision's ID
--   project_id        the stack's project
--   stack_id          the stack, whose revisions are removed with it
--   number            from 1, one more than the stack's highest
--   description       free text; empty for none
--   content_type      application/compose+yaml (DESIGN §11)
--   content           the definition, at most 256 KiB, not encrypted: its
--                     ${NAME} references stay unresolved, and secrets
--                     belong in variables
--   content_hash      the SHA-256 of the content, in lower-case hex
--   source            api, or restore for a copy of an older revision;
--                     cli (LATER-02) and git (LATER-03) are reserved
--   source_reference  where a cli or git revision came from; NULL for now
--   restored_from     the number of the revision that a restore copied;
--                     NULL unless source is restore
--   created_at        when the revision was created, and by whom
--   created_by
--
-- stack_deployments: the stacks' deployments, one record per attempt, a
-- deploy of a revision or a remove of the stack (P21), at most one of each
-- stack queued or running at a time (P22).
--   id               the deployment's ID
--   project_id       the stack's project
--   stack_id         the stack, whose deployments are removed with it
--   action           deploy or remove
--   revision_id      the revision that a deploy applies, of the same
--                    stack; NULL for a remove, which applies none
--   status           queued, running, succeeded, failed or cancelled
--   trigger          api; cli (LATER-02) and gitops (LATER-03) are reserved
--   worker_id        the worker that ran it, a reference kept as history
--                    (DESIGN §8), of the stack's project, which the service
--                    checks: NULL until a worker has it, and once the
--                    worker's record is deleted
--   variables_used   the variables that it used, a JSON array of {name,
--                    version, secret}: never their values
--   timeout_seconds  how long it may take
--   output_bytes     the size of the stored output, in bytes
--   output_truncated 1 once the stored output reached its cap; else 0
--   created_at       when it was created, and by whom
--   created_by
--   started_at       when it reached a worker; NULL until then
--   finished_at      when it finished; NULL while it's queued or running
--   cancelled_by     the user who cancelled it, if anyone did
-- There's no error, exit code or last-deployed revision: a failed
-- deployment explains itself in its output.
--
-- deployment_output: the deployments' output, in ordered chunks.
--   project_id     the deployment's project
--   deployment_id  the deployment, whose output is removed with it
--   seq            the chunk's number, from 1, as the output events have
--   text           the chunk: valid UTF-8, at most 64 KiB
--
-- A daily job deletes the finished deployments older than
-- MYLAB_RUN_RETENTION, with their output, but keeps each stack's most
-- recent started deployment, which says whether the stack may be deployed.

-- +goose Up
CREATE TABLE stacks (
    id          TEXT    NOT NULL PRIMARY KEY,
    project_id  TEXT    NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    name        TEXT    NOT NULL CHECK (length(name) BETWEEN 1 AND 24
                                        AND NOT name GLOB '*[^a-z0-9-]*'
                                        AND NOT name GLOB '-*' AND NOT name GLOB '*-'),
    description TEXT    NOT NULL DEFAULT '',
    created_at  INTEGER NOT NULL,
    created_by  TEXT    NOT NULL REFERENCES users (id),
    updated_at  INTEGER NOT NULL,
    updated_by  TEXT    NOT NULL REFERENCES users (id),
    UNIQUE (project_id, name),
    -- The parent key of the revisions and the deployments.
    UNIQUE (project_id, id)
) STRICT;

CREATE TABLE stack_revisions (
    id               TEXT    NOT NULL PRIMARY KEY,
    project_id       TEXT    NOT NULL,
    stack_id         TEXT    NOT NULL,
    number           INTEGER NOT NULL CHECK (number >= 1),
    description      TEXT    NOT NULL DEFAULT '',
    content_type     TEXT    NOT NULL CHECK (content_type = 'application/compose+yaml'),
    content          TEXT    NOT NULL CHECK (length(CAST(content AS BLOB)) <= 262144),
    content_hash     TEXT    NOT NULL CHECK (length(content_hash) = 64 AND NOT content_hash GLOB '*[^0-9a-f]*'),
    source           TEXT    NOT NULL CHECK (source IN ('api', 'restore', 'cli', 'git')),
    source_reference TEXT,
    restored_from    INTEGER CHECK (restored_from >= 1),
    created_at       INTEGER NOT NULL,
    created_by       TEXT    NOT NULL REFERENCES users (id),
    -- A restore names the revision that it copied, and only a restore.
    CHECK ((source = 'restore') = (restored_from IS NOT NULL)),
    -- Also the index of a stack's revisions, newest first.
    UNIQUE (stack_id, number),
    -- The parent key of the deployments' revisions, of their stack.
    UNIQUE (stack_id, id),
    FOREIGN KEY (project_id, stack_id) REFERENCES stacks (project_id, id) ON DELETE CASCADE
) STRICT;

-- +goose StatementBegin
CREATE TRIGGER stack_revisions_immutable BEFORE UPDATE ON stack_revisions
BEGIN
    SELECT RAISE(ABORT, 'stack revisions are immutable');
END;
-- +goose StatementEnd

CREATE TABLE stack_deployments (
    id               TEXT    NOT NULL PRIMARY KEY,
    project_id       TEXT    NOT NULL,
    stack_id         TEXT    NOT NULL,
    action           TEXT    NOT NULL CHECK (action IN ('deploy', 'remove')),
    revision_id      TEXT,
    status           TEXT    NOT NULL CHECK (status IN ('queued', 'running', 'succeeded', 'failed', 'cancelled')),
    trigger          TEXT    NOT NULL CHECK (trigger IN ('api', 'cli', 'gitops')),
    worker_id        TEXT    REFERENCES workers (id) ON DELETE SET NULL,
    variables_used   TEXT    NOT NULL DEFAULT '[]' CHECK (json_valid(variables_used)
                                                          AND json_type(variables_used) = 'array'),
    timeout_seconds  INTEGER NOT NULL CHECK (timeout_seconds >= 1),
    output_bytes     INTEGER NOT NULL DEFAULT 0 CHECK (output_bytes >= 0),
    output_truncated INTEGER NOT NULL DEFAULT 0 CHECK (output_truncated IN (0, 1)),
    created_at       INTEGER NOT NULL,
    created_by       TEXT    NOT NULL REFERENCES users (id),
    started_at       INTEGER,
    finished_at      INTEGER,
    cancelled_by     TEXT    REFERENCES users (id),
    -- A deploy applies a revision, and a remove none.
    CHECK ((action = 'deploy') = (revision_id IS NOT NULL)),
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

-- At most one deployment of a stack is queued or running (P22), however
-- many start at once.
CREATE UNIQUE INDEX stack_deployments_active ON stack_deployments (stack_id) WHERE status IN ('queued', 'running');
-- A stack's most recent started deployment, which says whether it may be
-- deployed, and its history.
CREATE INDEX stack_deployments_started ON stack_deployments (stack_id, started_at) WHERE started_at IS NOT NULL;
-- The retention job deletes by the time a deployment finished.
CREATE INDEX stack_deployments_finished_at ON stack_deployments (finished_at) WHERE finished_at IS NOT NULL;
-- The foreign keys look up a worker's and a revision's deployments when
-- they're deleted.
CREATE INDEX stack_deployments_worker ON stack_deployments (worker_id) WHERE worker_id IS NOT NULL;
CREATE INDEX stack_deployments_revision ON stack_deployments (stack_id, revision_id) WHERE revision_id IS NOT NULL;

CREATE TABLE deployment_output (
    project_id    TEXT    NOT NULL,
    deployment_id TEXT    NOT NULL,
    seq           INTEGER NOT NULL CHECK (seq >= 1),
    text          TEXT    NOT NULL CHECK (length(CAST(text AS BLOB)) <= 65536),
    PRIMARY KEY (project_id, deployment_id, seq),
    FOREIGN KEY (project_id, deployment_id) REFERENCES stack_deployments (project_id, id) ON DELETE CASCADE
) STRICT;

