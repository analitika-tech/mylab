-- name: CreateAlertNotification :exec
-- CreateAlertNotification stores a user's notification rule.
INSERT INTO alert_notifications (
    id, user_id, channel, webhook_url, webhook_host, rule, project_id, target_type, target_id, min_severity,
    on_fired, on_resolved, created_at
) VALUES (
    @id, @user_id, @channel, @webhook_url, @webhook_host, @rule, @project_id, @target_type, @target_id, @min_severity,
    @on_fired, @on_resolved, @created_at
);

-- name: ListUserAlertNotifications :many
-- ListUserAlertNotifications returns up to row_limit of the user's rules,
-- in the order of their IDs, from the one after after_id.
-- unscoped: a user's own rules, of any project or of none.
SELECT *
FROM alert_notifications
WHERE user_id = @user_id AND id > @after_id
ORDER BY id
LIMIT @row_limit;

-- name: CountUserAlertNotifications :one
-- CountUserAlertNotifications returns how many rules the user has.
-- unscoped: a user's own rules, of any project or of none.
SELECT count(*)
FROM alert_notifications
WHERE user_id = @user_id;

-- name: GetUserAlertNotification :one
-- GetUserAlertNotification returns the user's rule with the ID.
-- unscoped: a user's own rule, of any project or of none.
SELECT *
FROM alert_notifications
WHERE user_id = @user_id AND id = @id;

-- name: GetAlertNotification :one
-- GetAlertNotification returns the rule with the ID, whoever's it is, as
-- the notifier sends its messages.
-- unscoped: the notifier sends every user's messages.
SELECT *
FROM alert_notifications
WHERE id = @id;

-- name: ListAlertNotifications :many
-- ListAlertNotifications returns every user's rules, which the engine
-- matches each change of an alert against.
-- unscoped: the engine matches every user's rules.
SELECT *
FROM alert_notifications
ORDER BY id;

-- name: DeleteUserAlertNotification :execrows
-- DeleteUserAlertNotification deletes the user's rule with the ID, with
-- what it has queued.
-- unscoped: a user's own rule, of any project or of none.
DELETE FROM alert_notifications
WHERE user_id = @user_id AND id = @id;

-- name: DeleteUserAlertNotifications :exec
-- DeleteUserAlertNotifications deletes every rule of the user, whose
-- account is removed, with what they have queued.
-- unscoped: a user's own rules, of any project or of none.
DELETE FROM alert_notifications
WHERE user_id = @user_id;

-- name: RecordAlertNotificationSent :exec
-- RecordAlertNotificationSent records that the rule with the ID sent a
-- message at the time at.
-- unscoped: the notifier sends every user's messages.
UPDATE alert_notifications
SET last_sent_at = @at
WHERE id = @id;

-- name: RecordAlertNotificationError :exec
-- RecordAlertNotificationError records why the rule with the ID failed to
-- send a message at the time at.
-- unscoped: the notifier sends every user's messages.
UPDATE alert_notifications
SET last_error = @last_error, last_error_at = @at
WHERE id = @id;

-- name: SuppressAlertNotification :exec
-- SuppressAlertNotification records that a silence of the rule's user held
-- back the alert's firing.
INSERT INTO alert_notification_suppressed (notification_id, alert_id)
VALUES (@notification_id, @alert_id)
ON CONFLICT DO NOTHING;

-- name: AlertNotificationSuppressed :one
-- AlertNotificationSuppressed reports whether a silence held back the
-- alert's firing from the rule.
SELECT EXISTS (
    SELECT 1
    FROM alert_notification_suppressed
    WHERE notification_id = @notification_id AND alert_id = @alert_id
);

-- name: UnsuppressAlertNotification :exec
-- UnsuppressAlertNotification forgets that a silence held back the alert's
-- firing from the rule.
DELETE FROM alert_notification_suppressed
WHERE notification_id = @notification_id AND alert_id = @alert_id;

-- name: UnsuppressAlert :exec
-- UnsuppressAlert forgets every rule's held-back firing of the alert,
-- which resolved.
DELETE FROM alert_notification_suppressed
WHERE alert_id = @alert_id;

-- name: ListSuppressedFiringAlerts :many
-- ListSuppressedFiringAlerts returns the user's rules' held-back firings
-- of the alerts that still fire, each with the rule and the alert.
-- unscoped: a user's own rules, and the alerts of any project, whose
-- access the engine checks.
SELECT sqlc.embed(n), sqlc.embed(a)
FROM alert_notification_suppressed s
JOIN alert_notifications n ON n.id = s.notification_id
JOIN alerts a ON a.id = s.alert_id
WHERE n.user_id = @user_id AND a.state = 'firing'
ORDER BY a.id, n.id;

-- name: QueueAlertNotification :exec
-- QueueAlertNotification queues a change of an alert for a rule to send.
INSERT INTO alert_notification_queue (
    id, notification_id, user_id, channel, alert_id, project_id, change, alert, queued_at, next_attempt_at
) VALUES (
    @id, @notification_id, @user_id, @channel, @alert_id, @project_id, @change, @alert, @queued_at, @queued_at
);

-- name: ListDueAlertWebhooks :many
-- ListDueAlertWebhooks returns up to row_limit of the queued changes of
-- webhooks that are due at the time now, the earliest first.
-- unscoped: the notifier sends every user's messages, and checks their
-- access as it does.
SELECT *
FROM alert_notification_queue
WHERE channel = 'webhook' AND next_attempt_at <= @now
ORDER BY next_attempt_at, id
LIMIT @row_limit;

-- name: ListAlertEmailWindowsEnded :many
-- ListAlertEmailWindowsEnded returns the users whose first queued change
-- of an email was queued at or before the time before, so that its window
-- has ended, with that change's time.
-- unscoped: the notifier sends every user's messages.
SELECT user_id, CAST(min(queued_at) AS INTEGER) AS first_queued_at
FROM alert_notification_queue
WHERE channel = 'email'
GROUP BY user_id
HAVING min(queued_at) <= @before
ORDER BY user_id;

-- name: ListUserQueuedAlertEmails :many
-- ListUserQueuedAlertEmails returns the user's queued changes of emails
-- that were queued before the time before, in order.
-- unscoped: the notifier sends every user's messages, and checks their
-- access as it does.
SELECT *
FROM alert_notification_queue
WHERE user_id = @user_id AND channel = 'email' AND queued_at < @before
ORDER BY queued_at, id;

-- name: DeleteQueuedAlertEmails :execrows
-- DeleteQueuedAlertEmails deletes every queued change of an email, since
-- email isn't set up, and returns how many there were.
-- unscoped: the notifier sends every user's messages.
DELETE FROM alert_notification_queue
WHERE channel = 'email';

-- name: DeleteQueuedAlertNotification :execrows
-- DeleteQueuedAlertNotification deletes a queued change, which was sent,
-- given up on, or isn't for its user any more.
-- unscoped: the notifier sends every user's messages, by the queued change's ID.
DELETE FROM alert_notification_queue
WHERE id = @id;

-- name: RecordQueuedAlertNotificationFailure :exec
-- RecordQueuedAlertNotificationFailure records a failed POST of a queued
-- change, which is due again at next_attempt_at.
-- unscoped: the notifier sends every user's messages, by the queued change's ID.
UPDATE alert_notification_queue
SET attempts = @attempts, next_attempt_at = @next_attempt_at, last_error = @last_error
WHERE id = @id;

-- name: DeferQueuedAlertWebhooks :exec
-- DeferQueuedAlertWebhooks makes the rule's queued changes due no earlier
-- than next_attempt_at, once one of them failed, so that a webhook that
-- fails isn't tried for each of them in turn.
-- unscoped: a rule's queue holds changes of any project that its user may read.
UPDATE alert_notification_queue
SET next_attempt_at = max(next_attempt_at, CAST(@next_attempt_at AS INTEGER))
WHERE notification_id = @notification_id;
