-- The alerts (DESIGN §8.1, ALR-01): each alert that a built-in rule raised
-- for a project's target, and each change of its state, kept as history for
-- MYLAB_ALERTS_RETENTION after it resolved. Never in the audit log, which a
-- constant flow would flood.
--
-- alerts: the alerts, pending, firing or resolved.
--   id           the alert's ID
--   project_id   the project, which may be deleted since: the history is
--                kept, as the audit log keeps a deleted project's events,
--                and its deletion resolves the project's alerts
--   rule         the built-in rule that raised it, such as service_down
--   severity     warning or critical: the highest that held, since a disk
--                alert's goes up from warning to critical, never down
--   target_type  what it's about: server, node, cluster, service, workload,
--   target_id    worker, playbook_run or deployment, its ID, and its name
--   target_name  when the alert was raised
--   subject      what tells two alerts of one rule and target apart, such
--                as a disk alert's filesystem, or ''
--   group_key    what an event's alert resolves by, such as the playbook of
--                a failed run, or the stack of a failed deployment: the
--                next success of the same resolves it; '' for the others
--   state        pending, while its condition holds for less than the
--                rule's duration; firing; resolved. A pending alert whose
--                condition ends before its duration never fired, and is
--                deleted
--   summary      what it says, such as "Disk / on ovh-swarm-2 at 91%", as
--                of its latest change
--   value        the figure that it's about, such as a percent, as of its
--                latest change, or NULL
--   started_at   when its condition was first seen to hold, when it fired,
--   fired_at     and when it resolved
--   resolved_at
--
-- At most one alert of a rule, a target and a subject in a project is
-- pending or firing at once: one that fires again after resolving is a new
-- alert. A daily job deletes the resolved alerts older than
-- MYLAB_ALERTS_RETENTION, with their changes.
--
-- alert_changes: each change of an alert's state, in order: pending,
-- firing (again when its severity went up), resolved.
--   id         the change's ID, in order
--   alert_id   the alert, with which it's deleted
--   state      the alert's state after the change
--   severity   its severity after the change
--   summary    its summary and value at the change
--   value
--   at         when it changed
--
-- alerts.read and alerts.read_all are new permissions of the catalog.
-- Seeding gave the viewer, operator and maintainer roles their permissions
-- once, so a database that was seeded before has those roles without
-- alerts.read. Each of them gets it here while it still holds
-- monitoring.read, whose cluster the alerts are mostly about: an admin who
-- took that away keeps that choice.

-- +goose Up
CREATE TABLE alerts (
    id          TEXT    NOT NULL PRIMARY KEY,
    project_id  TEXT    NOT NULL,
    rule        TEXT    NOT NULL CHECK (length(rule) BETWEEN 1 AND 64),
    severity    TEXT    NOT NULL CHECK (severity IN ('warning', 'critical')),
    target_type TEXT    NOT NULL CHECK (length(target_type) BETWEEN 1 AND 64),
    target_id   TEXT    NOT NULL CHECK (length(target_id) BETWEEN 1 AND 512),
    target_name TEXT    NOT NULL CHECK (length(target_name) <= 512),
    subject     TEXT    NOT NULL DEFAULT '' CHECK (length(subject) <= 512),
    group_key   TEXT    NOT NULL DEFAULT '' CHECK (length(group_key) <= 512),
    state       TEXT    NOT NULL CHECK (state IN ('pending', 'firing', 'resolved')),
    summary     TEXT    NOT NULL CHECK (length(summary) BETWEEN 1 AND 1024),
    value       REAL,
    started_at  INTEGER NOT NULL,
    fired_at    INTEGER,
    resolved_at INTEGER,
    -- A firing alert has fired, and a resolved one has resolved; a pending
    -- one has neither, since a pending one that ends is deleted.
    CHECK ((state = 'pending') = (fired_at IS NULL)),
    CHECK ((state = 'resolved') = (resolved_at IS NOT NULL))
) STRICT;

-- One pending or firing alert per rule, target and subject in a project.
CREATE UNIQUE INDEX alerts_active ON alerts (project_id, rule, target_type, target_id, subject)
    WHERE state != 'resolved';
-- The lists, newest first, a project's or every project's.
CREATE INDEX alerts_project ON alerts (project_id, id);
-- The retention job.
CREATE INDEX alerts_resolved_at ON alerts (resolved_at) WHERE resolved_at IS NOT NULL;

CREATE TABLE alert_changes (
    id       TEXT    NOT NULL PRIMARY KEY,
    alert_id TEXT    NOT NULL REFERENCES alerts (id) ON DELETE CASCADE,
    state    TEXT    NOT NULL CHECK (state IN ('pending', 'firing', 'resolved')),
    severity TEXT    NOT NULL CHECK (severity IN ('warning', 'critical')),
    summary  TEXT    NOT NULL CHECK (length(summary) BETWEEN 1 AND 1024),
    value    REAL,
    at       INTEGER NOT NULL
) STRICT;

CREATE INDEX alert_changes_alert ON alert_changes (alert_id, id);

INSERT INTO role_permissions (role_id, permission)
SELECT r.id, 'alerts.read'
FROM roles AS r
WHERE r.name IN ('viewer', 'operator', 'maintainer') AND r.kind = 'seeded' AND r.scope = 'project'
  AND EXISTS (SELECT 1 FROM role_permissions AS p WHERE p.role_id = r.id AND p.permission = 'monitoring.read')
  AND NOT EXISTS (SELECT 1 FROM role_permissions AS p WHERE p.role_id = r.id AND p.permission = 'alerts.read');
