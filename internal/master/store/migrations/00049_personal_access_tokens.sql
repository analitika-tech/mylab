-- Personal access tokens (DESIGN §6.3, LATER-01): named, expiring bearer
-- tokens of a user, mlp_ and 52 characters, which a user creates with a
-- session for scripts and CI. A token works per project: it may do only
-- what its user may do now, what its project permissions name, and only in
-- its projects. The master keeps only the token's hash.
--
-- personal_access_tokens: the tokens.
--   id                  the token's ID
--   user_id             whose token it is
--   name                what its user calls it: 1 to 100 characters, unique
--                       among the user's active tokens, which the service
--                       checks, since a token's expiry is a time
--   token_hash          the SHA-256 of the token, in hex
--   permissions         the project permissions of the catalog that it may
--                       use: a JSON array of their names, sorted, never
--                       empty
--   project_ids         the projects to which it's limited: a JSON array
--                       of their IDs, sorted, never empty. A project
--                       that's deleted since stays in it, and matches
--                       nothing
--   expires_at          when it expires: 1 to 366 days after its creation
--   created_at          when it was created
--   last_used_at        when a request last used it, written at most once
--   last_used_ip        a minute, and that request's client IP address, or
--                       NULL before its first use
--   expiry_notified_at  when its user was emailed that it expires within 7
--                       days, or NULL before
--   revoked_at          when it was revoked, why, and by whom: the user who
--   revoked_reason      revoked it, or who disabled or removed its user, or
--   revoked_by          NULL for the master itself. revoked_reason is
--                       revoked_by_user, revoked_by_admin, user_disabled or
--                       user_removed
-- A job deletes the tokens that were revoked or expired more than 30 days
-- ago: the audit log keeps their history.
--
-- audit_events gains actor_token_id: the personal access token with which
-- the actor, a user, made the request that the event records, or NULL.
--
-- What acts later on its own stops with the token that set it up: a
-- revoked or expired token does nothing more. git_bindings, alert_checks,
-- webhook_tokens and join_tokens gain pat_id: the token with which the
-- binding was created or last resumed, the check created or last changed,
-- the webhook created or last rotated, and the join token created through
-- the API, or NULL for a session. While that token is revoked or expired, a
-- binding pauses, a check is skipped, with skipped_at and skipped_reason,
-- and a webhook's trigger is ignored; a change with a session or another
-- active token takes the binding, the check or the webhook over. A join
-- token is revoked with its token, and never expires after it. A run's own
-- join token has none: a run that's under way finishes.

-- +goose Up
CREATE TABLE personal_access_tokens (
    id                 TEXT    NOT NULL PRIMARY KEY,
    user_id            TEXT    NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    name               TEXT    NOT NULL CHECK (length(name) BETWEEN 1 AND 400),
    token_hash         TEXT    NOT NULL UNIQUE,
    permissions        TEXT    NOT NULL CHECK (json_valid(permissions) AND json_type(permissions) = 'array'
                                               AND json_array_length(permissions) > 0),
    project_ids        TEXT    NOT NULL CHECK (json_valid(project_ids) AND json_type(project_ids) = 'array'
                                               AND json_array_length(project_ids) > 0),
    expires_at         INTEGER NOT NULL,
    created_at         INTEGER NOT NULL,
    last_used_at       INTEGER,
    last_used_ip       TEXT,
    expiry_notified_at INTEGER,
    revoked_at         INTEGER,
    revoked_reason     TEXT    CHECK (revoked_reason IN ('revoked_by_user', 'revoked_by_admin', 'user_disabled', 'user_removed')),
    revoked_by         TEXT,
    CHECK ((revoked_at IS NULL) = (revoked_reason IS NULL)),
    CHECK (revoked_by IS NULL OR revoked_at IS NOT NULL)
) STRICT;

-- A user's tokens: their list, revoking them all, and the foreign key.
CREATE INDEX personal_access_tokens_user ON personal_access_tokens (user_id, id);
-- The expiry notices and the cleanup, by time.
CREATE INDEX personal_access_tokens_expires_at ON personal_access_tokens (expires_at);

ALTER TABLE audit_events ADD COLUMN actor_token_id TEXT;

ALTER TABLE git_bindings ADD COLUMN pat_id TEXT;
ALTER TABLE alert_checks ADD COLUMN pat_id TEXT;
ALTER TABLE alert_checks ADD COLUMN skipped_at INTEGER;
ALTER TABLE alert_checks ADD COLUMN skipped_reason TEXT CHECK (length(skipped_reason) <= 1024);
ALTER TABLE webhook_tokens ADD COLUMN pat_id TEXT;
ALTER TABLE join_tokens ADD COLUMN pat_id TEXT;
-- The join tokens that a token created, which go with it.
CREATE INDEX join_tokens_pat ON join_tokens (pat_id) WHERE pat_id IS NOT NULL;
