-- name: CreatePlatformPlaybook :one
-- CreatePlatformPlaybook stores a new platform playbook, at version 1, and
-- returns it.
INSERT INTO platform_playbooks (id, name, description, content, content_hash, version, platform_only_variables,
                                created_at, created_by, updated_at, updated_by)
VALUES (@id, @name, @description, @content, @content_hash, 1, @platform_only_variables,
        @created_at, @created_by, @updated_at, @updated_by)
RETURNING *;

-- name: GetPlatformPlaybook :one
-- GetPlatformPlaybook returns the platform playbook with the ID.
SELECT *
FROM platform_playbooks
WHERE id = @id;

-- name: ListPlatformPlaybooks :many
-- ListPlatformPlaybooks returns up to row_limit of the platform playbooks,
-- without their content, in the order of their IDs, from the one after
-- after_id.
SELECT id, name, description, content_hash, version, created_at, created_by, updated_at, updated_by,
       git_binding_id, git_detached, missing_from_git
FROM platform_playbooks
WHERE id > @after_id
ORDER BY id
LIMIT @row_limit;

-- name: UpdatePlatformPlaybook :one
-- UpdatePlatformPlaybook sets the fields of the platform playbook with the
-- ID, and who changed them when, and returns the playbook.
UPDATE platform_playbooks
SET name = @name,
    description = @description,
    content = @content,
    content_hash = @content_hash,
    version = @version,
    platform_only_variables = @platform_only_variables,
    updated_at = @updated_at,
    updated_by = @updated_by
WHERE id = @id
RETURNING *;

-- name: DeletePlatformPlaybook :one
-- DeletePlatformPlaybook deletes the platform playbook with the ID, and
-- returns its name and its version.
DELETE FROM platform_playbooks
WHERE id = @id
RETURNING name, version;

-- name: ListGitPlatformPlaybooks :many
-- ListGitPlatformPlaybooks returns the platform playbooks, without their
-- content, with where git keeps them, for a sync of the platform's
-- playbooks' binding (GIT-02).
SELECT id, name, content_hash, version, git_binding_id, git_path, git_detached, missing_from_git
FROM platform_playbooks
ORDER BY name;

-- name: CreateGitPlatformPlaybook :one
-- CreateGitPlatformPlaybook stores a new platform playbook of a binding's
-- folder, at version 1, managed by git, and returns it.
INSERT INTO platform_playbooks (id, name, description, content, content_hash, version,
                                created_at, created_by, updated_at, updated_by,
                                git_binding_id, git_path, git_commit, git_subject)
VALUES (@id, @name, '', @content, @content_hash, 1,
        @created_at, @created_by, @created_at, @created_by,
        @git_binding_id, @git_path, @git_commit, @git_subject)
RETURNING *;

-- name: ApplyGitPlatformPlaybook :one
-- ApplyGitPlatformPlaybook writes a file of a binding's folder to the
-- platform playbook with the ID, which git manages from then on, and
-- returns it, as ApplyGitPlaybook does.
UPDATE platform_playbooks
SET content = @content,
    content_hash = @content_hash,
    version = @version,
    git_binding_id = @git_binding_id,
    git_path = @git_path,
    git_commit = @git_commit,
    git_subject = @git_subject,
    git_detached = 0,
    missing_from_git = 0,
    updated_at = @updated_at,
    updated_by = @updated_by
WHERE id = @id
RETURNING *;

-- name: ClearPlatformOnlyVariables :exec
-- ClearPlatformOnlyVariables empties the platform_only_variables of the
-- platform playbook with the ID, which a binding's sync adopts (RES-10).
UPDATE platform_playbooks
SET platform_only_variables = '[]'
WHERE id = @id;

-- name: SetPlatformPlaybookMissingFromGit :exec
-- SetPlatformPlaybookMissingFromGit marks the platform playbook with the
-- ID as missing from git: its file is gone. It's the same playbook, so it
-- keeps when it last changed.
UPDATE platform_playbooks
SET missing_from_git = 1
WHERE id = @id;

-- name: SetPlatformPlaybookGitDetached :one
-- SetPlatformPlaybookGitDetached detaches the platform playbook with the ID
-- from git, or attaches it again, and returns it.
UPDATE platform_playbooks
SET git_detached = @git_detached,
    updated_at = @updated_at,
    updated_by = @updated_by
WHERE id = @id
RETURNING *;
