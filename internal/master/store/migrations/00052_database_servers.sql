-- Database servers (DESIGN §8.1, RES-09): a server whose cluster role is
-- database is a server of the project that's in no cluster, such as a
-- PostgreSQL server of its own beside the project's cluster, or in a project
-- without one. It's in the project's inventory, runs a worker and
-- playbooks, and the cluster never expects it: the cluster's built-ins never
-- target it, and neither the cluster's views nor the inventory count it as a
-- node.
--
-- servers.cluster_role takes database, beside manager and worker.
--
-- SQLite can't change a table's checks, so the migration rebuilds servers
-- as 00032_in_cluster_workers.sql rebuilt workers, with the foreign keys
-- off: the tables that reference servers (workers, container_sessions,
-- server_execs and the others) name it, and find the new table under the
-- same name; the checks of every foreign key must find nothing before it
-- commits.

-- +goose NO TRANSACTION
-- +goose Up
PRAGMA foreign_keys = OFF;

BEGIN IMMEDIATE;

CREATE TABLE servers_new (
    id                           TEXT    NOT NULL PRIMARY KEY,
    project_id                   TEXT    NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    name                         TEXT    NOT NULL,
    description                  TEXT    NOT NULL DEFAULT '',
    address                      TEXT    NOT NULL,
    port                         INTEGER NOT NULL CHECK (port BETWEEN 1 AND 65535),
    ssh_user                     TEXT    NOT NULL,
    ssh_key_id                   TEXT    NOT NULL,
    cluster_role                 TEXT    NOT NULL CHECK (cluster_role IN ('manager', 'worker', 'database')),
    host_key_type                TEXT    NOT NULL CHECK (host_key_type IN ('ssh-ed25519', 'ecdsa-sha2-nistp256',
                                                                   'ecdsa-sha2-nistp384', 'ecdsa-sha2-nistp521',
                                                                   'ssh-rsa')),
    host_key                     TEXT    NOT NULL UNIQUE,
    host_key_fingerprint         TEXT    NOT NULL,
    pending_host_key_type        TEXT    CHECK (pending_host_key_type IN ('ssh-ed25519', 'ecdsa-sha2-nistp256',
                                                                      'ecdsa-sha2-nistp384', 'ecdsa-sha2-nistp521',
                                                                      'ssh-rsa')),
    pending_host_key             TEXT,
    pending_host_key_fingerprint TEXT,
    pending_host_key_seen_at     INTEGER,
    created_at                   INTEGER NOT NULL,
    created_by                   TEXT    NOT NULL REFERENCES users (id),
    updated_at                   INTEGER NOT NULL,
    updated_by                   TEXT    NOT NULL REFERENCES users (id),
    FOREIGN KEY (project_id, ssh_key_id) REFERENCES ssh_keys (project_id, id),
    -- A pending key has all its columns, or none.
    CHECK ((pending_host_key IS NULL) = (pending_host_key_type IS NULL)
        AND (pending_host_key IS NULL) = (pending_host_key_fingerprint IS NULL)
        AND (pending_host_key IS NULL) = (pending_host_key_seen_at IS NULL)),
    -- A project's servers are read by project, and the foreign key looks
    -- them up when the project is deleted.
    UNIQUE (project_id, name)
) STRICT;

INSERT INTO servers_new (id, project_id, name, description, address, port, ssh_user, ssh_key_id, cluster_role,
                         host_key_type, host_key, host_key_fingerprint, pending_host_key_type, pending_host_key,
                         pending_host_key_fingerprint, pending_host_key_seen_at, created_at, created_by, updated_at,
                         updated_by)
SELECT id, project_id, name, description, address, port, ssh_user, ssh_key_id, cluster_role, host_key_type, host_key,
       host_key_fingerprint, pending_host_key_type, pending_host_key, pending_host_key_fingerprint,
       pending_host_key_seen_at, created_at, created_by, updated_at, updated_by
FROM servers;

DROP TABLE servers;
ALTER TABLE servers_new RENAME TO servers;

-- The index of 00013_servers.sql, as it was.
CREATE INDEX servers_ssh_key ON servers (project_id, ssh_key_id);

-- Every foreign key still holds, since the rebuild changed no row: a
-- violation fails the check below, and the migration with it.
CREATE TEMP TABLE foreign_key_violations (n INTEGER NOT NULL CHECK (n = 0));
INSERT INTO foreign_key_violations SELECT count(*) FROM pragma_foreign_key_check;
DROP TABLE foreign_key_violations;

COMMIT;

PRAGMA foreign_keys = ON;
