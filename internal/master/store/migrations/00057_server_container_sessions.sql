-- Terminals in a bare-metal project's containers (DESIGN §8.1, issue #10):
-- container_sessions records them as it records a Swarm task's and a
-- Kubernetes pod's, naming the container in place of the task or the pod.
--
-- container_sessions: each session is a Swarm task's, a Kubernetes pod's or
-- a server's container's, exactly one of them.
--   container_id  a Swarm session's, as 00020_container_sessions.sql
--                 describes it, and a server's container's: its full ID
--   container     a Kubernetes session's, the container's name in the pod,
--                 and a server's container's: its name when the session
--                 opened, which Docker doesn't bound to 63 characters
-- The others are NULL for a server's container's, whose server is
-- server_id.
--
-- SQLite can't change a table's checks, so the migration rebuilds
-- container_sessions as 00030_kubernetes_container_sessions.sql did, with
-- the foreign keys off: no table references it, and the checks of its own
-- foreign keys must find nothing before it commits.

-- +goose NO TRANSACTION
-- +goose Up
PRAGMA foreign_keys = OFF;

BEGIN IMMEDIATE;

CREATE TABLE container_sessions_new (
    id           TEXT    NOT NULL PRIMARY KEY,
    project_id   TEXT    NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    user_id      TEXT    NOT NULL REFERENCES users (id),
    service_id   TEXT,
    service_name TEXT,
    task_id      TEXT,
    node_id      TEXT,
    container_id TEXT,
    namespace    TEXT    CHECK (length(namespace) BETWEEN 1 AND 63),
    pod          TEXT    CHECK (length(pod) BETWEEN 1 AND 253),
    container    TEXT    CHECK (length(container) BETWEEN 1 AND 512),
    worker_id    TEXT    REFERENCES workers (id) ON DELETE SET NULL,
    server_id    TEXT    REFERENCES servers (id) ON DELETE SET NULL,
    program      TEXT    NOT NULL,
    tty          INTEGER NOT NULL CHECK (tty IN (0, 1)),
    status       TEXT    NOT NULL CHECK (status IN ('active', 'ended')),
    end_reason   TEXT    CHECK (end_reason IN ('exited', 'client_closed', 'idle_timeout', 'max_duration', 'terminated',
                                               'permission_revoked', 'session_ended', 'project_deleted',
                                               'worker_disconnected', 'master_restarted', 'error')),
    exit_code    INTEGER,
    bytes_in     INTEGER NOT NULL DEFAULT 0 CHECK (bytes_in >= 0),
    bytes_out    INTEGER NOT NULL DEFAULT 0 CHECK (bytes_out >= 0),
    started_at   INTEGER NOT NULL,
    ended_at     INTEGER,
    ended_by     TEXT    REFERENCES users (id),
    -- A session is a Swarm task's, with all of its columns, or a
    -- Kubernetes pod's, with all of its own, or a server's container's,
    -- with its ID and its name, never two of them.
    CHECK ((service_id IS NOT NULL AND service_name IS NOT NULL AND task_id IS NOT NULL AND node_id IS NOT NULL
            AND container_id IS NOT NULL AND namespace IS NULL AND pod IS NULL AND container IS NULL)
        OR (service_id IS NULL AND service_name IS NULL AND task_id IS NULL AND node_id IS NULL
            AND container_id IS NULL AND namespace IS NOT NULL AND pod IS NOT NULL AND container IS NOT NULL)
        OR (service_id IS NULL AND service_name IS NULL AND task_id IS NULL AND node_id IS NULL
            AND container_id IS NOT NULL AND namespace IS NULL AND pod IS NULL AND container IS NOT NULL)),
    -- An ended session has its end time and reason; an active one has
    -- neither, nor an exit code, nor who ended it.
    CHECK ((status = 'ended') = (ended_at IS NOT NULL)),
    CHECK ((status = 'ended') = (end_reason IS NOT NULL)),
    CHECK (status = 'ended' OR (exit_code IS NULL AND ended_by IS NULL)),
    -- The unique index of a project's sessions, which lists them.
    UNIQUE (project_id, id)
) STRICT;

INSERT INTO container_sessions_new (id, project_id, user_id, service_id, service_name, task_id, node_id, container_id,
                                    namespace, pod, container, worker_id, server_id, program, tty, status, end_reason,
                                    exit_code, bytes_in, bytes_out, started_at, ended_at, ended_by)
SELECT id, project_id, user_id, service_id, service_name, task_id, node_id, container_id,
       namespace, pod, container, worker_id, server_id, program, tty, status, end_reason,
       exit_code, bytes_in, bytes_out, started_at, ended_at, ended_by
FROM container_sessions;

DROP TABLE container_sessions;
ALTER TABLE container_sessions_new RENAME TO container_sessions;

-- The indexes of 00020_container_sessions.sql, as they were.
CREATE INDEX container_sessions_active ON container_sessions (status) WHERE status = 'active';
CREATE INDEX container_sessions_ended_at ON container_sessions (ended_at) WHERE ended_at IS NOT NULL;
CREATE INDEX container_sessions_worker ON container_sessions (worker_id) WHERE worker_id IS NOT NULL;
CREATE INDEX container_sessions_server ON container_sessions (server_id) WHERE server_id IS NOT NULL;
CREATE INDEX container_sessions_user ON container_sessions (user_id);
CREATE INDEX container_sessions_ended_by ON container_sessions (ended_by) WHERE ended_by IS NOT NULL;

-- Every foreign key still holds, since the rebuild changed no row: a
-- violation fails the check below, and the migration with it.
CREATE TEMP TABLE foreign_key_violations (n INTEGER NOT NULL CHECK (n = 0));
INSERT INTO foreign_key_violations SELECT count(*) FROM pragma_foreign_key_check;
DROP TABLE foreign_key_violations;

COMMIT;

PRAGMA foreign_keys = ON;
