-- name: CreateAlert :exec
-- CreateAlert stores an alert that a rule raised.
INSERT INTO alerts (
    id, project_id, rule, severity, target_type, target_id, target_name, subject, group_key, state, summary,
    value, started_at, fired_at, resolved_at
) VALUES (
    @id, @project_id, @rule, @severity, @target_type, @target_id, @target_name, @subject, @group_key, @state,
    @summary, @value, @started_at, @fired_at, @resolved_at
);

-- name: UpdateAlert :exec
-- UpdateAlert changes an alert of the project: its state, severity,
-- summary, value and times.
UPDATE alerts
SET state       = @state,
    severity    = @severity,
    summary     = @summary,
    value       = @value,
    fired_at    = @fired_at,
    resolved_at = @resolved_at
WHERE project_id = @project_id AND id = @id;

-- name: DeleteAlert :exec
-- DeleteAlert deletes an alert of the project, with its changes: a pending
-- one whose condition ended before it fired.
DELETE FROM alerts
WHERE project_id = @project_id AND id = @id;

-- name: CreateAlertChange :exec
-- CreateAlertChange stores a change of an alert's state.
INSERT INTO alert_changes (id, alert_id, state, severity, summary, value, at)
VALUES (@id, @alert_id, @state, @severity, @summary, @value, @at);

-- name: ListActiveAlerts :many
-- ListActiveAlerts returns every pending and firing alert, which the
-- alerts' engine continues from when the master starts.
-- unscoped: the engine evaluates every project's alerts.
SELECT *
FROM alerts
WHERE state != 'resolved'
ORDER BY id;

-- name: GetAlert :one
-- GetAlert returns the alert with the ID.
-- unscoped: an alert is found by its ID alone, and the service checks that
-- the caller may read its project's.
SELECT *
FROM alerts
WHERE id = @id;

-- name: ListAlerts :many
-- ListAlerts returns up to row_limit alerts, newest first, from those
-- before before_id, an alert's ID or one that sorts after every ID: of
-- every project when all_projects is 1, or else of the projects whose IDs
-- project_ids lists, a JSON array. Each filter that isn't NULL selects the alerts that match it: the
-- project, the rule, the severity, the state, the target's type and ID,
-- and since, the alerts that were pending or firing at or after it.
-- silenced is show for every alert, hide for those that none of the user's
-- silences that are active at the time now matches, and only for those that
-- one matches. The alerts that one of the user's thresholds hides are left
-- out (ALR-05).
-- unscoped: the caller reads the projects whose IDs the service gives, of
-- those that they may read, or every project's with alerts.read_all.
SELECT alerts.*
FROM alerts
WHERE alerts.id < @before_id
  AND (CAST(@all_projects AS INTEGER) = 1 OR alerts.project_id IN (SELECT value FROM json_each(CAST(@project_ids AS TEXT))))
  AND (sqlc.narg('project_id') IS NULL OR alerts.project_id = sqlc.narg('project_id'))
  AND (sqlc.narg('rule') IS NULL OR alerts.rule = sqlc.narg('rule'))
  AND (sqlc.narg('severity') IS NULL OR alerts.severity = sqlc.narg('severity'))
  AND (sqlc.narg('state') IS NULL OR alerts.state = sqlc.narg('state'))
  AND (sqlc.narg('target_type') IS NULL OR alerts.target_type = sqlc.narg('target_type'))
  AND (sqlc.narg('target_id') IS NULL OR alerts.target_id = sqlc.narg('target_id'))
  AND (sqlc.narg('since') IS NULL OR alerts.resolved_at IS NULL OR alerts.resolved_at >= sqlc.narg('since'))
  AND (CAST(@silenced AS TEXT) = 'show' OR (CAST(@silenced AS TEXT) = 'only') = EXISTS (
      SELECT 1
      FROM alert_silences AS s
      WHERE s.user_id = @user_id
        AND (s.expires_at IS NULL OR s.expires_at > @now)
        AND (s.rule IS NULL OR s.rule = alerts.rule)
        AND (s.project_id IS NULL OR s.project_id = alerts.project_id)
        AND (s.target_type IS NULL OR s.target_type = alerts.target_type)
        AND (s.target_id IS NULL OR s.target_id = alerts.target_id)
        AND (s.severity IS NULL OR s.severity = alerts.severity)))
  AND NOT EXISTS (
      SELECT 1
      FROM alert_threshold_states AS h
      WHERE h.alert_id = alerts.id AND h.user_id = @user_id AND h.hidden = 1)
ORDER BY alerts.id DESC
LIMIT @row_limit;

-- name: ListAlertChanges :many
-- ListAlertChanges returns an alert's changes, in order.
SELECT *
FROM alert_changes
WHERE alert_id = @alert_id
ORDER BY id;

-- name: DeleteResolvedAlertsBefore :execrows
-- DeleteResolvedAlertsBefore deletes up to row_limit of the alerts that
-- resolved before a time, the oldest first, with their changes.
-- unscoped: retention applies to every project's alerts, deleted projects'
-- too.
DELETE FROM alerts
WHERE id IN (
    SELECT old.id
    FROM alerts AS old
    WHERE old.resolved_at < @before
    ORDER BY old.resolved_at
    LIMIT @row_limit
);
