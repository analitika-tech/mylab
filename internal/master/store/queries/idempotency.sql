-- name: GetIdempotencyKey :one
-- GetIdempotencyKey returns the principal's idempotency key.
SELECT request_hash, created_at, response_status, response_header, response_body
FROM idempotency_keys
WHERE principal = @principal AND idempotency_key = @idempotency_key;

-- name: PutIdempotencyKey :exec
-- PutIdempotencyKey records the principal's idempotency key for a request
-- in flight, replacing an expired one.
INSERT INTO idempotency_keys (principal, idempotency_key, request_hash, created_at)
VALUES (@principal, @idempotency_key, @request_hash, @created_at)
ON CONFLICT (principal, idempotency_key) DO UPDATE
SET request_hash = excluded.request_hash,
    created_at = excluded.created_at,
    response_status = NULL,
    response_header = NULL,
    response_body = NULL;

-- name: CompleteIdempotencyKey :execrows
-- CompleteIdempotencyKey stores the response of the request in flight with
-- the principal's idempotency key.
UPDATE idempotency_keys
SET response_status = @response_status,
    response_header = @response_header,
    response_body = @response_body
WHERE principal = @principal AND idempotency_key = @idempotency_key AND response_status IS NULL;

-- name: DeleteInFlightIdempotencyKey :execrows
-- DeleteInFlightIdempotencyKey deletes the principal's idempotency key while
-- its request is in flight.
DELETE FROM idempotency_keys
WHERE principal = @principal AND idempotency_key = @idempotency_key AND response_status IS NULL;

-- name: DeleteIdempotencyKeysCreatedBefore :execrows
-- DeleteIdempotencyKeysCreatedBefore deletes the idempotency keys created
-- before a time.
DELETE FROM idempotency_keys
WHERE created_at < @before;

-- name: DeleteAllInFlightIdempotencyKeys :execrows
-- DeleteAllInFlightIdempotencyKeys deletes every idempotency key whose
-- request is in flight.
DELETE FROM idempotency_keys
WHERE response_status IS NULL;
