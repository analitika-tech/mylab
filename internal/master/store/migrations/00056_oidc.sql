-- Single sign-on with OpenID Connect (DESIGN §6.3, LATER-06): a user may
-- sign in through a provider that an admin configured.
--
-- oidc_providers: the providers.
--   name              what the sign-in page calls it, unique
--   issuer            the issuer's https URL, exactly as the provider's
--                     discovery document and its ID tokens give it
--   client_id         the master's client at the provider
--   client_secret     its secret, sealed with the platform DEK
--   scopes            the scopes that a sign-in asks for, a JSON array
--   enforced_domains  the email domains whose users get no sign-in link
--                     while the provider is enabled: a JSON array of
--                     lowercase domains, [] for none
--   enabled           whether users can sign in through it
-- oidc_links: which user an identity at a provider signs in: a provider and
--   a subject belong to one user, and a user has one subject at each
--   provider, so that a new account at the provider that gets an old
--   account's email address doesn't get its user too.
--   email             the verified address that made the link
--   last_sign_in_at   when the identity last signed in
-- oidc_attempts: the sign-ins under way, each valid once, for 10 minutes. A
--   job deletes those created more than 24 hours ago.
--   state_hash        the SHA-256 of the mlo_ state, in lowercase hex
--   attempt_hash      that of the mla_ token, which only the browser that
--                     started the sign-in holds
--   nonce_hash        that of the nonce, which the ID token must hold
--   verifier          the PKCE code verifier, sealed with the platform DEK
--   used_at           when its callback came, whatever became of it
--
-- sessions gains the method oidc, and the provider of its sign-in:
--   provider_id       the provider's ID and its name at the sign-in, which
--   provider_name     outlive the provider; NULL for the other methods
--   approved_provider_id  for a device login that a session of a provider's
--                     approved, that provider's ID: MYLAB_MFA_REQUIRED leaves
--                     MFA to the provider for it too; NULL otherwise
-- device_logins gains decided_provider_id, the same for the login until it's
-- redeemed, and personal_access_tokens created_with_oidc: whether a session
-- that leaves MFA to a provider created the token.
--
-- SQLite can't change a table's checks, so the migration rebuilds sessions,
-- as 00024_device_logins.sql did. No table references it, so the foreign
-- keys stay on.

-- +goose Up
CREATE TABLE oidc_providers (
    id               TEXT    NOT NULL PRIMARY KEY,
    name             TEXT    NOT NULL UNIQUE COLLATE NOCASE,
    issuer           TEXT    NOT NULL CHECK (issuer GLOB 'https://*'),
    client_id        TEXT    NOT NULL CHECK (client_id <> ''),
    client_secret    BLOB    NOT NULL,
    scopes           TEXT    NOT NULL CHECK (json_valid(scopes) AND json_type(scopes) = 'array'),
    enforced_domains TEXT    NOT NULL DEFAULT '[]'
                             CHECK (json_valid(enforced_domains) AND json_type(enforced_domains) = 'array'),
    enabled          INTEGER NOT NULL CHECK (enabled IN (0, 1)),
    created_at       INTEGER NOT NULL,
    created_by       TEXT    NOT NULL REFERENCES users (id),
    updated_at       INTEGER NOT NULL,
    updated_by       TEXT    NOT NULL REFERENCES users (id)
) STRICT;

CREATE TABLE oidc_links (
    id              TEXT    NOT NULL PRIMARY KEY,
    provider_id     TEXT    NOT NULL REFERENCES oidc_providers (id) ON DELETE CASCADE,
    user_id         TEXT    NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    subject         TEXT    NOT NULL CHECK (subject <> ''),
    email           TEXT    NOT NULL,
    created_at      INTEGER NOT NULL,
    last_sign_in_at INTEGER NOT NULL,
    UNIQUE (provider_id, subject),
    UNIQUE (provider_id, user_id)
) STRICT;

-- A user's links, and the foreign key.
CREATE INDEX oidc_links_user ON oidc_links (user_id);

CREATE TABLE oidc_attempts (
    id           TEXT    NOT NULL PRIMARY KEY,
    provider_id  TEXT    NOT NULL REFERENCES oidc_providers (id) ON DELETE CASCADE,
    state_hash   TEXT    NOT NULL UNIQUE CHECK (length(state_hash) = 64),
    attempt_hash TEXT    NOT NULL CHECK (length(attempt_hash) = 64),
    nonce_hash   TEXT    NOT NULL CHECK (length(nonce_hash) = 64),
    verifier     BLOB    NOT NULL,
    created_at   INTEGER NOT NULL,
    expires_at   INTEGER NOT NULL,
    used_at      INTEGER
) STRICT;

-- The cleanup, by time, and the foreign key.
CREATE INDEX oidc_attempts_created_at ON oidc_attempts (created_at);
CREATE INDEX oidc_attempts_provider ON oidc_attempts (provider_id);

CREATE TABLE sessions_new (
    id              TEXT    NOT NULL PRIMARY KEY,
    user_id         TEXT    NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    token_hash      TEXT    NOT NULL UNIQUE,
    method          TEXT    NOT NULL CHECK (method IN ('password', 'sign_in_link', 'invite', 'device', 'oidc')),
    client_name     TEXT,
    created_at      INTEGER NOT NULL,
    last_seen_at    INTEGER NOT NULL,
    expires_at      INTEGER NOT NULL,
    revoked_at      INTEGER,
    revoked_reason  TEXT,
    ip              TEXT,
    user_agent      TEXT,
    mfa_verified_at INTEGER,
    provider_id     TEXT,
    provider_name   TEXT,
    approved_provider_id TEXT,
    CHECK (client_name IS NULL OR method = 'device'),
    CHECK (approved_provider_id IS NULL OR method = 'device'),
    CHECK ((revoked_at IS NULL) = (revoked_reason IS NULL)),
    CHECK ((provider_id IS NOT NULL) = (method = 'oidc')),
    CHECK ((provider_id IS NULL) = (provider_name IS NULL))
) STRICT;

INSERT INTO sessions_new (id, user_id, token_hash, method, client_name, created_at, last_seen_at, expires_at,
                          revoked_at, revoked_reason, ip, user_agent, mfa_verified_at)
SELECT id, user_id, token_hash, method, client_name, created_at, last_seen_at, expires_at, revoked_at, revoked_reason,
       ip, user_agent, mfa_verified_at
FROM sessions;

DROP TABLE sessions;
ALTER TABLE sessions_new RENAME TO sessions;

-- The index of 00007_sessions.sql, as it was.
CREATE INDEX sessions_user ON sessions (user_id);
-- A provider's sessions, which end with it.
CREATE INDEX sessions_provider ON sessions (provider_id) WHERE provider_id IS NOT NULL;

ALTER TABLE device_logins ADD COLUMN decided_provider_id TEXT;

ALTER TABLE personal_access_tokens ADD COLUMN created_with_oidc INTEGER NOT NULL DEFAULT 0 CHECK (created_with_oidc IN (0, 1));
