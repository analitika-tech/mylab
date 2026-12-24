-- Platform playbooks (DESIGN §6.7, RES-06): the Ansible playbooks that the
-- installation's admins keep for every project, whose runs may run plays on
-- the master itself.
--
-- platform_playbooks: the platform's playbooks, each name at most once. The
-- columns are those of playbooks (00016_playbooks.sql), without a project.
--   id            the playbook's ID
--   name          the playbook's name, trimmed, 1 to 100 characters, unique
--   description   what the playbook is for, up to 10,000 characters; '' for
--                 none
--   content       the playbook: one YAML document, up to 1 MiB, that passed
--                 the master's validation when it was saved. It isn't
--                 encrypted, and every signed-in user may read it: secrets
--                 belong in the projects' variables
--   content_hash  the SHA-256 of the content, in lower-case hex
--   version       1 at first, and 1 more on each change of the content
--   created_at    when the playbook was created
--   created_by    the user who created it
--   updated_at    when the playbook last changed
--   updated_by    the user who last changed it
--
-- playbook_runs gains the platform playbook that a run copied.
--   platform_playbook_id  the platform playbook; NULL for a project's and
--                         for a built-in one, and once the playbook is
--                         deleted: the link is history (DESIGN §8), and the
--                         run keeps its copy
--
-- A run comes from one of the three at most. The table's own check keeps
-- playbook_id and builtin_key apart, and the new column's keeps it apart
-- from both, so the table needs no rebuild: the runs and their output stay
-- as they are.

-- +goose Up
CREATE TABLE platform_playbooks (
    id           TEXT    NOT NULL PRIMARY KEY,
    name         TEXT    NOT NULL UNIQUE,
    description  TEXT    NOT NULL DEFAULT '',
    content      TEXT    NOT NULL CHECK (length(CAST(content AS BLOB)) <= 1048576),
    content_hash TEXT    NOT NULL CHECK (length(content_hash) = 64 AND NOT content_hash GLOB '*[^0-9a-f]*'),
    version      INTEGER NOT NULL DEFAULT 1 CHECK (version >= 1),
    created_at   INTEGER NOT NULL,
    created_by   TEXT    NOT NULL REFERENCES users (id),
    updated_at   INTEGER NOT NULL,
    updated_by   TEXT    NOT NULL REFERENCES users (id)
) STRICT;

ALTER TABLE playbook_runs ADD COLUMN platform_playbook_id TEXT
    REFERENCES platform_playbooks (id) ON DELETE SET NULL
    CHECK (platform_playbook_id IS NULL OR (playbook_id IS NULL AND builtin_key IS NULL));

-- The foreign key looks up a platform playbook's runs when the playbook is
-- deleted, and so does the list filtered by it.
CREATE INDEX playbook_runs_platform_playbook ON playbook_runs (platform_playbook_id)
    WHERE platform_playbook_id IS NOT NULL;
