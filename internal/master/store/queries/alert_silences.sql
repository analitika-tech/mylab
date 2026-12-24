-- name: CreateAlertSilence :exec
-- CreateAlertSilence stores a user's silence.
INSERT INTO alert_silences (
    id, user_id, rule, project_id, target_type, target_id, severity, expires_at, until_alert_id, comment,
    created_at, updated_at
) VALUES (
    @id, @user_id, @rule, @project_id, @target_type, @target_id, @severity, @expires_at, @until_alert_id, @comment,
    @created_at, @updated_at
);

-- name: ListUserAlertSilences :many
-- ListUserAlertSilences returns up to row_limit of the user's silences, in
-- the order of their IDs, from the one after after_id.
-- unscoped: a user's own silences, of any project or of none.
SELECT *
FROM alert_silences
WHERE user_id = @user_id AND id > @after_id
ORDER BY id
LIMIT @row_limit;

-- name: ActiveUserAlertSilences :many
-- ActiveUserAlertSilences returns the user's silences that haven't
-- expired at the time now.
-- unscoped: a user's own silences, of any project or of none.
SELECT *
FROM alert_silences
WHERE user_id = @user_id AND (expires_at IS NULL OR expires_at > @now)
ORDER BY id;

-- name: CountUserAlertSilences :one
-- CountUserAlertSilences returns how many silences the user has.
-- unscoped: a user's own silences, of any project or of none.
SELECT count(*)
FROM alert_silences
WHERE user_id = @user_id;

-- name: GetUserAlertSilence :one
-- GetUserAlertSilence returns the user's silence with the ID.
-- unscoped: a user's own silence, of any project or of none.
SELECT *
FROM alert_silences
WHERE user_id = @user_id AND id = @id;

-- name: UpdateUserAlertSilence :exec
-- UpdateUserAlertSilence changes the comment and the expiry of the user's
-- silence with the ID.
-- unscoped: a user's own silence, of any project or of none.
UPDATE alert_silences
SET comment        = @comment,
    expires_at     = @expires_at,
    until_alert_id = @until_alert_id,
    updated_at     = @updated_at
WHERE user_id = @user_id AND id = @id;

-- name: DeleteUserAlertSilence :execrows
-- DeleteUserAlertSilence deletes the user's silence with the ID.
-- unscoped: a user's own silence, of any project or of none.
DELETE FROM alert_silences
WHERE user_id = @user_id AND id = @id;

-- name: DeleteUserAlertSilences :exec
-- DeleteUserAlertSilences deletes every silence of the user, whose account
-- is removed.
-- unscoped: a user's own silences, of any project or of none.
DELETE FROM alert_silences
WHERE user_id = @user_id;

-- name: DeleteExpiredAlertSilences :many
-- DeleteExpiredAlertSilences deletes the silences that expired at or before
-- the time now, and returns them.
-- unscoped: every user's expired silences.
DELETE FROM alert_silences
WHERE expires_at <= @now
RETURNING *;

-- name: DeleteAlertSilencesUntil :many
-- DeleteAlertSilencesUntil deletes the silences that last until the alert
-- with the ID resolves, which it did, and returns them.
-- unscoped: every user's silences of the alert.
DELETE FROM alert_silences
WHERE until_alert_id = @alert_id
RETURNING *;

-- name: GetAlertView :one
-- GetAlertView returns the user's saved filters of the alerts.
SELECT *
FROM alert_views
WHERE user_id = @user_id;

-- name: SetAlertView :exec
-- SetAlertView saves the user's filters of the alerts.
INSERT INTO alert_views (user_id, filters, updated_at)
VALUES (@user_id, @filters, @updated_at)
ON CONFLICT (user_id) DO UPDATE SET filters = excluded.filters, updated_at = excluded.updated_at;

-- name: DeleteAlertView :exec
-- DeleteAlertView deletes the user's saved filters, whose account is
-- removed.
DELETE FROM alert_views
WHERE user_id = @user_id;
