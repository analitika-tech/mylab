-- Multi-factor authentication with TOTP (DESIGN §6.3, LATER-05): a user may
-- add an authenticator app, and then signs in with a code after the
-- password or the link. Each user also has recovery codes, each usable once.
--
-- user_mfa: a user's authenticator, and their second step's lockout.
--   user_id             whose it is
--   seed                the confirmed TOTP secret, 20 bytes, sealed with
--                       the platform DEK, or NULL while MFA is off
--   confirmed_at        when a code confirmed it, or NULL while it's off
--   last_step           the last time step whose code was accepted, so that
--                       no code works twice
--   pending_seed        a secret that an enrollment started and no code
--   pending_expires_at  confirmed yet, sealed, and when that enrollment
--                       ends: 10 minutes after it started
--   failed_codes        the wrong codes since failed_since, within 15
--   failed_since        minutes, which lock the second step at the fifth
--   locked_until        until when the second step is locked, or NULL
-- mfa_recovery_codes: a user's recovery codes, 10 of 80 random bits each,
--   stored as their SHA-256, each usable once (used_at).
-- mfa_challenges: the second steps of sign-ins, each an mlc_ token that
--   the first factor answered with, stored as its SHA-256: bound to the
--   user and the first factor's method, valid for 5 minutes and once, and
--   ended by its fifth wrong code (failures). A job deletes those created
--   more than 24 hours ago.
--
-- sessions gains mfa_verified_at: when the session's sign-in passed MFA,
-- or NULL. device_logins gains decided_with_mfa: whether the session that
-- approved the login had passed MFA, which the login's session inherits.

-- +goose Up
CREATE TABLE user_mfa (
    user_id            TEXT    NOT NULL PRIMARY KEY REFERENCES users (id) ON DELETE CASCADE,
    seed               BLOB,
    confirmed_at       INTEGER,
    last_step          INTEGER NOT NULL DEFAULT 0,
    pending_seed       BLOB,
    pending_expires_at INTEGER,
    failed_codes       INTEGER NOT NULL DEFAULT 0 CHECK (failed_codes >= 0),
    failed_since       INTEGER,
    locked_until       INTEGER,
    CHECK ((seed IS NULL) = (confirmed_at IS NULL)),
    CHECK ((pending_seed IS NULL) = (pending_expires_at IS NULL))
) STRICT;

CREATE TABLE mfa_recovery_codes (
    id         TEXT    NOT NULL PRIMARY KEY,
    user_id    TEXT    NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    code_hash  TEXT    NOT NULL,
    created_at INTEGER NOT NULL,
    used_at    INTEGER
) STRICT;

-- A user's codes: using one by its hash, counting them, and the foreign key.
CREATE INDEX mfa_recovery_codes_user ON mfa_recovery_codes (user_id, code_hash);

CREATE TABLE mfa_challenges (
    id         TEXT    NOT NULL PRIMARY KEY,
    user_id    TEXT    NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    token_hash TEXT    NOT NULL UNIQUE,
    method     TEXT    NOT NULL CHECK (method IN ('password', 'sign_in_link')),
    created_at INTEGER NOT NULL,
    expires_at INTEGER NOT NULL,
    failures   INTEGER NOT NULL DEFAULT 0 CHECK (failures >= 0),
    used_at    INTEGER
) STRICT;

-- The cleanup, by time, and the foreign key.
CREATE INDEX mfa_challenges_created_at ON mfa_challenges (created_at);
CREATE INDEX mfa_challenges_user ON mfa_challenges (user_id);

ALTER TABLE sessions ADD COLUMN mfa_verified_at INTEGER;

ALTER TABLE device_logins ADD COLUMN decided_with_mfa INTEGER NOT NULL DEFAULT 0 CHECK (decided_with_mfa IN (0, 1));
