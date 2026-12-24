-- name: CreateSSHKey :one
-- CreateSSHKey stores a new SSH key, whose private key is sealed, and
-- returns it.
INSERT INTO ssh_keys (id, project_id, name, description, key_type, public_key, fingerprint, private_key,
                      created_at, created_by, updated_at, updated_by)
VALUES (@id, @project_id, @name, @description, @key_type, @public_key, @fingerprint, @private_key,
        @created_at, @created_by, @updated_at, @updated_by)
RETURNING *;

-- name: GetSSHKey :one
-- GetSSHKey returns the SSH key of the project with the ID.
SELECT *
FROM ssh_keys
WHERE project_id = @project_id AND id = @id;

-- name: ListSSHKeys :many
-- ListSSHKeys returns up to row_limit of the project's SSH keys, in the
-- order of their IDs, from the one after after_id.
SELECT *
FROM ssh_keys
WHERE project_id = @project_id AND id > @after_id
ORDER BY id
LIMIT @row_limit;

-- name: ListSSHKeyPrivateKeys :many
-- ListSSHKeyPrivateKeys returns the IDs and the sealed private keys of
-- every SSH key of the project, in the order of their IDs.
SELECT id, private_key
FROM ssh_keys
WHERE project_id = @project_id
ORDER BY id;

-- name: UpdateSSHKey :one
-- UpdateSSHKey sets the name and the description of the project's SSH key
-- with the ID, and who changed them when, and returns the key. The key
-- material never changes.
UPDATE ssh_keys
SET name = @name,
    description = @description,
    updated_at = @updated_at,
    updated_by = @updated_by
WHERE project_id = @project_id AND id = @id
RETURNING *;

-- name: DeleteSSHKey :one
-- DeleteSSHKey deletes the project's SSH key with the ID, and returns it.
DELETE FROM ssh_keys
WHERE project_id = @project_id AND id = @id
RETURNING *;
