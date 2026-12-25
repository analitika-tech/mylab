-- A project's custom checks (DESIGN §8.1, ALR-04): what mylab doesn't run
-- itself, such as a storage layer on the hosts, which the master checks
-- every interval, and whose failure fires the rule custom_check, with the
-- check as its target. They're the project's, shared by its members as the
-- rules are, and deleted with it.
--
-- alert_checks: a project's checks.
--   id                the check's ID
--   project_id        its project
--   name              its name in the project, a DNS label
--   description       for people
--   kind              url: the master sends a request; command: over SSH,
--                     on the project's servers, as RUN-07's commands run
--   method            a URL check's method, URL and expected status: a
--   url               3xx can be expected, since no redirect is followed.
--   expected_status   NULL for a command check
--   command           a command check's shell command, with its ${NAME}
--   server_ids        references; its servers, a JSON array of IDs, or
--   all_servers       all_servers for every server of the project when it
--   no_root           runs; and no_root, as a command's. NULL for a URL
--                     check
--   timeout_seconds   how long a request or a command may take
--   interval_seconds  how often it runs: at least 30 s
--   for_seconds       how long it must fail before its alert fires, which
--                     MYLAB_ALERTS_DURATION_SCALE scales
--   severity          its alert's severity
--   next_run_at       when it runs next
--   last_run_at       when it last ran, whether it passed, and what its
--   last_ok           last run said
--   last_summary
--   created_by        who created it, and when
--   created_at
--
-- alerts.checks.manage is a new permission of the catalog, the first of
-- three parts (decided with the user on 2026-12-15). Seeding gave the
-- maintainer role its permissions once, so a database that was seeded
-- before has that role without it. It gets it here while it still holds
-- alerts.read, as ALR-01's migration gave alerts.read while the role held
-- monitoring.read: an admin who took the alerts away from maintainers keeps
-- that choice.

-- +goose Up
CREATE TABLE alert_checks (
    id               TEXT    NOT NULL PRIMARY KEY,
    project_id       TEXT    NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    name             TEXT    NOT NULL CHECK (length(name) BETWEEN 1 AND 63),
    description      TEXT    NOT NULL DEFAULT '' CHECK (length(description) <= 1000),
    kind             TEXT    NOT NULL CHECK (kind IN ('url', 'command')),
    method           TEXT    CHECK (method IN ('GET', 'HEAD', 'POST')),
    url              TEXT    CHECK (length(url) BETWEEN 1 AND 2048),
    expected_status  INTEGER CHECK (expected_status BETWEEN 100 AND 599),
    command          TEXT    CHECK (length(command) BETWEEN 1 AND 16384),
    server_ids       TEXT    CHECK (json_valid(server_ids) AND json_type(server_ids) = 'array'),
    all_servers      INTEGER CHECK (all_servers IN (0, 1)),
    no_root          INTEGER CHECK (no_root IN (0, 1)),
    timeout_seconds  INTEGER NOT NULL CHECK (timeout_seconds BETWEEN 1 AND 3600),
    interval_seconds INTEGER NOT NULL CHECK (interval_seconds BETWEEN 30 AND 86400),
    for_seconds      INTEGER NOT NULL CHECK (for_seconds BETWEEN 0 AND 86400),
    severity         TEXT    NOT NULL CHECK (severity IN ('warning', 'critical')),
    next_run_at      INTEGER NOT NULL,
    last_run_at      INTEGER,
    last_ok          INTEGER CHECK (last_ok IN (0, 1)),
    last_summary     TEXT    CHECK (length(last_summary) <= 1024),
    created_by       TEXT    NOT NULL,
    created_at       INTEGER NOT NULL,
    UNIQUE (project_id, name),
    -- A URL check has its method, URL and status, and a command check its
    -- command, servers and no_root: neither has the other's.
    CHECK ((kind = 'url') = (method IS NOT NULL AND url IS NOT NULL AND expected_status IS NOT NULL)),
    CHECK ((kind = 'command') = (command IS NOT NULL AND server_ids IS NOT NULL AND all_servers IS NOT NULL
                                 AND no_root IS NOT NULL)),
    CHECK (kind = 'url' OR (method IS NULL AND url IS NULL AND expected_status IS NULL)),
    CHECK (kind = 'command' OR (command IS NULL AND server_ids IS NULL AND all_servers IS NULL AND no_root IS NULL)),
    CHECK (timeout_seconds <= interval_seconds),
    CHECK ((last_run_at IS NULL) = (last_ok IS NULL))
) STRICT;

CREATE INDEX alert_checks_due ON alert_checks (next_run_at);

INSERT INTO role_permissions (role_id, permission)
SELECT r.id, 'alerts.checks.manage'
FROM roles AS r
WHERE r.name = 'maintainer' AND r.kind = 'seeded' AND r.scope = 'project'
  AND EXISTS (SELECT 1 FROM role_permissions AS p WHERE p.role_id = r.id AND p.permission = 'alerts.read')
  AND NOT EXISTS (SELECT 1 FROM role_permissions AS p WHERE p.role_id = r.id AND p.permission = 'alerts.checks.manage');
