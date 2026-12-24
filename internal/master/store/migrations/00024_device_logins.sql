-- Device logins (DESIGN §6.3, AUTH-08): the sign-ins that a client without
-- a browser starts, and that a signed-in user approves in the web UI.
--
-- device_logins: the logins of the last 24 hours. The client holds the
-- device code, of which only the hash is stored, and the user types in, or
-- opens, the user code.
--   id                the login's ID, which the audit events name
--   device_code_hash  the SHA-256 of the mld_ device code, in lowercase hex
--   user_code         the user code: 8 letters, without the hyphen that
--                     people see
--   client_name       what the client calls itself; NULL without a name
--   ip                the IP address of the client that started the login;
--                     NULL when unknown
--   user_agent        its User-Agent, cut to 512 bytes; NULL without one
--   created_at        when the login was started
--   expires_at        when both codes stop working: 15 minutes later
--   status            pending until a user approves or denies it. An
--                     approved login is redeemed once the client has its
--                     session, or revoked when what ends the user's
--                     sessions comes first
--   decided_at        when it was approved or denied, and by whom; NULL
--   decided_by        while it's pending
--
-- sessions gains the method device, and the name of its client:
--   client_name       what the client of a device login calls itself; NULL
--                     without a name, and for the other methods
--
-- SQLite can't change a table's checks, so the migration rebuilds sessions.
-- No table references it, so the foreign keys stay on.

-- +goose Up
CREATE TABLE sessions_new (
    id             TEXT    NOT NULL PRIMARY KEY,
    user_id        TEXT    NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    token_hash     TEXT    NOT NULL UNIQUE,
    method         TEXT    NOT NULL CHECK (method IN ('password', 'sign_in_link', 'invite', 'device')),
    client_name    TEXT,
    created_at     INTEGER NOT NULL,
    last_seen_at   INTEGER NOT NULL,
    expires_at     INTEGER NOT NULL,
    revoked_at     INTEGER,
    revoked_reason TEXT,
    ip             TEXT,
    user_agent     TEXT,
    CHECK (client_name IS NULL OR method = 'device'),
    CHECK ((revoked_at IS NULL) = (revoked_reason IS NULL))
) STRICT;

INSERT INTO sessions_new (id, user_id, token_hash, method, client_name, created_at, last_seen_at, expires_at,
                          revoked_at, revoked_reason, ip, user_agent)
SELECT id, user_id, token_hash, method, NULL, created_at, last_seen_at, expires_at, revoked_at, revoked_reason, ip,
       user_agent
FROM sessions;

DROP TABLE sessions;
ALTER TABLE sessions_new RENAME TO sessions;

-- The index of 00007_sessions.sql, as it was.
CREATE INDEX sessions_user ON sessions (user_id);

CREATE TABLE device_logins (
    id               TEXT    NOT NULL PRIMARY KEY,
    device_code_hash TEXT    NOT NULL UNIQUE CHECK (length(device_code_hash) = 64),
    user_code        TEXT    NOT NULL CHECK (length(user_code) = 8),
    client_name      TEXT,
    ip               TEXT,
    user_agent       TEXT,
    created_at       INTEGER NOT NULL,
    expires_at       INTEGER NOT NULL,
    status           TEXT    NOT NULL DEFAULT 'pending'
                             CHECK (status IN ('pending', 'approved', 'denied', 'redeemed', 'revoked')),
    decided_at       INTEGER,
    decided_by       TEXT    REFERENCES users (id) ON DELETE CASCADE,
    -- A login that isn't pending was decided on, at a time and by a user.
    CHECK ((status = 'pending') = (decided_at IS NULL)),
    CHECK ((decided_at IS NULL) = (decided_by IS NULL))
) STRICT;

-- A user code names one pending login.
CREATE UNIQUE INDEX device_logins_pending ON device_logins (user_code) WHERE status = 'pending';
-- A user's approved logins, which end with their sessions, and the foreign
-- key when a user is deleted.
CREATE INDEX device_logins_decided_by ON device_logins (decided_by) WHERE decided_by IS NOT NULL;
