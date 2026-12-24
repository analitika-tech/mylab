-- Sessions (DESIGN §6.3): the sign-ins that a session token stands for. The
-- token itself is never stored, only its hash.
--
--   id              the session's ID, which the logs and the API show
--   user_id         the user, whose sessions are removed with them
--   token_hash      the SHA-256 of the session token, in lowercase hex
--   method          how the user signed in: password, sign_in_link or invite
--   created_at      when the session was created
--   last_seen_at    when a request last used the session, written at most
--                   once a minute; the idle timeout counts from it
--   expires_at      when the session ends, however active it is
--   revoked_at      when the session was revoked; NULL while it isn't
--   revoked_reason  why, such as signed_out; NULL while it isn't revoked
--   ip              the client's IP address at sign-in; NULL when unknown
--   user_agent      the client's User-Agent at sign-in, cut to 512 bytes;
--                   NULL without one
--
-- A session is valid while it isn't revoked, expires_at and last_seen_at
-- plus the idle timeout are both in the future, and its user is active. A
-- job deletes the sessions that ended more than 30 days ago.

-- +goose Up
CREATE TABLE sessions (
    id             TEXT    NOT NULL PRIMARY KEY,
    user_id        TEXT    NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    token_hash     TEXT    NOT NULL UNIQUE,
    method         TEXT    NOT NULL CHECK (method IN ('password', 'sign_in_link', 'invite')),
    created_at     INTEGER NOT NULL,
    last_seen_at   INTEGER NOT NULL,
    expires_at     INTEGER NOT NULL,
    revoked_at     INTEGER,
    revoked_reason TEXT,
    ip             TEXT,
    user_agent     TEXT,
    CHECK ((revoked_at IS NULL) = (revoked_reason IS NULL))
) STRICT;

-- A user's sessions: the list of their own, revoking them all, and the
-- foreign key when a user is deleted.
CREATE INDEX sessions_user ON sessions (user_id);
