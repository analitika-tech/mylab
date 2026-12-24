-- name: CreateGitRepository :one
-- CreateGitRepository stores a new repository, whose secrets are sealed,
-- and returns it.
INSERT INTO git_repositories (id, name, url, branch, auth, ssh_private_key, ssh_public_key, https_username,
                              https_token, webhook_secret, poll_interval_seconds, next_poll_at,
                              created_at, created_by, updated_at, updated_by)
VALUES (@id, @name, @url, @branch, @auth, @ssh_private_key, @ssh_public_key, @https_username,
        @https_token, @webhook_secret, @poll_interval_seconds, @next_poll_at,
        @created_at, @created_by, @updated_at, @updated_by)
RETURNING *;

-- name: GetGitRepository :one
-- GetGitRepository returns the repository with the ID.
SELECT *
FROM git_repositories
WHERE id = @id;

-- name: ListGitRepositories :many
-- ListGitRepositories returns up to row_limit repositories, in the order of
-- their IDs, from the one after after_id.
SELECT *
FROM git_repositories
WHERE id > @after_id
ORDER BY id
LIMIT @row_limit;

-- name: UpdateGitRepository :one
-- UpdateGitRepository sets the repository's fields, and who changed them
-- when, and returns it. The secrets are the sealed ones, new or stored.
UPDATE git_repositories
SET name = @name,
    url = @url,
    branch = @branch,
    auth = @auth,
    ssh_private_key = @ssh_private_key,
    ssh_public_key = @ssh_public_key,
    https_username = @https_username,
    https_token = @https_token,
    poll_interval_seconds = @poll_interval_seconds,
    next_poll_at = @next_poll_at,
    host_key = @host_key,
    pending_host_key = @pending_host_key,
    pending_host_key_at = @pending_host_key_at,
    updated_at = @updated_at,
    updated_by = @updated_by
WHERE id = @id
RETURNING *;

-- name: SetGitWebhookSecret :one
-- SetGitWebhookSecret replaces the repository's sealed webhook secret.
UPDATE git_repositories
SET webhook_secret = @webhook_secret,
    updated_at = @updated_at,
    updated_by = @updated_by
WHERE id = @id
RETURNING *;

-- name: DeleteGitRepository :one
-- DeleteGitRepository deletes the repository with the ID, and returns it.
DELETE FROM git_repositories
WHERE id = @id
RETURNING *;

-- name: RequestGitSync :execrows
-- RequestGitSync asks for a sync of the repository, unless one waits
-- already, which keeps its time and its trigger.
UPDATE git_repositories
SET sync_requested_at = coalesce(sync_requested_at, @now),
    sync_trigger = coalesce(sync_trigger, @trigger)
WHERE id = @id;

-- name: ListDueGitRepositories :many
-- ListDueGitRepositories returns the IDs of the repositories that a sync
-- was asked for, or whose poll is due at now, the longest waiting first.
SELECT id
FROM git_repositories
WHERE sync_requested_at IS NOT NULL OR next_poll_at <= @now
ORDER BY coalesce(sync_requested_at, next_poll_at), id
LIMIT @row_limit;

-- name: ClaimGitSync :one
-- ClaimGitSync takes the repository's waiting sync, and moves its next poll
-- an interval from now, and returns the repository.
UPDATE git_repositories
SET sync_requested_at = NULL,
    sync_trigger = NULL,
    next_poll_at = CASE WHEN poll_interval_seconds = 0 THEN NULL ELSE @now + poll_interval_seconds * 1000 END
WHERE id = @id
RETURNING *;

-- name: FinishGitSync :exec
-- FinishGitSync records how the repository's sync ended.
UPDATE git_repositories
SET last_sync_at = @last_sync_at,
    last_commit = @last_commit,
    last_error_code = @last_error_code,
    last_error = @last_error
WHERE id = @id;

-- name: PinGitHostKey :exec
-- PinGitHostKey pins the host key of the repository, which had none, and
-- drops any pending one.
UPDATE git_repositories
SET host_key = @host_key,
    pending_host_key = NULL,
    pending_host_key_at = NULL
WHERE id = @id AND host_key IS NULL;

-- name: SetGitPendingHostKey :execrows
-- SetGitPendingHostKey records another host key that a sync saw, unless
-- it's the pending one already.
UPDATE git_repositories
SET pending_host_key = @pending_host_key,
    pending_host_key_at = @pending_host_key_at
WHERE id = @id AND pending_host_key IS NOT @pending_host_key;

-- name: AcceptGitHostKey :one
-- AcceptGitHostKey pins the repository's pending host key, and asks for a
-- sync.
UPDATE git_repositories
SET host_key = pending_host_key,
    pending_host_key = NULL,
    pending_host_key_at = NULL,
    sync_requested_at = coalesce(sync_requested_at, @now),
    sync_trigger = coalesce(sync_trigger, 'user'),
    updated_at = @now,
    updated_by = @updated_by
WHERE id = @id AND pending_host_key = @pending_host_key
RETURNING *;

-- name: CreateGitBinding :one
-- CreateGitBinding stores a new binding, and returns it.
INSERT INTO git_bindings (id, repository_id, kind, project_id, path, user_id, pat_id, status, auto_deploy, created_at,
                          updated_at)
VALUES (@id, @repository_id, @kind, @project_id, @path, @user_id, sqlc.narg(pat_id), 'pending', @auto_deploy, @created_at,
        @created_at)
RETURNING *;

-- name: GetGitBinding :one
-- GetGitBinding returns the binding with the ID.
-- unscoped: a binding is the platform's or a project's, by its ID; the service checks who sees it.
SELECT *
FROM git_bindings
WHERE id = @id;

-- name: ListGitBindings :many
-- ListGitBindings returns every binding, in the order of their IDs, of the
-- repository unless repository_id is NULL.
-- unscoped: the bindings of the platform and of every project, which the service filters by who sees them.
SELECT *
FROM git_bindings
WHERE (sqlc.narg('repository_id') IS NULL OR repository_id = sqlc.narg('repository_id'))
ORDER BY id;

-- name: GetGitBindingOf :one
-- GetGitBindingOf returns the binding of the kind, of the project, or of
-- the platform for NULL.
-- unscoped: the binding of the platform or of the project, which the arguments name.
SELECT *
FROM git_bindings
WHERE kind = @kind AND ifnull(project_id, '') = ifnull(sqlc.narg('project_id'), '');

-- name: ListGitBindingsToSync :many
-- ListGitBindingsToSync returns the repository's bindings that aren't
-- paused, in the order of their IDs.
-- unscoped: a repository's bindings, of the platform and of any project.
SELECT *
FROM git_bindings
WHERE repository_id = @repository_id AND status != 'paused'
ORDER BY id;

-- name: CountGitBindings :one
-- CountGitBindings counts the repository's bindings.
-- unscoped: a repository's bindings, of the platform and of any project.
SELECT count(*)
FROM git_bindings
WHERE repository_id = @repository_id;

-- name: PauseGitBinding :one
-- PauseGitBinding pauses the binding, with why.
-- unscoped: a binding of the platform or of a project, by its ID, which the service read.
UPDATE git_bindings
SET status = 'paused',
    paused_reason = @paused_reason,
    paused_permission = @paused_permission,
    updated_at = @updated_at
WHERE id = @id
RETURNING *;

-- name: ResumeGitBinding :one
-- ResumeGitBinding resumes the paused binding, which acts on behalf of
-- user_id, with the personal access token pat_id or a session, from now on:
-- its next sync reads its folder again.
-- unscoped: a binding of the platform or of a project, by its ID, which the service read.
UPDATE git_bindings
SET status = 'pending',
    paused_reason = NULL,
    paused_permission = NULL,
    user_id = @user_id,
    pat_id = sqlc.narg(pat_id),
    last_commit = NULL,
    last_synced_at = NULL,
    updated_at = @updated_at
WHERE id = @id AND status = 'paused'
RETURNING *;

-- name: RereadGitBinding :one
-- RereadGitBinding forgets the commit of the binding's last good sync, so
-- that its next sync reads its whole folder again, as a resume's does, and
-- returns the binding.
-- unscoped: a binding of the platform or of a project, by its ID, which the service read.
UPDATE git_bindings
SET last_commit = NULL,
    last_synced_at = NULL,
    updated_at = @updated_at
WHERE id = @id
RETURNING *;

-- name: SetGitBindingAutoDeploy :one
-- SetGitBindingAutoDeploy turns a project's binding's auto-deploy on or
-- off (GIT-03), and returns the binding: the change's credential, the
-- personal access token pat_id or a session, takes it over (LATER-01).
-- unscoped: a project's binding, by its ID, which the service read.
UPDATE git_bindings
SET auto_deploy = @auto_deploy,
    pat_id = sqlc.narg(pat_id),
    updated_at = @updated_at
WHERE id = @id AND kind = 'project'
RETURNING *;

-- name: SetGitBindingSynced :exec
-- SetGitBindingSynced records a good sync of the binding, unless it changed
-- since the sync read it, at seen_updated_at: a pause, or a reread, which
-- the next sync then reads.
-- unscoped: a binding of the platform or of a project, by its ID, which the sync read.
UPDATE git_bindings
SET status = 'ok',
    last_commit = @last_commit,
    last_synced_at = @last_synced_at,
    last_error = NULL,
    problems = @problems,
    file_count = @file_count,
    updated_at = @last_synced_at
WHERE id = @id AND status != 'paused' AND updated_at = @seen_updated_at;

-- name: ClearGitBindingError :exec
-- ClearGitBindingError marks the binding good again, as of its last good
-- sync, which a sync that found nothing new confirms.
-- unscoped: a binding of the platform or of a project, by its ID, which the sync read.
UPDATE git_bindings
SET status = 'ok',
    last_error = NULL,
    updated_at = @updated_at
WHERE id = @id AND status = 'error' AND last_commit IS NOT NULL;

-- name: SetGitBindingError :exec
-- SetGitBindingError records a sync that failed for the binding.
-- unscoped: a binding of the platform or of a project, by its ID, which the sync read.
UPDATE git_bindings
SET status = 'error',
    last_error = @last_error,
    updated_at = @updated_at
WHERE id = @id AND status != 'paused';

-- name: DeleteGitBinding :one
-- DeleteGitBinding deletes the binding with the ID, with its files, and
-- returns it.
-- unscoped: a binding of the platform or of a project, by its ID, which the service read.
DELETE FROM git_bindings
WHERE id = @id
RETURNING *;

-- name: ListGitBindingFiles :many
-- ListGitBindingFiles returns up to row_limit of the binding's files, in
-- the order of their paths, from the one after after_path.
SELECT *
FROM git_binding_files
WHERE binding_id = @binding_id AND path > @after_path
ORDER BY path
LIMIT @row_limit;

-- name: AllGitBindingFiles :many
-- AllGitBindingFiles returns every file of the binding, in the order of
-- their paths.
SELECT *
FROM git_binding_files
WHERE binding_id = @binding_id
ORDER BY path;

-- name: UpsertGitBindingFile :exec
-- UpsertGitBindingFile records a file of the binding, new or changed.
INSERT INTO git_binding_files (binding_id, path, hash, size, commit_id, changed_at)
VALUES (@binding_id, @path, @hash, @size, @commit_id, @changed_at)
ON CONFLICT (binding_id, path) DO UPDATE
SET hash = excluded.hash,
    size = excluded.size,
    commit_id = excluded.commit_id,
    changed_at = excluded.changed_at;

-- name: DeleteGitBindingFile :exec
-- DeleteGitBindingFile forgets a file of the binding that has gone.
DELETE FROM git_binding_files
WHERE binding_id = @binding_id AND path = @path;

-- name: DeleteGitBindingFiles :exec
-- DeleteGitBindingFiles forgets every file of the binding.
DELETE FROM git_binding_files
WHERE binding_id = @binding_id;

-- name: CreateGitDelivery :exec
-- CreateGitDelivery records a webhook's delivery.
INSERT INTO git_deliveries (id, repository_id, received_at, forge, event, delivery, ref, after, outcome, reason,
                            status, ip)
VALUES (@id, @repository_id, @received_at, @forge, @event, @delivery, @ref, @after, @outcome, @reason,
        @status, @ip);

-- name: PruneGitDeliveries :exec
-- PruneGitDeliveries keeps the repository's keep most recent deliveries.
DELETE FROM git_deliveries
WHERE git_deliveries.repository_id = @repository_id
  AND git_deliveries.id <= (SELECT d.id FROM git_deliveries AS d WHERE d.repository_id = @repository_id
                            ORDER BY d.id DESC LIMIT 1 OFFSET @keep);

-- name: ListGitDeliveries :many
-- ListGitDeliveries returns up to row_limit of the repository's
-- deliveries, the most recent first, from the one before before_id, or
-- from the most recent when it's NULL.
SELECT *
FROM git_deliveries
WHERE repository_id = @repository_id AND (sqlc.narg('before_id') IS NULL OR id < sqlc.narg('before_id'))
ORDER BY id DESC
LIMIT @row_limit;
