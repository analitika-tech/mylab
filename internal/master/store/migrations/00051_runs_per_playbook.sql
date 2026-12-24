-- Playbooks run side by side (RUN-09, P22): a project's runs of different
-- playbooks no longer wait for each other, and the same playbook never runs
-- twice at once in a project. The runner's uid pool still caps the runs of
-- every project together (§6.7).
--
-- playbook_runs_active, unique on the project until now, becomes a plain
-- index of a project's active runs, which the delete guard and the
-- inventory look up. Each of a run's references gets a partial unique
-- index of the runs that are queued or running, which catches two starts
-- that race past the start's check:
--   playbook_runs_active_playbook           a project's playbook, whose ID
--                                           is the project's alone
--   playbook_runs_active_platform_playbook  a platform playbook, per project,
--                                           so two projects run it at once
--   playbook_runs_active_builtin            a built-in, per project

-- +goose Up
DROP INDEX playbook_runs_active;
CREATE INDEX playbook_runs_active ON playbook_runs (project_id) WHERE status IN ('queued', 'running');
CREATE UNIQUE INDEX playbook_runs_active_playbook ON playbook_runs (playbook_id)
    WHERE playbook_id IS NOT NULL AND status IN ('queued', 'running');
CREATE UNIQUE INDEX playbook_runs_active_platform_playbook ON playbook_runs (project_id, platform_playbook_id)
    WHERE platform_playbook_id IS NOT NULL AND status IN ('queued', 'running');
CREATE UNIQUE INDEX playbook_runs_active_builtin ON playbook_runs (project_id, builtin_key)
    WHERE builtin_key IS NOT NULL AND status IN ('queued', 'running');
