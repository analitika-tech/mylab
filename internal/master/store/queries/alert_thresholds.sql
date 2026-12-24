-- name: CreateAlertThreshold :exec
-- CreateAlertThreshold stores a user's threshold.
INSERT INTO alert_thresholds (
    id, user_id, rule, above, for_seconds, project_id, target_type, target_id, created_at, updated_at
) VALUES (
    @id, @user_id, @rule, @above, @for_seconds, @project_id, @target_type, @target_id, @created_at, @updated_at
);

-- name: UpdateAlertThreshold :exec
-- UpdateAlertThreshold changes the level and the duration of a user's
-- threshold.
-- unscoped: a user's own threshold, of any project or of none.
UPDATE alert_thresholds
SET above = @above, for_seconds = @for_seconds, updated_at = @updated_at
WHERE user_id = @user_id AND id = @id;

-- name: GetUserAlertThresholdByKey :one
-- GetUserAlertThresholdByKey returns the user's threshold of the rule for
-- the project and the target, each NULL for any.
-- unscoped: a user's own threshold, of any project or of none.
SELECT *
FROM alert_thresholds
WHERE user_id = @user_id AND rule = @rule
  AND coalesce(project_id, '') = coalesce(sqlc.narg('project_id'), '')
  AND coalesce(target_type, '') = coalesce(sqlc.narg('target_type'), '')
  AND coalesce(target_id, '') = coalesce(sqlc.narg('target_id'), '');

-- name: GetUserAlertThreshold :one
-- GetUserAlertThreshold returns the user's threshold with the ID.
-- unscoped: a user's own threshold, of any project or of none.
SELECT *
FROM alert_thresholds
WHERE user_id = @user_id AND id = @id;

-- name: ListUserAlertThresholds :many
-- ListUserAlertThresholds returns up to row_limit of the user's thresholds,
-- in the order of their IDs, from the one after after_id.
-- unscoped: a user's own thresholds, of any project or of none.
SELECT *
FROM alert_thresholds
WHERE user_id = @user_id AND id > @after_id
ORDER BY id
LIMIT @row_limit;

-- name: CountUserAlertThresholds :one
-- CountUserAlertThresholds returns how many thresholds the user has.
-- unscoped: a user's own thresholds, of any project or of none.
SELECT count(*)
FROM alert_thresholds
WHERE user_id = @user_id;

-- name: DeleteUserAlertThreshold :execrows
-- DeleteUserAlertThreshold deletes the user's threshold with the ID, with
-- the states that it made.
-- unscoped: a user's own threshold, of any project or of none.
DELETE FROM alert_thresholds
WHERE user_id = @user_id AND id = @id;

-- name: DeleteUserAlertThresholds :exec
-- DeleteUserAlertThresholds deletes every threshold of the user, whose
-- account is removed, with the states that they made.
-- unscoped: a user's own thresholds, of any project or of none.
DELETE FROM alert_thresholds
WHERE user_id = @user_id;

-- name: ListAlertThresholdsOfRule :many
-- ListAlertThresholdsOfRule returns every user's thresholds of the rule,
-- in the order of their IDs, which the engine applies to the rule's alerts.
-- unscoped: every user's thresholds, of any project, which the engine
-- applies to every project's alerts.
SELECT *
FROM alert_thresholds
WHERE rule = @rule
ORDER BY id;

-- name: ListUserAlertThresholdsOfRule :many
-- ListUserAlertThresholdsOfRule returns the user's thresholds of the rule.
-- unscoped: a user's own thresholds, of any project or of none.
SELECT *
FROM alert_thresholds
WHERE user_id = @user_id AND rule = @rule
ORDER BY id;

-- name: ListActiveAlertsOfRule :many
-- ListActiveAlertsOfRule returns the pending and firing alerts of the rule,
-- which a threshold's change applies to at once.
-- unscoped: every project's alerts, whose access the caller's list checks.
SELECT *
FROM alerts
WHERE rule = @rule AND state != 'resolved'
ORDER BY id;

-- name: ListAlertThresholdStates :many
-- ListAlertThresholdStates returns the states of the alert, one per user
-- whose threshold applies to it.
-- unscoped: every user's states of an alert, which the engine keeps.
SELECT *
FROM alert_threshold_states
WHERE alert_id = @alert_id
ORDER BY user_id;

-- name: GetAlertThresholdState :one
-- GetAlertThresholdState returns the user's state of the alert.
-- unscoped: a user's own state of an alert, whose access the caller
-- checks.
SELECT *
FROM alert_threshold_states
WHERE alert_id = @alert_id AND user_id = @user_id;

-- name: SetAlertThresholdState :exec
-- SetAlertThresholdState stores the user's state of the alert, replacing
-- the one that it had.
INSERT INTO alert_threshold_states (alert_id, user_id, threshold_id, over_since, hidden)
VALUES (@alert_id, @user_id, @threshold_id, @over_since, @hidden)
ON CONFLICT (alert_id, user_id) DO UPDATE
SET threshold_id = excluded.threshold_id, over_since = excluded.over_since, hidden = excluded.hidden;

-- name: DeleteAlertThresholdState :exec
-- DeleteAlertThresholdState deletes the user's state of the alert.
-- unscoped: a user's own state of an alert, of any project.
DELETE FROM alert_threshold_states
WHERE alert_id = @alert_id AND user_id = @user_id;
