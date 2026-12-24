-- name: CreateResource :one
-- CreateResource stores a new resource, and returns it.
INSERT INTO resources (id, project_id, name, description, namespace, created_at, created_by, updated_at, updated_by)
VALUES (@id, @project_id, @name, @description, @namespace, @created_at, @created_by, @created_at, @created_by)
RETURNING *;

-- name: GetResource :one
-- GetResource returns the project's resource with the ID.
SELECT * FROM resources
WHERE project_id = @project_id AND id = @id;

-- name: ListResources :many
-- ListResources returns the project's resources, in the order of their IDs,
-- after the one with the ID after, with their latest revisions: those with
-- an object in the namespace, when it isn't ''.
SELECT r.*, v.number AS latest_number, v.content_hash AS latest_content_hash,
       v.created_at AS latest_created_at, v.created_by AS latest_created_by
FROM resources AS r
JOIN resource_revisions AS v ON v.project_id = r.project_id AND v.resource_id = r.id
    AND v.number = (SELECT max(m.number) FROM resource_revisions AS m
                    WHERE m.project_id = r.project_id AND m.resource_id = r.id)
WHERE r.project_id = @project_id AND r.id > @after
  AND (@namespace = '' OR EXISTS (SELECT 1 FROM resource_objects AS o
                                  WHERE o.project_id = r.project_id AND o.resource_id = r.id
                                    AND o.namespace = @namespace))
ORDER BY r.id
LIMIT @row_limit;

-- name: UpdateResource :one
-- UpdateResource changes the project's resource's description and default
-- namespace, and returns it.
UPDATE resources
SET description = @description, namespace = @namespace, updated_at = @updated_at, updated_by = @updated_by
WHERE project_id = @project_id AND id = @id
RETURNING *;

-- name: TouchResource :exec
-- TouchResource records that the project's resource changed, as a new
-- revision changes it.
UPDATE resources
SET updated_at = @updated_at, updated_by = @updated_by
WHERE project_id = @project_id AND id = @id;

-- name: SetResourceDeployedKinds :exec
-- SetResourceDeployedKinds records the kinds that the project's resource's
-- deploys may have left in the cluster, as a sorted JSON array.
UPDATE resources
SET deployed_kinds = @deployed_kinds
WHERE project_id = @project_id AND id = @id;

-- name: DeleteResource :one
-- DeleteResource deletes the project's resource, with its revisions and
-- objects, and returns it.
DELETE FROM resources
WHERE project_id = @project_id AND id = @id
RETURNING *;

-- name: CreateResourceRevision :one
-- CreateResourceRevision stores a new revision of the project's resource,
-- with the number one more than the resource's highest, and returns it.
INSERT INTO resource_revisions (id, project_id, resource_id, number, description, content_type, content,
                                content_hash, source, restored_from, created_at, created_by, git_commit, git_subject)
VALUES (@id, @project_id, @resource_id,
        (SELECT coalesce(max(m.number), 0) + 1 FROM resource_revisions AS m
         WHERE m.project_id = @project_id AND m.resource_id = @resource_id),
        @description, @content_type, @content, @content_hash, @source, sqlc.narg(restored_from),
        @created_at, @created_by, sqlc.narg(git_commit), sqlc.narg(git_subject))
RETURNING *;

-- name: LatestResourceRevision :one
-- LatestResourceRevision returns the project's resource's highest
-- revision: its desired state.
SELECT * FROM resource_revisions
WHERE project_id = @project_id AND resource_id = @resource_id
ORDER BY number DESC
LIMIT 1;

-- name: GetResourceRevision :one
-- GetResourceRevision returns the project's resource's revision with the
-- number.
SELECT * FROM resource_revisions
WHERE project_id = @project_id AND resource_id = @resource_id AND number = @number;

-- name: ListResourceRevisions :many
-- ListResourceRevisions returns the project's resource's revisions, newest
-- first, those numbered below before, without their content.
SELECT id, project_id, resource_id, number, description, content_type, content_hash, source, restored_from,
       created_at, created_by, git_commit, git_subject
FROM resource_revisions
WHERE project_id = @project_id AND resource_id = @resource_id AND number < @before
ORDER BY number DESC
LIMIT @row_limit;

-- name: DeleteResourceObjects :exec
-- DeleteResourceObjects deletes the objects of the project's resource's
-- latest revision, as its new revision replaces them: the missing ones
-- stay (K8S-14).
DELETE FROM resource_objects
WHERE project_id = @project_id AND resource_id = @resource_id AND missing = 0;

-- name: DeleteMissingResourceObject :exec
-- DeleteMissingResourceObject deletes the missing object of the project
-- with the key, whichever resource's it is, as a new revision that has it
-- takes it (K8S-14).
DELETE FROM resource_objects
WHERE project_id = @project_id AND missing = 1 AND api_group = @api_group AND kind = @kind
  AND namespace = @namespace AND name = @name;

-- name: DeleteMissingResourceObjects :exec
-- DeleteMissingResourceObjects deletes the missing objects of the
-- project's resource, as a deploy or an undeploy says which the cluster
-- keeps (K8S-14).
DELETE FROM resource_objects
WHERE project_id = @project_id AND resource_id = @resource_id AND missing = 1;

-- name: CreateMissingResourceObject :exec
-- CreateMissingResourceObject stores a cluster-scoped object that the
-- project's resource's deploys left in the cluster, which its latest
-- revision no longer has: unless the project has the object already, as
-- the resource's revision, or another resource's, that has it again.
INSERT INTO resource_objects (project_id, resource_id, api_group, version, kind, namespace, name, missing)
VALUES (@project_id, @resource_id, @api_group, @version, @kind, @namespace, @name, 1)
ON CONFLICT (project_id, api_group, kind, namespace, name) DO NOTHING;

-- name: CreateResourceObject :exec
-- CreateResourceObject stores an object of the project's resource's latest
-- revision.
INSERT INTO resource_objects (project_id, resource_id, api_group, version, kind, namespace, name)
VALUES (@project_id, @resource_id, @api_group, @version, @kind, @namespace, @name);

-- name: ListResourceObjects :many
-- ListResourceObjects returns the objects of the project's resource's
-- latest revision, and its missing ones (K8S-14), by namespace, kind and
-- name.
SELECT * FROM resource_objects
WHERE project_id = @project_id AND resource_id = @resource_id
ORDER BY namespace, kind, name;

-- name: ProjectResourceObjects :many
-- ProjectResourceObjects returns the objects of every resource's latest
-- revision of the project, with their resources' names, but those of the
-- resource with the ID, as for the objects that another resource has: a
-- missing object isn't one (K8S-14).
SELECT o.api_group, o.kind, o.namespace, o.name, r.name AS resource_name
FROM resource_objects AS o
JOIN resources AS r ON r.project_id = o.project_id AND r.id = o.resource_id
WHERE o.project_id = @project_id AND o.resource_id <> @resource_id AND o.missing = 0
ORDER BY o.namespace, o.kind, o.name;

-- name: NamespaceResources :many
-- NamespaceResources returns the project's resources whose latest
-- revisions have an object in the namespace, by name (K8S-04).
SELECT DISTINCT r.id, r.name
FROM resources AS r
JOIN resource_objects AS o ON o.project_id = r.project_id AND o.resource_id = r.id
WHERE r.project_id = @project_id AND o.namespace = @namespace
ORDER BY r.name;

-- name: ResourceIDByName :one
-- ResourceIDByName returns the ID of the project's resource with the name.
SELECT id FROM resources
WHERE project_id = @project_id AND name = @name;

-- name: ProjectResourceDefaults :many
-- ProjectResourceDefaults returns the IDs, names and default namespaces of
-- the project's resources, for the classes that they name (K8S-11).
SELECT id, name, namespace
FROM resources
WHERE project_id = @project_id
ORDER BY name;

-- name: ProjectResourceNames :many
-- ProjectResourceNames returns the IDs and names of the project's
-- resources, for the views of its cluster (K8S-07).
SELECT id, name
FROM resources
WHERE project_id = @project_id
ORDER BY name;

-- name: GetResourceByName :one
-- GetResourceByName returns the project's resource with the name, as a
-- sync of its binding reads it (GIT-03).
SELECT * FROM resources
WHERE project_id = @project_id AND name = @name;

-- name: ListGitResources :many
-- ListGitResources returns the project's resources that the binding's
-- folder holds, by name, as a sync of the binding reads them (GIT-03).
SELECT id, name, git_path, git_detached, missing_from_git
FROM resources
WHERE project_id = @project_id AND git_binding_id = @git_binding_id
ORDER BY name;

-- name: CreateGitResource :one
-- CreateGitResource stores a new resource of a binding's folder, managed
-- by git, whose default namespace is its folder's, and returns it: its
-- revision 1 comes after.
INSERT INTO resources (id, project_id, name, description, namespace, created_at, created_by, updated_at, updated_by,
                       git_binding_id, git_path, git_commit, git_subject, git_hash)
VALUES (@id, @project_id, @name, '', @namespace, @created_at, @created_by, @created_at, @created_by,
        @git_binding_id, @git_path, @git_commit, @git_subject, @git_hash)
RETURNING *;

-- name: ApplyGitResource :one
-- ApplyGitResource records that a sync of the binding read the project's
-- resource's file, which git manages from then on: its default namespace,
-- the file's folder, where it is, the commit and the file's hash, and
-- whether its auto-deploy stays paused. It returns the resource.
UPDATE resources
SET namespace = @namespace,
    git_binding_id = @git_binding_id,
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

-- name: SetResourceMissingFromGit :exec
-- SetResourceMissingFromGit marks the project's resource with the ID as
-- missing from git: its file is gone. It's the same resource, so it keeps
-- when it last changed.
UPDATE resources
SET missing_from_git = 1
WHERE project_id = @project_id AND id = @id;

-- name: SetResourceGitDetached :one
-- SetResourceGitDetached detaches the project's resource with the ID from
-- git, or attaches it again, which forgets the file's hash, so that the
-- next sync compares the file with the latest revision; either ends a pause
-- of its auto-deploy. It returns the resource.
UPDATE resources
SET git_detached = @git_detached,
    git_hash = CASE WHEN @git_detached = 0 THEN NULL ELSE git_hash END,
    git_paused_at = NULL,
    git_paused_by = NULL,
    git_paused_reason = NULL,
    updated_at = @updated_at,
    updated_by = @updated_by
WHERE project_id = @project_id AND id = @id
RETURNING *;

-- name: PauseResourceAutoDeploy :execrows
-- PauseResourceAutoDeploy pauses the auto-deploy of the project's resource
-- with the ID, when git manages it, as a restore of an older revision does:
-- the next sync that finds its file changed resumes it.
UPDATE resources
SET git_paused_at = @git_paused_at,
    git_paused_by = @git_paused_by,
    git_paused_reason = @git_paused_reason
WHERE project_id = @project_id AND id = @id AND git_binding_id IS NOT NULL AND git_detached = 0;

-- name: ListAutoDeployPausedResources :many
-- ListAutoDeployPausedResources returns the project's resources that the
-- binding's folder holds, and whose auto-deploy a restore paused, by name.
SELECT id, name, git_path, git_paused_at, git_paused_by, git_paused_reason
FROM resources
WHERE project_id = @project_id AND git_binding_id = @git_binding_id AND git_detached = 0
  AND git_paused_at IS NOT NULL
ORDER BY name;
