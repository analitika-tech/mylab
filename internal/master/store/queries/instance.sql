-- name: GetInstanceMetadata :one
-- GetInstanceMetadata returns the instance metadata value called name.
SELECT value
FROM instance_metadata
WHERE name = @name;

-- name: CreateInstanceMetadata :exec
-- CreateInstanceMetadata stores a new instance metadata value called name.
INSERT INTO instance_metadata (name, value)
VALUES (@name, @value);
