-- The deployments of resources (DESIGN §8.1, K8S-06): stack_deployments
-- holds a resource's deployments as it holds a stack's, through the same
-- output, events, cancel and retention, so that P/deployments/{id} serves
-- either.
--
-- stack_deployments: each deployment names its stack or its resource,
-- exactly one of them.
--   stack_id     the stack, for a Swarm project's deployment; NULL for a
--                resource's
--   resource_id  the resource, for a Kubernetes project's deployment;
--                NULL for a stack's
--   revision_id  the revision that a deploy applies: the stack's, in
--                stack_revisions, or the resource's, in
--                resource_revisions, whichever the deployment names. Two
--                foreign keys check it, each of which holds only when its
--                parent's column is set
-- A resource's deployment is a deploy or a remove, never a refresh, which
-- is a Swarm service's (DEP-07). At most one of a resource's deployments is
-- queued or running, as of a stack's (P22).
--
-- resources gains:
--   deployed_kinds  the kinds, {group, kind}, that the resource's deploys
--                   may have left in the cluster, as JSON, sorted:
--                   ApplySet's contains-group-kinds. A deploy adds its
--                   revision's kinds when it's created, before anything
--                   reaches the cluster, so that pruning lists only those;
--                   an undeploy that succeeds clears them, but the PVCs'
--                   when it keeps them
--
-- SQLite can't change a table's checks, so the migration rebuilds
-- stack_deployments as 00021_service_webhooks.sql did, with the foreign
-- keys off: deployment_output, which references it, keeps its rows, and
-- the checks of the foreign keys must find nothing before it commits.

-- +goose NO TRANSACTION
-- +goose Up
PRAGMA foreign_keys = OFF;

BEGIN IMMEDIATE;

-- The parent key of a resource deployment's revision: the revision is the
-- resource's.
CREATE UNIQUE INDEX resource_revisions_parent ON resource_revisions (resource_id, id);

ALTER TABLE resources ADD COLUMN deployed_kinds TEXT NOT NULL DEFAULT '[]'
    CHECK (json_valid(deployed_kinds) AND json_type(deployed_kinds) = 'array');

CREATE TABLE stack_deployments_new (
    id               TEXT    NOT NULL PRIMARY KEY,
    project_id       TEXT    NOT NULL,
    stack_id         TEXT,
    resource_id      TEXT,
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
    -- A deployment names its stack or its resource, exactly one.
    CHECK ((stack_id IS NULL) != (resource_id IS NULL)),
    -- A resource's is a deploy or a remove.
    CHECK (resource_id IS NULL OR action IN ('deploy', 'remove')),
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
    FOREIGN KEY (project_id, resource_id) REFERENCES resources (project_id, id) ON DELETE CASCADE,
    -- The revision is the stack's, or the resource's.
    FOREIGN KEY (stack_id, revision_id) REFERENCES stack_revisions (stack_id, id),
    FOREIGN KEY (resource_id, revision_id) REFERENCES resource_revisions (resource_id, id)
) STRICT;

INSERT INTO stack_deployments_new (id, project_id, stack_id, resource_id, action, revision_id, service_name, status,
                                   trigger, worker_id, variables_used, timeout_seconds, output_bytes,
                                   output_truncated, created_at, created_by, started_at, finished_at, cancelled_by)
SELECT id, project_id, stack_id, NULL, action, revision_id, service_name, status, trigger, worker_id, variables_used,
       timeout_seconds, output_bytes, output_truncated, created_at, created_by, started_at, finished_at, cancelled_by
FROM stack_deployments;

DROP TABLE stack_deployments;
ALTER TABLE stack_deployments_new RENAME TO stack_deployments;

-- The indexes of 00021_service_webhooks.sql, as they were.
CREATE UNIQUE INDEX stack_deployments_active ON stack_deployments (stack_id) WHERE status IN ('queued', 'running');
CREATE INDEX stack_deployments_started ON stack_deployments (stack_id, started_at) WHERE started_at IS NOT NULL;
CREATE INDEX stack_deployments_finished_at ON stack_deployments (finished_at) WHERE finished_at IS NOT NULL;
CREATE INDEX stack_deployments_worker ON stack_deployments (worker_id) WHERE worker_id IS NOT NULL;
CREATE INDEX stack_deployments_revision ON stack_deployments (stack_id, revision_id) WHERE revision_id IS NOT NULL;

-- A resource's: one active deployment at most (P22), its history, which
-- also serves the resources' foreign key, and its revisions'.
CREATE UNIQUE INDEX stack_deployments_resource_active ON stack_deployments (resource_id)
    WHERE status IN ('queued', 'running');
CREATE INDEX stack_deployments_resource ON stack_deployments (resource_id, started_at);
CREATE INDEX stack_deployments_resource_revision ON stack_deployments (resource_id, revision_id)
    WHERE revision_id IS NOT NULL;

-- Every foreign key still holds, since the rebuild changed no row: a
-- violation fails the check below, and the migration with it.
CREATE TEMP TABLE foreign_key_violations (n INTEGER NOT NULL CHECK (n = 0));
INSERT INTO foreign_key_violations SELECT count(*) FROM pragma_foreign_key_check;
DROP TABLE foreign_key_violations;

COMMIT;

PRAGMA foreign_keys = ON;
