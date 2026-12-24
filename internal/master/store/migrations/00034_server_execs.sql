-- Commands on a project's servers (DESIGN §8.1, RUN-07): the record of each
-- command that a member ran over SSH on one or several of the project's
-- servers, and the project's setting that allows them. Never the output,
-- which is streamed and kept nowhere.
--
-- projects gains:
--   server_exec   on, the default: commands run as root or as the SSH
--                 user; reads: only as the SSH user (--no-root); off: none
--
-- server_execs: the projects' commands, running or ended.
--   id               the command's ID
--   project_id       the project, whose commands are removed with it
--   user_id          the user who ran it
--   command          the command as written, with its ${NAME} references,
--                    never the variables' values
--   no_root          1 when it ran as the SSH user, or as nobody for root
--   timeout_seconds  how long each server's command could run
--   status           running, until every server's command ended
--   end_reason       finished, when every server's ended on its own, or
--                    what ended the stream: client_closed,
--                    permission_revoked, session_ended, project_deleted,
--                    master_restarted
--   started_at       when it started, and when it ended
--   ended_at
--
-- server_exec_servers: the servers of each command, in its order.
--   project_id   the command's project, and the command, with which the
--   exec_id      row is removed
--   position     the server's place in the command's list, from 0
--   server_id    the server, of the same project, which the service checks;
--                NULL once the server is deleted: the link is history
--   server_name  the server's name when the command ran
--   exit_code    the command's exit code, 128 and the signal's number for a
--                signal, once it exited
--   error        or why it has none: unreachable, timeout, cancelled,
--                sudo_failed or failed
--   message      what went wrong, for an error
--
-- An ended command has its end time and reason, and a running one neither.
-- A server's result is set once the command ends: an exit code, or an
-- error, never both. A daily job deletes the ended commands older than
-- MYLAB_RUN_RETENTION; their audit events stay as long as the audit log's.
--
-- servers.exec is a new permission of the catalog. Seeding gave the
-- maintainer role every project permission but project.delete and
-- members.manage once, so a database that was seeded before has a
-- maintainer without it. The seeded maintainer gets it here when it still
-- holds playbooks.create and playbook_runs.execute, which let it run any
-- command as root on the project's servers already: an admin who took
-- either away keeps that choice.

-- +goose Up
ALTER TABLE projects ADD COLUMN server_exec TEXT NOT NULL DEFAULT 'on'
    CHECK (server_exec IN ('on', 'reads', 'off'));

CREATE TABLE server_execs (
    id              TEXT    NOT NULL PRIMARY KEY,
    project_id      TEXT    NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    user_id         TEXT    NOT NULL REFERENCES users (id),
    command         TEXT    NOT NULL,
    no_root         INTEGER NOT NULL CHECK (no_root IN (0, 1)),
    timeout_seconds INTEGER NOT NULL CHECK (timeout_seconds > 0),
    status          TEXT    NOT NULL CHECK (status IN ('running', 'ended')),
    end_reason      TEXT    CHECK (end_reason IN ('finished', 'client_closed', 'permission_revoked', 'session_ended',
                                                  'project_deleted', 'master_restarted')),
    started_at      INTEGER NOT NULL,
    ended_at        INTEGER,
    -- An ended command has its end time and reason; a running one neither.
    CHECK ((status = 'ended') = (ended_at IS NOT NULL)),
    CHECK ((status = 'ended') = (end_reason IS NOT NULL)),
    -- The unique index of a project's commands, which lists them, and
    -- which their servers reference.
    UNIQUE (project_id, id)
) STRICT;

CREATE TABLE server_exec_servers (
    project_id  TEXT    NOT NULL,
    exec_id     TEXT    NOT NULL,
    position    INTEGER NOT NULL CHECK (position >= 0),
    server_id   TEXT    REFERENCES servers (id) ON DELETE SET NULL,
    server_name TEXT    NOT NULL,
    exit_code   INTEGER,
    error       TEXT    CHECK (error IN ('unreachable', 'timeout', 'cancelled', 'sudo_failed', 'failed')),
    message     TEXT,
    PRIMARY KEY (project_id, exec_id, position),
    FOREIGN KEY (project_id, exec_id) REFERENCES server_execs (project_id, id) ON DELETE CASCADE,
    -- An exit code or an error, never both; a message only with an error.
    CHECK (exit_code IS NULL OR error IS NULL),
    CHECK (message IS NULL OR error IS NOT NULL)
) STRICT;

-- The startup's recovery finds the running commands.
CREATE INDEX server_execs_running ON server_execs (status) WHERE status = 'running';
-- The retention job deletes by the time a command ended.
CREATE INDEX server_execs_ended_at ON server_execs (ended_at) WHERE ended_at IS NOT NULL;
-- The list filters by user, and the foreign key looks a user's up.
CREATE INDEX server_execs_user ON server_execs (project_id, user_id, id);
-- The list filters by server, and the foreign key looks a server's up when
-- it's deleted.
CREATE INDEX server_exec_servers_server ON server_exec_servers (server_id) WHERE server_id IS NOT NULL;

INSERT INTO role_permissions (role_id, permission)
SELECT r.id, 'servers.exec'
FROM roles AS r
WHERE r.name = 'maintainer' AND r.kind = 'seeded' AND r.scope = 'project'
  AND EXISTS (SELECT 1 FROM role_permissions AS p WHERE p.role_id = r.id AND p.permission = 'playbooks.create')
  AND EXISTS (SELECT 1 FROM role_permissions AS p WHERE p.role_id = r.id AND p.permission = 'playbook_runs.execute')
  AND NOT EXISTS (SELECT 1 FROM role_permissions AS p WHERE p.role_id = r.id AND p.permission = 'servers.exec');
