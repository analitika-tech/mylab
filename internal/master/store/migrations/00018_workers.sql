-- Workers (DESIGN §6.1, §7.3, P12): the join tokens with which a project's
-- servers register their workers, and the workers, each with a credential
-- of its own, bound to one server.
--
-- join_tokens: the join tokens of the projects.
--   id               the token's ID, which names it in the API and the
--                    audit log
--   project_id       the project, whose tokens are removed with it
--   token_hash       the SHA-256 of the mlj_ token, in lower-case hex,
--                    unique: the token itself is shown once, and never
--                    stored
--   description      what the token is for; '' for none
--   expires_at       when the token stops working
--   max_uses         how many workers the token may register, at least 1;
--                    NULL for as many as it's used for until it expires
--   uses             how many it registered
--   last_used_at     when it last registered one; NULL until then
--   playbook_run_id  the playbook run that minted the token, as
--                    worker-install does (WRK-06), of the same project,
--                    which the service checks; NULL otherwise, and once the
--                    run is deleted: the link is history
--   created_at       when the token was created
--   created_by       the user who created it
--   revoked_at       when it was revoked, and by whom; NULL until then
--   revoked_by
--
-- workers: the workers of the projects, active or revoked, revoked ones
-- kept as history.
--   id                 the worker's ID
--   project_id         the project, whose workers are removed with it
--   credential_hash    the SHA-256 of the worker's mlw_ credential, unique:
--                      the credential is shown once, and never stored
--   status             active, until it's revoked
--   server_id          the server that the worker registered for, of the
--                      same project, which the service checks; NULL once
--                      the server is deleted, which revokes the worker
--                      first: the link is history
--   join_token_id      the join token that it registered with, of the same
--                      project; NULL once the token is deleted
--   hostname           what the worker said of its host at registration
--   os
--   arch
--   worker_version
--   engine_id          the host's Docker engine ID, if it said; an engine
--                      is one active worker's, in one project
--   registered_at      when it registered
--   last_connected_at  when it last connected (GW-01); NULL until then
--   revoked_at         when it was revoked, by whom (NULL for the master or
--   revoked_by         a registration) and why: manual, replaced by a new
--   revoked_reason     registration of its server, or server_deleted

-- +goose Up
CREATE TABLE join_tokens (
    id              TEXT    NOT NULL PRIMARY KEY,
    project_id      TEXT    NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    token_hash      TEXT    NOT NULL UNIQUE CHECK (length(token_hash) = 64 AND NOT token_hash GLOB '*[^0-9a-f]*'),
    description     TEXT    NOT NULL DEFAULT '',
    expires_at      INTEGER NOT NULL,
    max_uses        INTEGER CHECK (max_uses >= 1),
    uses            INTEGER NOT NULL DEFAULT 0 CHECK (uses >= 0),
    last_used_at    INTEGER,
    playbook_run_id TEXT    REFERENCES playbook_runs (id) ON DELETE SET NULL,
    created_at      INTEGER NOT NULL,
    created_by      TEXT    NOT NULL REFERENCES users (id),
    revoked_at      INTEGER,
    revoked_by      TEXT    REFERENCES users (id),
    -- A token is used at most max_uses times.
    CHECK (max_uses IS NULL OR uses <= max_uses),
    -- A token revoked by someone was revoked at some time.
    CHECK (revoked_by IS NULL OR revoked_at IS NOT NULL),
    -- The unique index of a project's tokens, which lists them, and which
    -- the foreign key looks up when the project is deleted.
    UNIQUE (project_id, id)
) STRICT;

-- The foreign key looks up a run's tokens when the run is deleted.
CREATE INDEX join_tokens_playbook_run ON join_tokens (playbook_run_id) WHERE playbook_run_id IS NOT NULL;
-- The cleanup job deletes the tokens that expired long ago.
CREATE INDEX join_tokens_expires_at ON join_tokens (expires_at);

CREATE TABLE workers (
    id                TEXT    NOT NULL PRIMARY KEY,
    project_id        TEXT    NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    credential_hash   TEXT    NOT NULL UNIQUE CHECK (length(credential_hash) = 64
                                                     AND NOT credential_hash GLOB '*[^0-9a-f]*'),
    status            TEXT    NOT NULL CHECK (status IN ('active', 'revoked')),
    server_id         TEXT    REFERENCES servers (id) ON DELETE SET NULL,
    join_token_id     TEXT    REFERENCES join_tokens (id) ON DELETE SET NULL,
    hostname          TEXT    NOT NULL,
    os                TEXT    NOT NULL,
    arch              TEXT    NOT NULL,
    worker_version    TEXT    NOT NULL,
    engine_id         TEXT,
    registered_at     INTEGER NOT NULL,
    last_connected_at INTEGER,
    revoked_at        INTEGER,
    revoked_by        TEXT    REFERENCES users (id),
    revoked_reason    TEXT    CHECK (revoked_reason IN ('manual', 'replaced', 'server_deleted')),
    -- A revoked worker has when and why; an active one has neither.
    CHECK ((status = 'revoked') = (revoked_at IS NOT NULL)),
    CHECK ((status = 'revoked') = (revoked_reason IS NOT NULL)),
    -- An active worker has its server.
    CHECK (status = 'revoked' OR server_id IS NOT NULL),
    -- The unique index of a project's workers, which lists them, and which
    -- the foreign key looks up when the project is deleted.
    UNIQUE (project_id, id)
) STRICT;

-- At most one active worker per server.
CREATE UNIQUE INDEX workers_active_server ON workers (server_id) WHERE status = 'active';
-- The foreign keys look up a server's and a token's workers when they're
-- deleted; the list filters by server.
CREATE INDEX workers_server ON workers (server_id) WHERE server_id IS NOT NULL;
CREATE INDEX workers_join_token ON workers (join_token_id) WHERE join_token_id IS NOT NULL;
-- An engine is one active worker's: registration looks it up.
CREATE INDEX workers_active_engine ON workers (engine_id) WHERE status = 'active' AND engine_id IS NOT NULL;
