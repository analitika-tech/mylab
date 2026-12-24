-- The audit events about a target, newest first (NOTE-03): a note's timeline
-- reads those of the note and of each resource that it references, at
-- request time, so it needs them by their target rather than by project.

-- +goose Up
CREATE INDEX audit_events_target ON audit_events (target_type, target_id, id);
