-- name: CreateStack :one
-- CreateStack stores a new stack, and returns it.
INSERT INTO stacks (id, project_id, name, description, created_at, created_by, updated_at, updated_by)
VALUES (@id, @project_id, @name, @description, @created_at, @created_by, @created_at, @created_by)
RETURNING *;

-- name: GetStack :one
-- GetStack returns the project's stack with the ID.
SELECT * FROM stacks
WHERE project_id = @project_id AND id = @id;

-- name: ListStacks :many
-- ListStacks returns the project's stacks, in the order of their IDs, after
-- the one with the ID after, with their latest revisions.
SELECT s.*, r.number AS latest_number, r.content_hash AS latest_content_hash,
       r.created_at AS latest_created_at, r.created_by AS latest_created_by
FROM stacks AS s
JOIN stack_revisions AS r ON r.project_id = s.project_id AND r.stack_id = s.id
    AND r.number = (SELECT max(m.number) FROM stack_revisions AS m
                    WHERE m.project_id = s.project_id AND m.stack_id = s.id)
WHERE s.project_id = @project_id AND s.id > @after
ORDER BY s.id
LIMIT @row_limit;

-- name: UpdateStackDescription :one
-- UpdateStackDescription changes the project's stack's description, and
-- returns it.
UPDATE stacks
SET description = @description, updated_at = @updated_at, updated_by = @updated_by
WHERE project_id = @project_id AND id = @id
RETURNING *;

-- name: TouchStack :exec
-- TouchStack records that the project's stack changed, as a new revision
-- changes it.
UPDATE stacks
SET updated_at = @updated_at, updated_by = @updated_by
WHERE project_id = @project_id AND id = @id;

-- name: DeleteStack :one
-- DeleteStack deletes the project's stack, with its revisions, deployments
-- and their output, and returns it.
DELETE FROM stacks
WHERE project_id = @project_id AND id = @id
RETURNING *;

-- name: CreateStackRevision :one
-- CreateStackRevision stores a new revision of the project's stack, with
-- the number one more than the stack's highest, and returns it.
INSERT INTO stack_revisions (id, project_id, stack_id, number, description, content_type, content, content_hash,
                             source, source_reference, restored_from, created_at, created_by, git_commit, git_subject)
VALUES (@id, @project_id, @stack_id,
        (SELECT coalesce(max(m.number), 0) + 1 FROM stack_revisions AS m
         WHERE m.project_id = @project_id AND m.stack_id = @stack_id),
        @description, @content_type, @content, @content_hash, @source, sqlc.narg(source_reference),
        sqlc.narg(restored_from), @created_at, @created_by, sqlc.narg(git_commit), sqlc.narg(git_subject))
RETURNING *;

-- name: LatestStackRevision :one
-- LatestStackRevision returns the project's stack's highest revision: its
-- desired state.
SELECT * FROM stack_revisions
WHERE project_id = @project_id AND stack_id = @stack_id
ORDER BY number DESC
LIMIT 1;

-- name: GetStackRevision :one
-- GetStackRevision returns the project's stack's revision with the number.
SELECT * FROM stack_revisions
WHERE project_id = @project_id AND stack_id = @stack_id AND number = @number;

-- name: ListStackRevisions :many
-- ListStackRevisions returns the project's stack's revisions, newest
-- first, those numbered below before, without their content.
SELECT id, project_id, stack_id, number, description, content_type, content_hash, source, source_reference,
       restored_from, created_at, created_by, git_commit, git_subject
FROM stack_revisions
WHERE project_id = @project_id AND stack_id = @stack_id AND number < @before
ORDER BY number DESC
LIMIT @row_limit;

-- name: CreateStackDeployment :one
-- CreateStackDeployment stores a new deployment of the project's stack,
-- queued, and returns it. A refresh names its service; a webhook's has no
-- creator.
INSERT INTO stack_deployments (id, project_id, stack_id, action, revision_id, service_name, status, trigger,
                               variables_used, timeout_seconds, created_at, created_by)
VALUES (@id, @project_id, @stack_id, @action, sqlc.narg(revision_id), sqlc.narg(service_name), 'queued', @trigger,
        @variables_used, @timeout_seconds, @created_at, sqlc.narg(created_by))
RETURNING *;

-- name: StartStackDeployment :one
-- StartStackDeployment marks the project's queued deployment running, on
-- the worker, and returns it.
UPDATE stack_deployments
SET status = 'running', started_at = @started_at, worker_id = @worker_id
WHERE project_id = @project_id AND id = @id AND status = 'queued'
RETURNING *;

-- name: FinishStackDeployment :one
-- FinishStackDeployment ends the project's deployment, queued or running,
-- with the status, and returns it. A cancelled_by that it has already
-- stays when none is given.
UPDATE stack_deployments
SET status = @status, finished_at = @finished_at, cancelled_by = coalesce(sqlc.narg(cancelled_by), cancelled_by)
WHERE project_id = @project_id AND id = @id AND status IN ('queued', 'running')
RETURNING *;

-- name: ActiveStackDeployments :many
-- ActiveStackDeployments returns the IDs of the project's stack's
-- deployments that are queued or running: one at most.
SELECT id FROM stack_deployments
WHERE project_id = @project_id AND stack_id = @stack_id AND status IN ('queued', 'running');

-- name: LatestStartedStackDeployment :one
-- LatestStartedStackDeployment returns the action and the status of the
-- project's stack's most recent deployment that reached a worker.
SELECT action, status FROM stack_deployments
WHERE project_id = @project_id AND stack_id = @stack_id AND started_at IS NOT NULL
ORDER BY started_at DESC, id DESC
LIMIT 1;

-- name: DeployedStacks :many
-- DeployedStacks returns the project's stacks that may be deployed: whose
-- most recent started deployment is a deploy or a refresh, or a remove
-- that didn't succeed. It's the rule of stacks.MayBeDeployed, for every
-- stack at once.
SELECT s.id, s.name
FROM stacks AS s
JOIN stack_deployments AS d ON d.project_id = s.project_id AND d.id = (
    SELECT l.id FROM stack_deployments AS l
    WHERE l.project_id = s.project_id AND l.stack_id = s.id AND l.started_at IS NOT NULL
    ORDER BY l.started_at DESC, l.id DESC
    LIMIT 1)
WHERE s.project_id = @project_id AND (d.action != 'remove' OR d.status != 'succeeded')
ORDER BY s.name;

-- name: DeleteFinishedStackDeploymentsBefore :execrows
-- DeleteFinishedStackDeploymentsBefore deletes up to row_limit of the
-- deployments that finished before a time, the oldest first, with their
-- output, but never a stack's or a resource's most recent started
-- deployment.
-- unscoped: retention applies to the deployments of every project.
DELETE FROM stack_deployments
WHERE id IN (
    SELECT old.id
    FROM stack_deployments AS old
    WHERE old.finished_at < @before
      AND old.id IS NOT (
          SELECT l.id FROM stack_deployments AS l
          WHERE l.stack_id = old.stack_id AND l.started_at IS NOT NULL
          ORDER BY l.started_at DESC, l.id DESC
          LIMIT 1)
      AND old.id IS NOT (
          SELECT l.id FROM stack_deployments AS l
          WHERE l.resource_id = old.resource_id AND l.started_at IS NOT NULL
          ORDER BY l.started_at DESC, l.id DESC
          LIMIT 1)
    ORDER BY old.finished_at
    LIMIT @row_limit
);

-- name: AppendDeploymentOutput :exec
-- AppendDeploymentOutput stores a chunk of the project's deployment's
-- output.
INSERT INTO deployment_output (project_id, deployment_id, seq, text)
VALUES (@project_id, @deployment_id, @seq, @text);

-- name: DeploymentOutput :many
-- DeploymentOutput returns the project's deployment's output, in order,
-- the chunks after seq after.
SELECT seq, text FROM deployment_output
WHERE project_id = @project_id AND deployment_id = @deployment_id AND seq > @after
ORDER BY seq;

-- name: ListStackNames :many
-- ListStackNames returns the IDs and the names of the project's stacks.
SELECT id, name FROM stacks
WHERE project_id = @project_id
ORDER BY name;

-- name: GetStackByName :one
-- GetStackByName returns the project's stack with the name, as a sync of
-- its binding reads it (GIT-03).
SELECT * FROM stacks
WHERE project_id = @project_id AND name = @name;

-- name: ListGitStacks :many
-- ListGitStacks returns the project's stacks that the binding's folder
-- holds, by name, as a sync of the binding reads them (GIT-03).
SELECT id, name, git_path, git_detached, missing_from_git
FROM stacks
WHERE project_id = @project_id AND git_binding_id = @git_binding_id
ORDER BY name;

-- name: CreateGitStack :one
-- CreateGitStack stores a new stack of a binding's folder, managed by git,
-- and returns it: its revision 1 comes after.
INSERT INTO stacks (id, project_id, name, description, created_at, created_by, updated_at, updated_by,
                    git_binding_id, git_path, git_commit, git_subject, git_hash)
VALUES (@id, @project_id, @name, '', @created_at, @created_by, @created_at, @created_by,
        @git_binding_id, @git_path, @git_commit, @git_subject, @git_hash)
RETURNING *;

-- name: ApplyGitStack :one
-- ApplyGitStack records that a sync of the binding read the project's
-- stack's file, which git manages from then on: where it is, the commit and
-- the file's hash, and whether its auto-deploy stays paused. It returns
-- the stack.
UPDATE stacks
SET git_binding_id = @git_binding_id,
    git_path = @git_path,
    git_commit = @git_commit,
    git_subject = @git_subject,
    git_hash = @git_hash,
    git_detached = 0,
    missing_from_git = 0,
    git_paused_at = sqlc.narg(git_paused_at),
    git_paused_by = sqlc.narg(git_paused_by),
    git_paused_reason = sqlc.narg(git_paused_reason),
    updated_at = @updated_at,
    updated_by = @updated_by
WHERE project_id = @project_id AND id = @id
RETURNING *;

-- name: SetStackMissingFromGit :exec
-- SetStackMissingFromGit marks the project's stack with the ID as missing
-- from git: its file is gone. It's the same stack, so it keeps when it last
-- changed.
UPDATE stacks
SET missing_from_git = 1
WHERE project_id = @project_id AND id = @id;

-- name: SetStackGitDetached :one
-- SetStackGitDetached detaches the project's stack with the ID from git,
-- or attaches it again, which forgets the file's hash, so that the next
-- sync compares the file with the latest revision; either ends a pause of
-- its auto-deploy. It returns the stack.
UPDATE stacks
SET git_detached = @git_detached,
    git_hash = CASE WHEN @git_detached = 0 THEN NULL ELSE git_hash END,
    git_paused_at = NULL,
    git_paused_by = NULL,
    git_paused_reason = NULL,
    updated_at = @updated_at,
    updated_by = @updated_by
WHERE project_id = @project_id AND id = @id
RETURNING *;

-- name: PauseStackAutoDeploy :execrows
-- PauseStackAutoDeploy pauses the auto-deploy of the project's stack with
-- the ID, when git manages it, as a restore of an older revision does: the
-- next sync that finds its file changed resumes it.
UPDATE stacks
SET git_paused_at = @git_paused_at,
    git_paused_by = @git_paused_by,
    git_paused_reason = @git_paused_reason
WHERE project_id = @project_id AND id = @id AND git_binding_id IS NOT NULL AND git_detached = 0;

-- name: ListAutoDeployPausedStacks :many
-- ListAutoDeployPausedStacks returns the project's stacks that the
-- binding's folder holds, and whose auto-deploy a restore paused, by name.
SELECT id, name, git_path, git_paused_at, git_paused_by, git_paused_reason
FROM stacks
WHERE project_id = @project_id AND git_binding_id = @git_binding_id AND git_detached = 0
  AND git_paused_at IS NOT NULL
ORDER BY name;
