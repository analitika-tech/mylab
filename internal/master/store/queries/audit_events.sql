-- name: CreateAuditEvent :exec
-- CreateAuditEvent stores an audit event.
INSERT INTO audit_events (
    id, occurred_at, actor_type, actor_id, actor_email, actor_token_id, project_id, action,
    target_type, target_id, outcome, ip, user_agent, details
) VALUES (
    @id, @occurred_at, @actor_type, @actor_id, @actor_email, @actor_token_id, @project_id, @action,
    @target_type, @target_id, @outcome, @ip, @user_agent, @details
);

-- name: ListAuditEvents :many
-- ListAuditEvents returns up to row_limit audit events, newest first, from
-- those before before_id, an event's ID or one that sorts after every ID.
-- Each filter that isn't NULL selects the events that match it: the actor's
-- type and ID, a prefix of the action, the target's type and ID, the
-- outcome, and when they occurred, from since and before until.
-- unscoped: audit.read_all lists the events of every project, and of none;
-- ListProjectAuditEvents lists a project's.
SELECT *
FROM audit_events
WHERE id < @before_id
  AND (sqlc.narg('actor_type') IS NULL OR actor_type = sqlc.narg('actor_type'))
  AND (sqlc.narg('actor_id') IS NULL OR actor_id = sqlc.narg('actor_id'))
  AND (sqlc.narg('action_prefix') IS NULL OR substr(action, 1, length(sqlc.narg('action_prefix'))) = sqlc.narg('action_prefix'))
  AND (sqlc.narg('target_type') IS NULL OR target_type = sqlc.narg('target_type'))
  AND (sqlc.narg('target_id') IS NULL OR target_id = sqlc.narg('target_id'))
  AND (sqlc.narg('outcome') IS NULL OR outcome = sqlc.narg('outcome'))
  AND (sqlc.narg('since') IS NULL OR occurred_at >= sqlc.narg('since'))
  AND (sqlc.narg('until') IS NULL OR occurred_at < sqlc.narg('until'))
ORDER BY id DESC
LIMIT @row_limit;

-- name: ListProjectAuditEvents :many
-- ListProjectAuditEvents is ListAuditEvents for one project's events.
SELECT *
FROM audit_events
WHERE project_id = @project_id
  AND id < @before_id
  AND (sqlc.narg('actor_type') IS NULL OR actor_type = sqlc.narg('actor_type'))
  AND (sqlc.narg('actor_id') IS NULL OR actor_id = sqlc.narg('actor_id'))
  AND (sqlc.narg('action_prefix') IS NULL OR substr(action, 1, length(sqlc.narg('action_prefix'))) = sqlc.narg('action_prefix'))
  AND (sqlc.narg('target_type') IS NULL OR target_type = sqlc.narg('target_type'))
  AND (sqlc.narg('target_id') IS NULL OR target_id = sqlc.narg('target_id'))
  AND (sqlc.narg('outcome') IS NULL OR outcome = sqlc.narg('outcome'))
  AND (sqlc.narg('since') IS NULL OR occurred_at >= sqlc.narg('since'))
  AND (sqlc.narg('until') IS NULL OR occurred_at < sqlc.narg('until'))
ORDER BY id DESC
LIMIT @row_limit;

-- name: ListTargetAuditEvents :many
-- ListTargetAuditEvents returns up to row_limit of the successful audit
-- events about the target, newest first, from those before before_id: a
-- note's timeline (NOTE-03), which merges those of the note and of each
-- resource that it references.
-- unscoped: a platform note's timeline reads the events of the platform's
-- resources, of no project, and of any project's workers and join tokens,
-- for a reader who holds audit.read_all; ListProjectTargetAuditEvents reads
-- a project note's.
SELECT *
FROM audit_events
WHERE target_type = @target_type
  AND target_id = @target_id
  AND outcome = 'success'
  AND id < @before_id
ORDER BY id DESC
LIMIT @row_limit;

-- name: ListProjectTargetAuditEvents :many
-- ListProjectTargetAuditEvents is ListTargetAuditEvents for one project's
-- events.
SELECT *
FROM audit_events
WHERE project_id = @project_id
  AND target_type = @target_type
  AND target_id = @target_id
  AND outcome = 'success'
  AND id < @before_id
ORDER BY id DESC
LIMIT @row_limit;

-- name: DeleteAuditEventsBefore :execrows
-- DeleteAuditEventsBefore deletes up to row_limit of the audit events that
-- occurred before a time, the oldest first.
-- unscoped: retention applies to the events of every project, and of none.
DELETE FROM audit_events
WHERE id IN (
    SELECT old.id
    FROM audit_events AS old
    WHERE old.occurred_at < @before
    ORDER BY old.occurred_at
    LIMIT @row_limit
);
