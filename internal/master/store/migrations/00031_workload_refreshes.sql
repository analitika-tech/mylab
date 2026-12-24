-- The refreshes and webhooks of a Kubernetes project's workloads (DESIGN
-- §8.1, K8S-09): a resource's deployment may be a refresh of one of its
-- workloads, as a stack's may be of one of its services (DEP-07), and a
-- webhook targets a Swarm service, by its name, or a workload, by its
-- namespace, kind and name.
--
-- stack_deployments gains:
--   workload_namespace  the workload that a resource's refresh pins to
--   workload_kind       its images' digests: its namespace, its kind,
--   workload_name       deployment, statefulset or daemonset, and its
--                       name; NULL for any other deployment
-- A stack's refresh names its service, a resource's its workload, and no
-- other deployment either. A resource's deployment is a deploy, a remove,
-- or a refresh.
--
-- webhook_tokens: a token targets a Swarm service, by service_name, or a
-- workload, by namespace, workload_kind and workload_name, exactly one, by
-- a check, each at most once per project, by a partial unique index. A
-- workload's token outlives the workload, as a service's outlives the
-- service.
--
-- SQLite can't change a table's checks or its columns' nullability, so the
-- migration rebuilds both tables as 00029_resource_deployments.sql did,
-- with the foreign keys off: deployment_output references stack_deployments
-- and keeps its rows, and the checks of the foreign keys must find nothing
-- before it commits.

-- +goose NO TRANSACTION
-- +goose Up
PRAGMA foreign_keys = OFF;

BEGIN IMMEDIATE;

CREATE TABLE stack_deployments_new (
    id                 TEXT    NOT NULL PRIMARY KEY,
    project_id         TEXT    NOT NULL,
    stack_id           TEXT,
    resource_id        TEXT,
    action             TEXT    NOT NULL CHECK (action IN ('deploy', 'remove', 'refresh')),
    revision_id        TEXT,
    service_name       TEXT    CHECK (length(service_name) BETWEEN 1 AND 63),
    workload_namespace TEXT    CHECK (length(workload_namespace) BETWEEN 1 AND 63),
    workload_kind      TEXT    CHECK (workload_kind IN ('deployment', 'statefulset', 'daemonset')),
    workload_name      TEXT    CHECK (length(workload_name) BETWEEN 1 AND 253),
    status             TEXT    NOT NULL CHECK (status IN ('queued', 'running', 'succeeded', 'failed', 'cancelled')),
    trigger            TEXT    NOT NULL CHECK (trigger IN ('api', 'cli', 'gitops', 'webhook')),
    worker_id          TEXT    REFERENCES workers (id) ON DELETE SET NULL,
    variables_used     TEXT    NOT NULL DEFAULT '[]' CHECK (json_valid(variables_used)
                                                            AND json_type(variables_used) = 'array'),
    timeout_seconds    INTEGER NOT NULL CHECK (timeout_seconds >= 1),
    output_bytes       INTEGER NOT NULL DEFAULT 0 CHECK (output_bytes >= 0),
    output_truncated   INTEGER NOT NULL DEFAULT 0 CHECK (output_truncated IN (0, 1)),
    created_at         INTEGER NOT NULL,
    created_by         TEXT    REFERENCES users (id),
    started_at         INTEGER,
    finished_at        INTEGER,
    cancelled_by       TEXT    REFERENCES users (id),
    -- A deployment names its stack or its resource, exactly one.
    CHECK ((stack_id IS NULL) != (resource_id IS NULL)),
    -- A deploy applies a revision, and a remove or a refresh none.
    CHECK ((action = 'deploy') = (revision_id IS NOT NULL)),
    -- A stack's refresh names its service, a resource's its workload, all
    -- of it, and no other deployment either.
    CHECK ((action = 'refresh' AND stack_id IS NOT NULL) = (service_name IS NOT NULL)),
    CHECK ((action = 'refresh' AND resource_id IS NOT NULL) = (workload_name IS NOT NULL)),
    CHECK ((workload_name IS NULL) = (workload_namespace IS NULL) AND (workload_name IS NULL) = (workload_kind IS NULL)),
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
SELECT id, project_id, stack_id, resource_id, action, revision_id, service_name, status, trigger, worker_id,
       variables_used, timeout_seconds, output_bytes, output_truncated, created_at, created_by, started_at,
       finished_at, cancelled_by
FROM stack_deployments;

DROP TABLE stack_deployments;
ALTER TABLE stack_deployments_new RENAME TO stack_deployments;

-- The indexes of 00029_resource_deployments.sql, as they were.
CREATE UNIQUE INDEX stack_deployments_active ON stack_deployments (stack_id) WHERE status IN ('queued', 'running');
CREATE INDEX stack_deployments_started ON stack_deployments (stack_id, started_at) WHERE started_at IS NOT NULL;
CREATE INDEX stack_deployments_finished_at ON stack_deployments (finished_at) WHERE finished_at IS NOT NULL;
CREATE INDEX stack_deployments_worker ON stack_deployments (worker_id) WHERE worker_id IS NOT NULL;
CREATE INDEX stack_deployments_revision ON stack_deployments (stack_id, revision_id) WHERE revision_id IS NOT NULL;
CREATE UNIQUE INDEX stack_deployments_resource_active ON stack_deployments (resource_id)
    WHERE status IN ('queued', 'running');
CREATE INDEX stack_deployments_resource ON stack_deployments (resource_id, started_at);
CREATE INDEX stack_deployments_resource_revision ON stack_deployments (resource_id, revision_id)
    WHERE revision_id IS NOT NULL;

CREATE TABLE webhook_tokens_new (
    id            TEXT    NOT NULL PRIMARY KEY,
    project_id    TEXT    NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    service_name  TEXT    CHECK (length(service_name) BETWEEN 1 AND 63),
    namespace     TEXT    CHECK (length(namespace) BETWEEN 1 AND 63),
    workload_kind TEXT    CHECK (workload_kind IN ('deployment', 'statefulset', 'daemonset')),
    workload_name TEXT    CHECK (length(workload_name) BETWEEN 1 AND 253),
    token_hash    TEXT    NOT NULL UNIQUE CHECK (length(token_hash) = 64),
    created_at    INTEGER NOT NULL,
    created_by    TEXT    NOT NULL REFERENCES users (id),
    last_used_at  INTEGER,
    last_used_ip  TEXT,
    last_outcome  TEXT    CHECK (last_outcome IN ('started', 'queued', 'ignored')),
    last_reason   TEXT,
    -- A token targets a service or a workload, exactly one, all of it.
    CHECK ((service_name IS NULL) != (workload_name IS NULL)),
    CHECK ((workload_name IS NULL) = (namespace IS NULL) AND (workload_name IS NULL) = (workload_kind IS NULL)),
    -- A token that a trigger used has its outcome, and only an ignored
    -- trigger has a reason.
    CHECK ((last_used_at IS NULL) = (last_outcome IS NULL)),
    CHECK ((last_outcome = 'ignored') = (last_reason IS NOT NULL)),
    CHECK (last_outcome IS NOT NULL OR last_reason IS NULL)
) STRICT;

INSERT INTO webhook_tokens_new (id, project_id, service_name, token_hash, created_at, created_by, last_used_at,
                                last_used_ip, last_outcome, last_reason)
SELECT id, project_id, service_name, token_hash, created_at, created_by, last_used_at, last_used_ip, last_outcome,
       last_reason
FROM webhook_tokens;

DROP TABLE webhook_tokens;
ALTER TABLE webhook_tokens_new RENAME TO webhook_tokens;

-- At most one token per service name, and per workload, in a project; the
-- users' foreign key looks up the tokens that a user created.
CREATE UNIQUE INDEX webhook_tokens_service ON webhook_tokens (project_id, service_name) WHERE service_name IS NOT NULL;
CREATE UNIQUE INDEX webhook_tokens_workload ON webhook_tokens (project_id, namespace, workload_kind, workload_name)
    WHERE workload_name IS NOT NULL;
CREATE INDEX webhook_tokens_created_by ON webhook_tokens (created_by);

-- Every foreign key still holds, since the rebuild changed no row: a
-- violation fails the check below, and the migration with it.
CREATE TEMP TABLE foreign_key_violations (n INTEGER NOT NULL CHECK (n = 0));
INSERT INTO foreign_key_violations SELECT count(*) FROM pragma_foreign_key_check;
DROP TABLE foreign_key_violations;

COMMIT;

PRAGMA foreign_keys = ON;
