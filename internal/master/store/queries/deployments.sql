-- name: GetStackDeployment :one
-- GetStackDeployment returns the project's deployment with the ID, a
-- stack's or a resource's, with the number of its revision, if it has one:
-- the stack's revision_number, or the resource's
-- resource_revision_number.
SELECT d.*, r.number AS revision_number, rr.number AS resource_revision_number
FROM stack_deployments AS d
LEFT JOIN stack_revisions AS r ON r.project_id = d.project_id AND r.stack_id = d.stack_id AND r.id = d.revision_id
LEFT JOIN resource_revisions AS rr
    ON rr.project_id = d.project_id AND rr.resource_id = d.resource_id AND rr.id = d.revision_id
WHERE d.project_id = @project_id AND d.id = @id;

-- name: ListStackDeployments :many
-- ListStackDeployments returns up to row_limit of the project's stack's
-- deployments, newest first, before the one with the ID before_id when
-- it's set: those of the status and the action, when they're set, with
-- the numbers of their revisions.
SELECT d.*, r.number AS revision_number
FROM stack_deployments AS d
LEFT JOIN stack_revisions AS r ON r.project_id = d.project_id AND r.stack_id = d.stack_id AND r.id = d.revision_id
WHERE d.project_id = @project_id
  AND d.stack_id = @stack_id
  AND (sqlc.narg('before_id') IS NULL OR d.id < sqlc.narg('before_id'))
  AND (sqlc.narg('status') IS NULL OR d.status = sqlc.narg('status'))
  AND (sqlc.narg('action') IS NULL OR d.action = sqlc.narg('action'))
ORDER BY d.id DESC
LIMIT @row_limit;

-- name: ListStackDeploymentStates :many
-- ListStackDeploymentStates returns, of each of the project's stacks, the
-- deployments that say what's deployed of it: the newest, the most recent
-- started, and the most recent started deploy and removal that succeeded,
-- those of them that are kept, each once, with the numbers of their
-- revisions, newest first.
SELECT d.*, r.number AS revision_number, rr.number AS resource_revision_number
FROM stack_deployments AS d
LEFT JOIN stack_revisions AS r ON r.project_id = d.project_id AND r.stack_id = d.stack_id AND r.id = d.revision_id
LEFT JOIN resource_revisions AS rr
    ON rr.project_id = d.project_id AND rr.resource_id = d.resource_id AND rr.id = d.revision_id
WHERE d.project_id = @project_id
  AND d.stack_id IS NOT NULL
  AND (d.id = (SELECT max(n.id) FROM stack_deployments AS n
               WHERE n.project_id = d.project_id AND n.stack_id = d.stack_id)
    OR d.id = (SELECT l.id FROM stack_deployments AS l
               WHERE l.project_id = d.project_id AND l.stack_id = d.stack_id AND l.started_at IS NOT NULL
               ORDER BY l.started_at DESC, l.id DESC
               LIMIT 1)
    OR d.id = (SELECT a.id FROM stack_deployments AS a
               WHERE a.project_id = d.project_id AND a.stack_id = d.stack_id AND a.started_at IS NOT NULL
                 AND a.action = 'deploy' AND a.status = 'succeeded'
               ORDER BY a.started_at DESC, a.id DESC
               LIMIT 1)
    OR d.id = (SELECT x.id FROM stack_deployments AS x
               WHERE x.project_id = d.project_id AND x.stack_id = d.stack_id AND x.started_at IS NOT NULL
                 AND x.action = 'remove' AND x.status = 'succeeded'
               ORDER BY x.started_at DESC, x.id DESC
               LIMIT 1))
ORDER BY d.id DESC;

-- name: MoveStackDeployment :one
-- MoveStackDeployment records that the project's running deployment runs on
-- another worker, as a retry after not_manager does, and returns it.
UPDATE stack_deployments
SET worker_id = @worker_id
WHERE project_id = @project_id AND id = @id AND status = 'running'
RETURNING *;

-- name: CancelStackDeployment :one
-- CancelStackDeployment records who cancelled the project's running
-- deployment, which goes on until the worker has stopped it, and returns
-- it.
UPDATE stack_deployments
SET cancelled_by = @cancelled_by
WHERE project_id = @project_id AND id = @id AND status = 'running' AND cancelled_by IS NULL
RETURNING *;

-- name: ListUnfinishedStackDeployments :many
-- ListUnfinishedStackDeployments returns the deployments still queued or
-- running, of every project, as a restart left them.
-- unscoped: the startup's recovery ends the deployments of every project.
SELECT project_id, id FROM stack_deployments
WHERE status IN ('queued', 'running')
ORDER BY id;

-- name: ActiveProjectDeployments :many
-- ActiveProjectDeployments returns the project's deployments that are
-- queued or running, with the names of their stacks or resources.
SELECT d.id, CAST(coalesce(s.name, res.name) AS TEXT) AS name
FROM stack_deployments AS d
LEFT JOIN stacks AS s ON s.project_id = d.project_id AND s.id = d.stack_id
LEFT JOIN resources AS res ON res.project_id = d.project_id AND res.id = d.resource_id
WHERE d.project_id = @project_id AND d.status IN ('queued', 'running')
ORDER BY 2;

-- name: ListResourceDeploymentStates :many
-- ListResourceDeploymentStates returns, of each of the project's
-- resources, the deployments that say what's deployed of it, as
-- ListStackDeploymentStates does a stack's (K8S-10), with the numbers of
-- their revisions, newest first.
SELECT d.*, rr.number AS revision_number
FROM stack_deployments AS d
LEFT JOIN resource_revisions AS rr
    ON rr.project_id = d.project_id AND rr.resource_id = d.resource_id AND rr.id = d.revision_id
WHERE d.project_id = @project_id
  AND d.resource_id IS NOT NULL
  AND (d.id = (SELECT max(n.id) FROM stack_deployments AS n
               WHERE n.project_id = d.project_id AND n.resource_id = d.resource_id)
    OR d.id = (SELECT l.id FROM stack_deployments AS l
               WHERE l.project_id = d.project_id AND l.resource_id = d.resource_id AND l.started_at IS NOT NULL
               ORDER BY l.started_at DESC, l.id DESC
               LIMIT 1)
    OR d.id = (SELECT a.id FROM stack_deployments AS a
               WHERE a.project_id = d.project_id AND a.resource_id = d.resource_id AND a.started_at IS NOT NULL
                 AND a.action = 'deploy' AND a.status = 'succeeded'
               ORDER BY a.started_at DESC, a.id DESC
               LIMIT 1)
    OR d.id = (SELECT x.id FROM stack_deployments AS x
               WHERE x.project_id = d.project_id AND x.resource_id = d.resource_id AND x.started_at IS NOT NULL
                 AND x.action = 'remove' AND x.status = 'succeeded'
               ORDER BY x.started_at DESC, x.id DESC
               LIMIT 1))
ORDER BY d.id DESC;

-- name: ListResourceDeployments :many
-- ListResourceDeployments returns up to row_limit of the project's
-- resource's deployments, newest first, before the one with the ID
-- before_id when it's set: those of the status and the action, when
-- they're set, with the numbers of their revisions.
SELECT d.*, rr.number AS revision_number
FROM stack_deployments AS d
LEFT JOIN resource_revisions AS rr
    ON rr.project_id = d.project_id AND rr.resource_id = d.resource_id AND rr.id = d.revision_id
WHERE d.project_id = @project_id
  AND d.resource_id = @resource_id
  AND (sqlc.narg('before_id') IS NULL OR d.id < sqlc.narg('before_id'))
  AND (sqlc.narg('status') IS NULL OR d.status = sqlc.narg('status'))
  AND (sqlc.narg('action') IS NULL OR d.action = sqlc.narg('action'))
ORDER BY d.id DESC
LIMIT @row_limit;

-- name: CreateResourceDeployment :one
-- CreateResourceDeployment stores a new deployment of the project's
-- resource, a deploy of a revision, a remove, or a refresh of a workload
-- (K8S-09), queued, and returns it; a webhook's refresh has no creator.
INSERT INTO stack_deployments (id, project_id, resource_id, action, revision_id, workload_namespace, workload_kind,
                               workload_name, status, trigger, variables_used, timeout_seconds, created_at, created_by)
VALUES (@id, @project_id, @resource_id, @action, sqlc.narg(revision_id), sqlc.narg(workload_namespace),
        sqlc.narg(workload_kind), sqlc.narg(workload_name), 'queued', @trigger, @variables_used, @timeout_seconds,
        @created_at, sqlc.narg(created_by))
RETURNING *;

-- name: ActiveResourceDeployments :many
-- ActiveResourceDeployments returns the IDs of the project's resource's
-- deployments that are queued or running: one at most.
SELECT id FROM stack_deployments
WHERE project_id = @project_id AND resource_id = @resource_id AND status IN ('queued', 'running');

-- name: LatestStartedResourceDeployment :one
-- LatestStartedResourceDeployment returns the action and the status of the
-- project's resource's most recent deployment that reached a worker.
SELECT action, status FROM stack_deployments
WHERE project_id = @project_id AND resource_id = @resource_id AND started_at IS NOT NULL
ORDER BY started_at DESC, id DESC
LIMIT 1;

-- name: LastDeploymentOutput :many
-- LastDeploymentOutput returns the number and the last character of the
-- project's deployment's last chunk of output, if it has one.
SELECT seq, CAST(substr(text, -1) AS TEXT) AS last_char FROM deployment_output
WHERE project_id = @project_id AND deployment_id = @deployment_id
ORDER BY seq DESC
LIMIT 1;

-- name: AddDeploymentOutputBytes :exec
-- AddDeploymentOutputBytes adds n to the size of the project's
-- deployment's output, and marks it truncated when truncated is 1.
UPDATE stack_deployments
SET output_bytes = output_bytes + @n, output_truncated = max(output_truncated, CAST(@truncated AS INTEGER))
WHERE project_id = @project_id AND id = @id;

-- name: ListDeploymentOutput :many
-- ListDeploymentOutput returns up to row_limit of the project's
-- deployment's chunks of output after the one numbered after_seq, in order.
SELECT seq, text FROM deployment_output
WHERE project_id = @project_id AND deployment_id = @deployment_id AND seq > @after_seq
ORDER BY seq
LIMIT @row_limit;
