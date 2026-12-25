-- Workers inside a connected Kubernetes cluster (DESIGN §8.1, K8S-11,
-- P39): labctl cluster connect runs the worker as a StatefulSet in the
-- customer's cluster, whose pods register with a join token, as a host's
-- worker does, but for no server: the cluster's nodes aren't servers of
-- the project, and mylab never reaches them over SSH.
--
-- workers gains:
--   in_cluster      1 for a worker that runs inside a connected cluster,
--                   which has no server, and whose machine_id is the
--                   SHA-256 of the cluster's kube-system UID and its pod's
--                   ordinal; 0 for a host's worker
-- and:
--   server_id       an active worker has its server, unless it's in the
--                   cluster, which never has one
--   revoked_reason  gains disconnected: labctl cluster disconnect revoked it
--
-- SQLite can't change a table's checks, so the migration rebuilds workers
-- as 00030_kubernetes_container_sessions.sql rebuilt container_sessions,
-- with the foreign keys off: the tables that reference workers name it,
-- and find the new table under the same name; the checks of every foreign
-- key must find nothing before it commits.

-- +goose NO TRANSACTION
-- +goose Up
PRAGMA foreign_keys = OFF;

BEGIN IMMEDIATE;

CREATE TABLE workers_new (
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
    revoked_reason    TEXT    CHECK (revoked_reason IN ('manual', 'replaced', 'server_deleted', 'disconnected')),
    machine_id        TEXT    CHECK (machine_id IS NULL OR (length(machine_id) = 64
                                                            AND NOT machine_id GLOB '*[^0-9a-f]*')),
    in_cluster        INTEGER NOT NULL DEFAULT 0 CHECK (in_cluster IN (0, 1)),
    -- A revoked worker has when and why; an active one has neither.
    CHECK ((status = 'revoked') = (revoked_at IS NOT NULL)),
    CHECK ((status = 'revoked') = (revoked_reason IS NOT NULL)),
    -- An active host's worker has its server, and a worker in a cluster
    -- never has one, but its machine ID.
    CHECK (in_cluster = 1 OR status = 'revoked' OR server_id IS NOT NULL),
    CHECK (in_cluster = 0 OR (server_id IS NULL AND machine_id IS NOT NULL)),
    -- The unique index of a project's workers, which lists them, and which
    -- the foreign key looks up when the project is deleted.
    UNIQUE (project_id, id)
) STRICT;

INSERT INTO workers_new (id, project_id, credential_hash, status, server_id, join_token_id, hostname, os, arch,
                         worker_version, engine_id, registered_at, last_connected_at, revoked_at, revoked_by,
                         revoked_reason, machine_id, in_cluster)
SELECT id, project_id, credential_hash, status, server_id, join_token_id, hostname, os, arch, worker_version,
       engine_id, registered_at, last_connected_at, revoked_at, revoked_by, revoked_reason, machine_id, 0
FROM workers;

DROP TABLE workers;
ALTER TABLE workers_new RENAME TO workers;

-- The indexes of 00018_workers.sql and 00025_worker_machine_id.sql, as
-- they were.
CREATE UNIQUE INDEX workers_active_server ON workers (server_id) WHERE status = 'active';
CREATE INDEX workers_server ON workers (server_id) WHERE server_id IS NOT NULL;
CREATE INDEX workers_join_token ON workers (join_token_id) WHERE join_token_id IS NOT NULL;
CREATE INDEX workers_active_engine ON workers (engine_id) WHERE status = 'active' AND engine_id IS NOT NULL;
CREATE INDEX workers_active_machine ON workers (machine_id) WHERE status = 'active' AND machine_id IS NOT NULL;

-- Every foreign key still holds, since the rebuild changed no row: a
-- violation fails the check below, and the migration with it.
CREATE TEMP TABLE foreign_key_violations (n INTEGER NOT NULL CHECK (n = 0));
INSERT INTO foreign_key_violations SELECT count(*) FROM pragma_foreign_key_check;
DROP TABLE foreign_key_violations;

COMMIT;

PRAGMA foreign_keys = ON;
