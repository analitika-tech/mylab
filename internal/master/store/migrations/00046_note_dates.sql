-- A note's date (DESIGN §8.1, NOTE-02): when it's due, the alert that it
-- raises ahead of time, how often it repeats, and the history of its cycles.
--
-- notes, new columns:
--   due_at        when it's due, or NULL for none. A date without its alert
--                 is only shown and sorted by
--   alert         1 when the date raises the alert reminder_due (ALR-01)
--                 ahead of time, which needs a date
--   leads         the lead times before the date at which the alert fires,
--                 and then changes, a JSON array of seconds, the longest
--                 first: up to 5 with the alert, and empty without it
--   repeat_every  how often the date repeats, such as 12mo or 90d, or NULL
--                 for never: marking the note done moves its date on by it,
--                 counted from the date, and leaves the note open. It needs a
--                 date
--
-- The alerts' engine reads the open notes whose alert is on, and whose first
-- lead time has begun, every MYLAB_ALERTS_INTERVAL: the partial index holds
-- them.
--
-- note_cycles: each time that a note was marked done, with the date that it
-- had then: the history of what was done at each date, which reopening
-- doesn't change.
--   id        the cycle's ID, in order
--   note_id   the note, which deletes it with itself
--   due_at    the note's date when it was marked done, or NULL for none
--   done_at   when it was marked done, by whom, and the comment of what was
--   done_by   done, which may be empty
--   comment
--
-- alert_notification_queue: a platform note's alert is of no project, whose
-- project_id is '' (decided with the user on 2026-12-16), which the queue of
-- the notifications takes now, as alerts.project_id does: the table is
-- rebuilt, as it was but for that check, with its indexes.

-- +goose Up
ALTER TABLE notes ADD COLUMN due_at INTEGER;
ALTER TABLE notes ADD COLUMN alert INTEGER NOT NULL DEFAULT 0
    CHECK (alert IN (0, 1) AND (alert = 0 OR due_at IS NOT NULL));
ALTER TABLE notes ADD COLUMN leads TEXT NOT NULL DEFAULT '[]'
    CHECK (json_valid(leads) AND json_type(leads) = 'array' AND json_array_length(leads) <= 5
           AND (json_array_length(leads) > 0) = (alert = 1));
ALTER TABLE notes ADD COLUMN repeat_every TEXT
    CHECK (repeat_every IS NULL OR (due_at IS NOT NULL AND length(repeat_every) BETWEEN 2 AND 8));

-- The notes that may raise an alert, and those sorted by their date.
CREATE INDEX notes_alerting ON notes (due_at) WHERE alert = 1 AND state = 'open';
CREATE INDEX notes_due ON notes (project_id, due_at) WHERE due_at IS NOT NULL;

CREATE TABLE note_cycles (
    id      TEXT    NOT NULL PRIMARY KEY,
    note_id TEXT    NOT NULL REFERENCES notes (id) ON DELETE CASCADE,
    due_at  INTEGER,
    done_at INTEGER NOT NULL,
    done_by TEXT    NOT NULL REFERENCES users (id),
    comment TEXT    NOT NULL CHECK (length(comment) <= 10000)
) STRICT;

CREATE INDEX note_cycles_note ON note_cycles (note_id, id);

CREATE TABLE alert_notification_queue_new (
    id              TEXT    NOT NULL PRIMARY KEY,
    notification_id TEXT    NOT NULL REFERENCES alert_notifications (id) ON DELETE CASCADE,
    user_id         TEXT    NOT NULL REFERENCES users (id),
    channel         TEXT    NOT NULL CHECK (channel IN ('email', 'webhook')),
    alert_id        TEXT    NOT NULL REFERENCES alerts (id) ON DELETE CASCADE,
    project_id      TEXT    NOT NULL CHECK (length(project_id) <= 100),
    change          TEXT    NOT NULL CHECK (change IN ('firing', 'resolved')),
    alert           TEXT    NOT NULL CHECK (json_valid(alert) AND json_type(alert) = 'object'),
    queued_at       INTEGER NOT NULL,
    attempts        INTEGER NOT NULL DEFAULT 0 CHECK (attempts >= 0),
    next_attempt_at INTEGER NOT NULL,
    last_error      TEXT    CHECK (length(last_error) BETWEEN 1 AND 512)
) STRICT;

INSERT INTO alert_notification_queue_new (id, notification_id, user_id, channel, alert_id, project_id, change, alert,
                                          queued_at, attempts, next_attempt_at, last_error)
SELECT id, notification_id, user_id, channel, alert_id, project_id, change, alert, queued_at, attempts,
       next_attempt_at, last_error
FROM alert_notification_queue;

DROP TABLE alert_notification_queue;
ALTER TABLE alert_notification_queue_new RENAME TO alert_notification_queue;

-- The indexes of 00037_alert_notifications.sql, as they were.
CREATE INDEX alert_notification_queue_due ON alert_notification_queue (channel, next_attempt_at, id);
CREATE INDEX alert_notification_queue_user ON alert_notification_queue (user_id, channel, queued_at, id);
CREATE INDEX alert_notification_queue_notification ON alert_notification_queue (notification_id);
CREATE INDEX alert_notification_queue_alert ON alert_notification_queue (alert_id);
