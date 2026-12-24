-- name: SetCompanyDocs :exec
-- SetCompanyDocs records the commit that a sync of the binding read, and
-- when.
INSERT INTO company_docs (binding_id, commit_id, committed_at, synced_at)
VALUES (@binding_id, @commit_id, @committed_at, @synced_at)
ON CONFLICT (binding_id) DO UPDATE
SET commit_id = excluded.commit_id,
    committed_at = excluded.committed_at,
    synced_at = excluded.synced_at;

-- name: ListCompanyDocs :many
-- ListCompanyDocs returns the docs of every binding that has some, or of
-- the binding with the ID, with the binding's kind, project and folder, and
-- its repository's URL, in the order of the bindings' IDs.
-- unscoped: the docs of the platform and of every project, which the service shows only to whoever may read them.
SELECT d.binding_id, d.commit_id, d.committed_at, d.synced_at,
       b.kind, b.project_id, b.path, b.repository_id, r.url AS repository_url
FROM company_docs AS d
JOIN git_bindings AS b ON b.id = d.binding_id
JOIN git_repositories AS r ON r.id = b.repository_id
WHERE sqlc.narg('binding_id') IS NULL OR d.binding_id = sqlc.narg('binding_id')
ORDER BY d.binding_id;

-- name: UpsertCompanyDocsFile :exec
-- UpsertCompanyDocsFile records a file of the binding's folder, new or
-- changed, with its content when it's a page or an image of the docs.
INSERT INTO company_docs_files (binding_id, path, content, commit_id, committed_at)
VALUES (@binding_id, @path, @content, @commit_id, @committed_at)
ON CONFLICT (binding_id, path) DO UPDATE
SET content = excluded.content,
    commit_id = excluded.commit_id,
    committed_at = excluded.committed_at;

-- name: DeleteCompanyDocsFile :exec
-- DeleteCompanyDocsFile forgets a file of the binding's folder that has
-- gone.
DELETE FROM company_docs_files
WHERE binding_id = @binding_id AND path = @path;

-- name: ListCompanyDocsFiles :many
-- ListCompanyDocsFiles returns every file of the binding's folder, in the
-- order of their paths.
SELECT path, content, commit_id, committed_at
FROM company_docs_files
WHERE binding_id = @binding_id
ORDER BY path;
