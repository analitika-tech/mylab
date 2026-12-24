-- Container sessions (DESIGN §8, §6.9, SES-02): the record of each
-- interactive session in a container of a project's service. Never its
-- input or output: who opened it, which container, when, and how it ended.
--
-- container_sessions: the projects' sessions, active or ended.
--   id            the session's ID
--   project_id    the project, whose sessions are removed with it
--   user_id       the user who opened it
--   service_id    the Swarm service, by its ID, and its name then
--   service_name
--   task_id       the task, its node, and its container
--   node_id
--   container_id
--   worker_id     the worker that served it, and that worker's server, of
--   server_id     the same project, which the service checks; NULL once
--                 deleted: the links are history
--   program       the command's first element, never its arguments,
--                 which can hold credentials
--   tty           1 when it had a TTY
--   status        active, until it ends
--   end_reason    why it ended
--   exit_code     the process's, when it exited
--   bytes_in      the bytes of the client's input, and of the output
--   bytes_out
--   started_at    when the process started, and when the session ended
--   ended_at
--   ended_by      the user who ended it, when one did
--
-- An ended session always has its end time and reason, and an active one
-- neither. A daily job deletes the ended sessions older than
-- MYLAB_RUN_RETENTION; their audit events stay as long as the audit log's.

-- +goose Up
CREATE TABLE container_sessions (
    id           TEXT    NOT NULL PRIMARY KEY,
    project_id   TEXT    NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    user_id      TEXT    NOT NULL REFERENCES users (id),
    service_id   TEXT    NOT NULL,
    service_name TEXT    NOT NULL,
    task_id      TEXT    NOT NULL,
    node_id      TEXT    NOT NULL,
    container_id TEXT    NOT NULL,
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
    -- An ended session has its end time and reason; an active one has
    -- neither, nor an exit code, nor who ended it.
    CHECK ((status = 'ended') = (ended_at IS NOT NULL)),
    CHECK ((status = 'ended') = (end_reason IS NOT NULL)),
    CHECK (status = 'ended' OR (exit_code IS NULL AND ended_by IS NULL)),
    -- The unique index of a project's sessions, which lists them.
    UNIQUE (project_id, id)
) STRICT;

-- The startup's recovery finds the active sessions.
CREATE INDEX container_sessions_active ON container_sessions (status) WHERE status = 'active';
-- The retention job deletes by the time a session ended.
CREATE INDEX container_sessions_ended_at ON container_sessions (ended_at) WHERE ended_at IS NOT NULL;
-- The foreign keys look up a worker's, a server's and a user's sessions
-- when they're deleted.
CREATE INDEX container_sessions_worker ON container_sessions (worker_id) WHERE worker_id IS NOT NULL;
CREATE INDEX container_sessions_server ON container_sessions (server_id) WHERE server_id IS NOT NULL;
CREATE INDEX container_sessions_user ON container_sessions (user_id);
CREATE INDEX container_sessions_ended_by ON container_sessions (ended_by) WHERE ended_by IS NOT NULL;
