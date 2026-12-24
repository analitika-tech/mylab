-- name: CreatePlaybook :one
-- CreatePlaybook stores a new playbook, at version 1, and returns it.
INSERT INTO playbooks (id, project_id, name, description, content, content_hash, version,
                       created_at, created_by, updated_at, updated_by)
VALUES (@id, @project_id, @name, @description, @content, @content_hash, 1,
        @created_at, @created_by, @updated_at, @updated_by)
RETURNING *;

-- name: GetPlaybook :one
-- GetPlaybook returns the playbook of the project with the ID.
SELECT *
FROM playbooks
WHERE project_id = @project_id AND id = @id;

-- name: ListPlaybooks :many
-- ListPlaybooks returns up to row_limit of the project's playbooks, without
-- their content, in the order of their IDs, from the one after after_id.
SELECT id, project_id, name, description, content_hash, version, created_at, created_by, updated_at, updated_by,
       git_binding_id, git_detached, missing_from_git
FROM playbooks
WHERE project_id = @project_id AND id > @after_id
ORDER BY id
LIMIT @row_limit;

-- name: UpdatePlaybook :one
-- UpdatePlaybook sets the fields of the project's playbook with the ID, and
-- who changed them when, and returns the playbook.
UPDATE playbooks
SET name = @name,
    description = @description,
    content = @content,
    content_hash = @content_hash,
    version = @version,
    updated_at = @updated_at,
    updated_by = @updated_by
WHERE project_id = @project_id AND id = @id
RETURNING *;

-- name: DeletePlaybook :one
-- DeletePlaybook deletes the project's playbook with the ID, and returns
-- its name and its version.
DELETE FROM playbooks
WHERE project_id = @project_id AND id = @id
RETURNING name, version;

-- name: ListGitPlaybooks :many
-- ListGitPlaybooks returns the project's playbooks, without their content,
-- with where git keeps them, for a sync of the project's binding (GIT-02).
SELECT id, name, content_hash, version, git_binding_id, git_path, git_detached, missing_from_git
FROM playbooks
WHERE project_id = @project_id
ORDER BY name;

-- name: CreateGitPlaybook :one
-- CreateGitPlaybook stores a new playbook of a binding's folder, at version
-- 1, managed by git, and returns it.
INSERT INTO playbooks (id, project_id, name, description, content, content_hash, version,
                       created_at, created_by, updated_at, updated_by,
                       git_binding_id, git_path, git_commit, git_subject)
VALUES (@id, @project_id, @name, '', @content, @content_hash, 1,
        @created_at, @created_by, @created_at, @created_by,
        @git_binding_id, @git_path, @git_commit, @git_subject)
RETURNING *;

-- name: ApplyGitPlaybook :one
-- ApplyGitPlaybook writes a file of a binding's folder to the project's
-- playbook with the ID, which git manages from then on, and returns it: its
-- content and version, which are the stored ones when the file is the
-- same, and where git keeps it.
UPDATE playbooks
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
WHERE project_id = @project_id AND id = @id
RETURNING *;

-- name: SetPlaybookMissingFromGit :exec
-- SetPlaybookMissingFromGit marks the project's playbook with the ID as
-- missing from git: its file is gone. It's the same playbook, so it keeps
-- when it last changed.
UPDATE playbooks
SET missing_from_git = 1
WHERE project_id = @project_id AND id = @id;

-- name: SetPlaybookGitDetached :one
-- SetPlaybookGitDetached detaches the project's playbook with the ID from
-- git, or attaches it again, and returns it.
UPDATE playbooks
SET git_detached = @git_detached,
    updated_at = @updated_at,
    updated_by = @updated_by
WHERE project_id = @project_id AND id = @id
RETURNING *;
