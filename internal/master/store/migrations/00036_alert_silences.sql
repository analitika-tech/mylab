-- Personal alert silences and saved filters (DESIGN §8.1, ALR-02): each
-- user's own, which change nothing for anyone else, are never audited, and
-- go with the user's account.
--
-- alert_silences: a user's silences.
--   id              the silence's ID
--   user_id         whose it is
--   rule            the matchers, each NULL for any: an alert is silenced
--   project_id      for the user when it matches every matcher that's set,
--   target_type     and at least one is set. project_id may name a project
--   target_id       that's deleted since, whose alerts it still matches
--   severity
--   expires_at      when it stops matching, or NULL: always, or until the
--   until_alert_id  alert with this ID resolves, when that's set. The
--                   master deletes a silence once it has expired, and once
--                   its alert resolves, or is cleared, which deletes the
--                   alert and so the silence
--   comment         why, for its user
--   created_at      when it was created, and last changed
--   updated_at
--
-- alert_views: the filters of each user's alerts table, an object of
-- strings, as the home page saved them.

-- +goose Up
CREATE TABLE alert_silences (
    id             TEXT    NOT NULL PRIMARY KEY,
    user_id        TEXT    NOT NULL REFERENCES users (id),
    rule           TEXT    CHECK (length(rule) BETWEEN 1 AND 64),
    project_id     TEXT    CHECK (length(project_id) BETWEEN 1 AND 100),
    target_type    TEXT    CHECK (length(target_type) BETWEEN 1 AND 64),
    target_id      TEXT    CHECK (length(target_id) BETWEEN 1 AND 512),
    severity       TEXT    CHECK (severity IN ('warning', 'critical')),
    expires_at     INTEGER,
    until_alert_id TEXT    REFERENCES alerts (id) ON DELETE CASCADE,
    comment        TEXT    NOT NULL DEFAULT '' CHECK (length(comment) <= 1000),
    created_at     INTEGER NOT NULL,
    updated_at     INTEGER NOT NULL,
    -- At least one matcher.
    CHECK (coalesce(rule, project_id, target_type, target_id, severity) IS NOT NULL),
    -- An expiry, or until an alert resolves, or neither: not both.
    CHECK (expires_at IS NULL OR until_alert_id IS NULL)
) STRICT;

CREATE INDEX alert_silences_user ON alert_silences (user_id, id);
CREATE INDEX alert_silences_expires_at ON alert_silences (expires_at) WHERE expires_at IS NOT NULL;
CREATE INDEX alert_silences_until ON alert_silences (until_alert_id) WHERE until_alert_id IS NOT NULL;

CREATE TABLE alert_views (
    user_id    TEXT    NOT NULL PRIMARY KEY REFERENCES users (id),
    filters    TEXT    NOT NULL CHECK (json_valid(filters) AND json_type(filters) = 'object'),
    updated_at INTEGER NOT NULL
) STRICT;
