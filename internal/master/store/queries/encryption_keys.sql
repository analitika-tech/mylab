-- name: GetPlatformEncryptionKey :one
-- GetPlatformEncryptionKey returns the platform DEK.
-- unscoped: the platform DEK belongs to no project.
SELECT *
FROM encryption_keys
WHERE scope = 'platform';

-- name: GetProjectEncryptionKey :one
-- GetProjectEncryptionKey returns the project's DEK.
SELECT *
FROM encryption_keys
WHERE project_id = @project_id;

-- name: GetEncryptionKey :one
-- GetEncryptionKey returns the DEK with the ID.
-- unscoped: a ciphertext names its DEK by ID, and opening it checks that the
-- DEK is the field's project's.
SELECT *
FROM encryption_keys
WHERE id = @id;

-- name: ListEncryptionKeys :many
-- ListEncryptionKeys returns every DEK, in the order of their IDs.
-- unscoped: rotation re-wraps every DEK.
SELECT *
FROM encryption_keys
ORDER BY id;

-- name: ListEncryptionKeyKEKs :many
-- ListEncryptionKeyKEKs returns the IDs of the KEKs that wrap the DEKs.
-- unscoped: the startup check covers every DEK.
SELECT DISTINCT kek_id
FROM encryption_keys
ORDER BY kek_id;

-- name: CreateEncryptionKey :exec
-- CreateEncryptionKey stores a new wrapped DEK.
INSERT INTO encryption_keys (id, scope, project_id, kek_id, wrapped_key, created_at)
VALUES (@id, @scope, @project_id, @kek_id, @wrapped_key, @created_at);

-- name: RewrapEncryptionKey :execrows
-- RewrapEncryptionKey replaces the DEK's wrapping, which the KEK it names
-- wrapped before, by a wrapping under another KEK.
-- unscoped: rotation re-wraps every DEK.
UPDATE encryption_keys
SET kek_id = @new_kek_id,
    wrapped_key = @wrapped_key,
    rotated_at = @rotated_at
WHERE id = @id AND kek_id = @old_kek_id;

-- name: DeleteProjectEncryptionKey :execrows
-- DeleteProjectEncryptionKey deletes the project's DEK.
DELETE FROM encryption_keys
WHERE project_id = @project_id;
