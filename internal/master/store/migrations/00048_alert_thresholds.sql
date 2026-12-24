-- Personal alert thresholds (DESIGN §8.1, ALR-05): each user's own levels
-- of the vitals rules, cpu, memory and disk, at or above the rule's, which
-- hide the shared alerts from that user alone while their value is under
-- the user's threshold. They change nothing for anyone else, are never
-- audited, and go with the user's account, as silences do (ALR-02).
--
-- alert_thresholds: a user's thresholds.
--   id           the threshold's ID
--   user_id      whose it is
--   rule         the vitals rule: disk, memory or cpu
--   above        the percent above which its alerts show to the user: at
--                or above the rule's lowest level, which the service
--                checks, since the rules are in code
--   for_seconds  how long the value must stay above it before they show,
--                which MYLAB_ALERTS_DURATION_SCALE scales as the rules'
--   project_id   the alerts of this project, or NULL for any: a project
--                that's deleted since, whose alerts it still matches
--   target_type  the alerts of this target, server or worker, with
--   target_id    project_id, or NULL for any of the project's or of any
--   created_at   when it was created, and last changed
--   updated_at
-- A user has one threshold of a rule for a project and a target: the most
-- specific of those that match an alert applies, a target's, then a
-- project's, then the rule's.
--
-- alert_threshold_states: what a user's threshold makes of an alert for
-- them, which the engine keeps as each vitals report comes, and a change of
-- the threshold starts again. Only the alerts that a threshold applies to
-- have one; a resolved alert keeps its last.
--   alert_id      the alert, which deletes it with itself
--   user_id       whose threshold
--   threshold_id  the threshold that applies, which deletes it with itself
--   over_since    since when the alert's value has been above the
--                 threshold, without a break, or NULL while it isn't
--   hidden        1 while the alert is hidden from the user: until its
--                 value has been above the threshold for its duration

-- +goose Up
CREATE TABLE alert_thresholds (
    id          TEXT    NOT NULL PRIMARY KEY,
    user_id     TEXT    NOT NULL REFERENCES users (id),
    rule        TEXT    NOT NULL CHECK (rule IN ('disk', 'memory', 'cpu')),
    above       REAL    NOT NULL CHECK (above > 0 AND above <= 100),
    for_seconds INTEGER NOT NULL CHECK (for_seconds BETWEEN 0 AND 604800),
    project_id  TEXT    CHECK (length(project_id) BETWEEN 1 AND 100),
    target_type TEXT    CHECK (target_type IN ('server', 'worker')),
    target_id   TEXT    CHECK (length(target_id) BETWEEN 1 AND 512),
    created_at  INTEGER NOT NULL,
    updated_at  INTEGER NOT NULL,
    -- A target is a type and an ID, of a project.
    CHECK ((target_type IS NULL) = (target_id IS NULL)),
    CHECK (target_id IS NULL OR project_id IS NOT NULL)
) STRICT;

CREATE UNIQUE INDEX alert_thresholds_key
    ON alert_thresholds (user_id, rule, coalesce(project_id, ''), coalesce(target_type, ''), coalesce(target_id, ''));
CREATE INDEX alert_thresholds_rule ON alert_thresholds (rule);

CREATE TABLE alert_threshold_states (
    alert_id     TEXT    NOT NULL REFERENCES alerts (id) ON DELETE CASCADE,
    user_id      TEXT    NOT NULL REFERENCES users (id),
    threshold_id TEXT    NOT NULL REFERENCES alert_thresholds (id) ON DELETE CASCADE,
    over_since   INTEGER,
    hidden       INTEGER NOT NULL CHECK (hidden IN (0, 1)),
    PRIMARY KEY (alert_id, user_id)
) STRICT;

CREATE INDEX alert_threshold_states_threshold ON alert_threshold_states (threshold_id);

