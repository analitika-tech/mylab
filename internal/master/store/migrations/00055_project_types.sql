-- The project types without a cluster (DESIGN §8.1, P44): a project whose
-- cluster_type is bare-metal has servers that run containers with plain
-- Docker, each on its own, and one whose cluster_type is database has
-- database servers alone. Neither has a cluster, and both are formed, since
-- cluster_source's check keeps connected to Kubernetes projects.
--
-- projects.cluster_type takes bare-metal and database, beside swarm and
-- kubernetes. Existing projects keep their type.
--
-- SQLite can't change a table's checks, so the migration rebuilds projects
-- as 00052_database_servers.sql rebuilt servers, with the foreign keys off:
-- the tables that reference projects name it, and find the new table under
-- the same name; the checks of every foreign key must find nothing before
-- it commits.

-- +goose NO TRANSACTION
-- +goose Up
PRAGMA foreign_keys = OFF;

BEGIN IMMEDIATE;

CREATE TABLE projects_new (
    id             TEXT    NOT NULL PRIMARY KEY,
    name           TEXT    NOT NULL,
    description    TEXT    NOT NULL DEFAULT '',
    cluster_type   TEXT    NOT NULL CHECK (cluster_type IN ('swarm', 'kubernetes', 'bare-metal', 'database')),
    created_at     INTEGER NOT NULL,
    created_by     TEXT    NOT NULL REFERENCES users (id),
    updated_at     INTEGER NOT NULL,
    updated_by     TEXT    NOT NULL REFERENCES users (id),
    cluster_source TEXT    NOT NULL DEFAULT 'formed'
        CHECK (cluster_source IN ('formed', 'connected') AND (cluster_source = 'formed' OR cluster_type = 'kubernetes')),
    server_exec    TEXT    NOT NULL DEFAULT 'on' CHECK (server_exec IN ('on', 'reads', 'off')),
    cluster_kinds  TEXT    NOT NULL DEFAULT '[]'
        CHECK (json_valid(cluster_kinds) AND json_type(cluster_kinds) = 'array')
) STRICT;

INSERT INTO projects_new (id, name, description, cluster_type, created_at, created_by, updated_at, updated_by,
                          cluster_source, server_exec, cluster_kinds)
SELECT id, name, description, cluster_type, created_at, created_by, updated_at, updated_by, cluster_source, server_exec,
       cluster_kinds
FROM projects;

DROP TABLE projects;
ALTER TABLE projects_new RENAME TO projects;

-- Every foreign key still holds, since the rebuild changed no row: a
-- violation fails the check below, and the migration with it.
CREATE TEMP TABLE foreign_key_violations (n INTEGER NOT NULL CHECK (n = 0));
INSERT INTO foreign_key_violations SELECT count(*) FROM pragma_foreign_key_check;
DROP TABLE foreign_key_violations;

COMMIT;

PRAGMA foreign_keys = ON;
