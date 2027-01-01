-- name: CreateOutboxMessage :exec
-- CreateOutboxMessage stores a new message, due at next_attempt_at.
INSERT INTO email_outbox (id, kind, message, next_attempt_at, enqueued_at)
VALUES (@id, @kind, @message, @next_attempt_at, @enqueued_at);

-- name: ListDueOutboxMessages :many
-- ListDueOutboxMessages returns up to row_limit of the messages due at now,
-- those due first before the others.
SELECT *
FROM email_outbox
WHERE next_attempt_at <= @now
ORDER BY next_attempt_at, id
LIMIT @row_limit;

-- name: ListOutboxMessages :many
-- ListOutboxMessages returns up to row_limit of the messages, due or not.
SELECT *
FROM email_outbox
ORDER BY id
LIMIT @row_limit;

-- name: DeleteOutboxMessage :execrows
-- DeleteOutboxMessage deletes the message with the ID.
DELETE FROM email_outbox
WHERE id = @id;

-- name: RecordOutboxFailure :execrows
-- RecordOutboxFailure records a failed send of the message with the ID: the
-- number of failures so far, when to try next, and why the send failed.
UPDATE email_outbox
SET attempts = @attempts,
    next_attempt_at = @next_attempt_at,
    last_error = CAST(@last_error AS TEXT)
WHERE id = @id;
