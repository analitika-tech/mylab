-- name: GetWebhookToken :one
-- GetWebhookToken returns the project's webhook token of the service.
SELECT * FROM webhook_tokens
WHERE project_id = @project_id AND service_name = @service_name;

-- name: GetWorkloadWebhookToken :one
-- GetWorkloadWebhookToken returns the project's webhook token of the
-- workload (K8S-09).
SELECT * FROM webhook_tokens
WHERE project_id = @project_id AND namespace = @namespace AND workload_kind = @workload_kind
  AND workload_name = @workload_name;

-- name: ListWebhookTokens :many
-- ListWebhookTokens returns the project's webhook tokens: the services', by
-- name, then the workloads', by namespace, kind and name.
SELECT * FROM webhook_tokens
WHERE project_id = @project_id
ORDER BY service_name IS NULL, service_name, namespace, workload_kind, workload_name;

-- name: FindWebhookToken :one
-- FindWebhookToken returns the project's webhook token of the service
-- whose hash is token_hash: the trigger's lookup, by the hash, never by
-- the token.
SELECT * FROM webhook_tokens
WHERE token_hash = @token_hash AND project_id = @project_id AND service_name = @service_name;

-- name: FindWorkloadWebhookToken :one
-- FindWorkloadWebhookToken returns the project's webhook token of the
-- workload whose hash is token_hash, as FindWebhookToken does a service's.
SELECT * FROM webhook_tokens
WHERE token_hash = @token_hash AND project_id = @project_id AND namespace = @namespace
  AND workload_kind = @workload_kind AND workload_name = @workload_name;

-- name: GetWebhookTokenPAT :one
-- GetWebhookTokenPAT returns the personal access token with which the
-- project's webhook token with the ID was created or rotated, or NULL: a
-- queued refresh that it triggered checks it again as it starts
-- (LATER-01).
SELECT pat_id FROM webhook_tokens
WHERE project_id = @project_id AND id = @id;

-- name: CreateWebhookToken :one
-- CreateWebhookToken stores the project's webhook token of the service, or
-- of the workload (K8S-09), and returns it.
INSERT INTO webhook_tokens (id, project_id, service_name, namespace, workload_kind, workload_name, token_hash,
                            created_at, created_by, pat_id)
VALUES (@id, @project_id, sqlc.narg(service_name), sqlc.narg(namespace), sqlc.narg(workload_kind),
        sqlc.narg(workload_name), @token_hash, @created_at, @created_by, sqlc.narg(pat_id))
RETURNING *;

-- name: DeleteWebhookToken :one
-- DeleteWebhookToken deletes the project's webhook token of the service,
-- and returns it.
DELETE FROM webhook_tokens
WHERE project_id = @project_id AND service_name = @service_name
RETURNING *;

-- name: DeleteWorkloadWebhookToken :one
-- DeleteWorkloadWebhookToken deletes the project's webhook token of the
-- workload, and returns it.
DELETE FROM webhook_tokens
WHERE project_id = @project_id AND namespace = @namespace AND workload_kind = @workload_kind
  AND workload_name = @workload_name
RETURNING *;

-- name: UseWebhookToken :exec
-- UseWebhookToken records a trigger's use of the project's webhook token:
-- when, from where, and its outcome, with why for ignored.
UPDATE webhook_tokens
SET last_used_at = @last_used_at, last_used_ip = sqlc.narg(last_used_ip), last_outcome = @last_outcome,
    last_reason = sqlc.narg(last_reason)
WHERE project_id = @project_id AND id = @id;
