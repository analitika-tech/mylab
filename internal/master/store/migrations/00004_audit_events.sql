-- Audit events (DESIGN §6.5): who did what, to what, and how it ended.
--
--   id           the event's ID, a UUIDv7: IDs sort in the order the events
--                were recorded
--   occurred_at  when the event was recorded
--   actor_type   user, worker, system or anonymous
--   actor_id     the user's or the worker's ID
--   actor_email  a user's email address when the event was recorded
--   project_id   the project that the event concerns, NULL for the platform
--   action       what happened, such as auth.signed_in (internal/master/audit
--                lists the actions)
--   target_type  the type of what it happened to, such as user
--   target_id    its ID
--   outcome      success, denied or failed
--   ip           the client's IP address
--   user_agent   the client's User-Agent, cut to 512 bytes
--   details      a JSON object, {} when there are none. It never holds a
--                secret value.
--
-- Nothing here is a foreign key, on purpose: the history outlives the users,
-- workers and projects it names. A daily job deletes the events older than
-- MYLAB_AUDIT_RETENTION.

-- +goose Up
CREATE TABLE audit_events (
    id          TEXT    NOT NULL PRIMARY KEY,
    occurred_at INTEGER NOT NULL,
    actor_type  TEXT    NOT NULL CHECK (actor_type IN ('user', 'worker', 'system', 'anonymous')),
    actor_id    TEXT,
    actor_email TEXT,
    project_id  TEXT,
    action      TEXT    NOT NULL,
    target_type TEXT,
    target_id   TEXT,
    outcome     TEXT    NOT NULL CHECK (outcome IN ('success', 'denied', 'failed')),
    ip          TEXT,
    user_agent  TEXT,
    details     TEXT    NOT NULL DEFAULT '{}' CHECK (json_valid(details) AND json_type(details) = 'object')
) STRICT;

-- A project's events, newest first.
CREATE INDEX audit_events_project ON audit_events (project_id, id) WHERE project_id IS NOT NULL;
-- The retention job deletes by time.
CREATE INDEX audit_events_occurred_at ON audit_events (occurred_at);
