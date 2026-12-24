-- Users (DESIGN §6.3). Only the bootstrap admin has a password: everyone
-- else signs in with email links.
--
--   id                     the user's ID
--   email                  the email address, normalized: trimmed and
--                          lowercased
--   display_name           the name to show, trimmed
--   status                 active, disabled or removed
--   password_hash          the argon2id hash of the password, a PHC string;
--                          NULL for a user without a password
--   password_changed_at    when the password was last set; NULL without one
--   failed_sign_ins        the failed password sign-ins since
--                          failed_sign_ins_since, for the lockout (AUTH-03)
--   failed_sign_ins_since  when the first of them happened; NULL when there
--                          are none
--   locked_until           when the lockout of password sign-in ends; NULL
--                          when there's none
--   last_sign_in_at        when the user last signed in; NULL before that
--   created_at             when the user was created
--   created_by             the user who created this one, such as the
--                          inviter; NULL for the bootstrap admin
--   removed_at             when the user was removed; NULL unless the status
--                          is removed
--
-- A user is never deleted. Removing one sets the status, so the history that
-- names them stays valid, and created_by always points to a user. An email
-- address belongs to at most one user who isn't removed, so a removed user's
-- address can be invited again as a new user.

-- +goose Up
CREATE TABLE users (
    id                    TEXT    NOT NULL PRIMARY KEY,
    email                 TEXT    NOT NULL,
    display_name          TEXT    NOT NULL,
    status                TEXT    NOT NULL CHECK (status IN ('active', 'disabled', 'removed')),
    password_hash         TEXT,
    password_changed_at   INTEGER,
    failed_sign_ins       INTEGER NOT NULL DEFAULT 0 CHECK (failed_sign_ins >= 0),
    failed_sign_ins_since INTEGER,
    locked_until          INTEGER,
    last_sign_in_at       INTEGER,
    created_at            INTEGER NOT NULL,
    created_by            TEXT    REFERENCES users (id),
    removed_at            INTEGER,
    CHECK ((password_hash IS NULL) = (password_changed_at IS NULL)),
    CHECK ((status = 'removed') = (removed_at IS NOT NULL))
) STRICT;

-- The email addresses of the users who aren't removed are unique, and
-- sign-in looks them up.
CREATE UNIQUE INDEX users_email ON users (email) WHERE status <> 'removed';
