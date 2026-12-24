-- Sign-in tokens (DESIGN §6.3): the one-time tokens that the links of
-- sign-in emails carry. The token itself is never stored, only its hash.
--
--   id             the token's ID
--   user_id        the user it signs in, whose tokens are removed with them
--   token_hash     the SHA-256 of the token, in lowercase hex
--   created_at     when the token was created
--   expires_at     when it stops working: 15 minutes after created_at
--   used_at        when it was redeemed; NULL until then
--   superseded_at  when a newer token of the user superseded it; NULL unless
--                  one did
--   ip             the IP address of the client that requested it; NULL
--                  when unknown
--
-- A token redeems while it's neither used nor superseded, and expires_at is
-- in the future. A job deletes the tokens created more than 24 hours ago.

-- +goose Up
CREATE TABLE sign_in_tokens (
    id            TEXT    NOT NULL PRIMARY KEY,
    user_id       TEXT    NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    token_hash    TEXT    NOT NULL UNIQUE,
    created_at    INTEGER NOT NULL,
    expires_at    INTEGER NOT NULL,
    used_at       INTEGER,
    superseded_at INTEGER,
    ip            TEXT,
    CHECK (used_at IS NULL OR superseded_at IS NULL)
) STRICT;

-- A user's tokens: superseding them, and the foreign key when a user is
-- deleted.
CREATE INDEX sign_in_tokens_user ON sign_in_tokens (user_id);
