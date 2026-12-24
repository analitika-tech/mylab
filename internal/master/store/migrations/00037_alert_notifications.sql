-- Personal alert notifications (DESIGN §8.1, ALR-03): each user's own
-- rules of how they're told about alerts, by email or by their own
-- webhook, which are never audited, and go with the user's account.
--
-- alert_notifications: a user's notification rules. None by default.
--   id             the rule's ID
--   user_id        whose it is
--   channel        email, to the user's address as it is when a message
--                  is sent, or webhook
--   webhook_url    a webhook's URL, sealed with the platform DEK: it can
--                  hold a chat server's token. NULL for email
--   webhook_host   the URL's host, with its port, which is all that the
--                  API shows of it. NULL for email
--   rule           the matchers, as a silence's, each NULL for any: a
--   project_id     rule matches an alert that matches every matcher that's
--   target_type    set, and with none, every alert that the user may read
--   target_id
--   min_severity   the lowest severity of the alerts that it matches
--   on_fired       whether it sends an alert that fires, or whose severity
--   on_resolved    goes up, and one that resolves: at least one
--   last_sent_at   when a message last went: a webhook's answered with
--                  2xx, an email's into the outbox
--   last_error     why a webhook's POST last failed, and when, in the
--   last_error_at  master's words: never what the server answered
--   created_at     when it was created
--
-- alert_notification_suppressed: the alerts that fired while a silence of
-- the rule's user matched them, so that the rule sent nothing. When the
-- silence ends while the alert still fires, the rule sends it then; when
-- the alert resolves first, the rule sends nothing of it, since its user
-- never heard that it fired.
--
-- alert_notification_queue: the changes of alerts that rules are to send.
-- The engine adds them in the transaction of the change, and the notifier
-- sends them: a webhook's at once, one POST each, retried as the email
-- outbox retries; an email's once its user's window, a minute from the
-- first change, has ended, one message each, or one for them all when
-- they're more than 10.
--   id               the queued change's ID, in order
--   notification_id  the rule that sends it, with which it's deleted
--   user_id          the rule's user
--   channel          the rule's channel
--   alert_id         the alert, with which it's deleted
--   project_id       the alert's project, whose access the notifier checks
--                    again as it sends
--   change           firing or resolved
--   alert            the alert as it was after the change, as a JSON object
--   queued_at        when it was queued
--   attempts         a webhook's failed POSTs so far, and when it's due
--   next_attempt_at
--   last_error       why its last POST failed

-- +goose Up
CREATE TABLE alert_notifications (
    id            TEXT    NOT NULL PRIMARY KEY,
    user_id       TEXT    NOT NULL REFERENCES users (id),
    channel       TEXT    NOT NULL CHECK (channel IN ('email', 'webhook')),
    webhook_url   BLOB,
    webhook_host  TEXT    CHECK (length(webhook_host) BETWEEN 1 AND 300),
    rule          TEXT    CHECK (length(rule) BETWEEN 1 AND 64),
    project_id    TEXT    CHECK (length(project_id) BETWEEN 1 AND 100),
    target_type   TEXT    CHECK (length(target_type) BETWEEN 1 AND 64),
    target_id     TEXT    CHECK (length(target_id) BETWEEN 1 AND 512),
    min_severity  TEXT    NOT NULL CHECK (min_severity IN ('warning', 'critical')),
    on_fired      INTEGER NOT NULL CHECK (on_fired IN (0, 1)),
    on_resolved   INTEGER NOT NULL CHECK (on_resolved IN (0, 1)),
    last_sent_at  INTEGER,
    last_error    TEXT    CHECK (length(last_error) BETWEEN 1 AND 512),
    last_error_at INTEGER,
    created_at    INTEGER NOT NULL,
    -- A webhook has its URL and host, and an email neither.
    CHECK ((channel = 'webhook') = (webhook_url IS NOT NULL)),
    CHECK ((channel = 'webhook') = (webhook_host IS NOT NULL)),
    CHECK (on_fired = 1 OR on_resolved = 1),
    CHECK ((last_error IS NULL) = (last_error_at IS NULL))
) STRICT;

CREATE INDEX alert_notifications_user ON alert_notifications (user_id, id);

CREATE TABLE alert_notification_suppressed (
    notification_id TEXT NOT NULL REFERENCES alert_notifications (id) ON DELETE CASCADE,
    alert_id        TEXT NOT NULL REFERENCES alerts (id) ON DELETE CASCADE,
    PRIMARY KEY (notification_id, alert_id)
) STRICT, WITHOUT ROWID;

CREATE INDEX alert_notification_suppressed_alert ON alert_notification_suppressed (alert_id);

CREATE TABLE alert_notification_queue (
    id              TEXT    NOT NULL PRIMARY KEY,
    notification_id TEXT    NOT NULL REFERENCES alert_notifications (id) ON DELETE CASCADE,
    user_id         TEXT    NOT NULL REFERENCES users (id),
    channel         TEXT    NOT NULL CHECK (channel IN ('email', 'webhook')),
    alert_id        TEXT    NOT NULL REFERENCES alerts (id) ON DELETE CASCADE,
    project_id      TEXT    NOT NULL CHECK (length(project_id) BETWEEN 1 AND 100),
    change          TEXT    NOT NULL CHECK (change IN ('firing', 'resolved')),
    alert           TEXT    NOT NULL CHECK (json_valid(alert) AND json_type(alert) = 'object'),
    queued_at       INTEGER NOT NULL,
    attempts        INTEGER NOT NULL DEFAULT 0 CHECK (attempts >= 0),
    next_attempt_at INTEGER NOT NULL,
    last_error      TEXT    CHECK (length(last_error) BETWEEN 1 AND 512)
) STRICT;

CREATE INDEX alert_notification_queue_due ON alert_notification_queue (channel, next_attempt_at, id);
CREATE INDEX alert_notification_queue_user ON alert_notification_queue (user_id, channel, queued_at, id);
CREATE INDEX alert_notification_queue_notification ON alert_notification_queue (notification_id);
CREATE INDEX alert_notification_queue_alert ON alert_notification_queue (alert_id);

