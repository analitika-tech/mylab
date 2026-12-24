-- Playbooks (DESIGN §6.7, §10): the Ansible playbooks of the projects,
-- which their runs execute (RUN-02).
--
-- playbooks: the playbooks of the projects, each name at most once in a
-- project.
--   id            the playbook's ID
--   project_id    the project, whose playbooks are removed with it
--   name          the playbook's name, trimmed, 1 to 100 characters, unique
--                 in the project
--   description   what the playbook is for, up to 10,000 characters; '' for
--                 none
--   content       the playbook: one YAML document, up to 1 MiB, that passed
--                 the master's validation when it was saved. It isn't
--                 encrypted: secrets belong in variables, which the
--                 playbook references as mylab_vars.NAME
--   content_hash  the SHA-256 of the content, in lower-case hex
--   version       1 at first, and 1 more on each change of the content
--   created_at    when the playbook was created
--   created_by    the user who created it
--   updated_at    when the playbook last changed
--   updated_by    the user who last changed it
--
-- The variables that a playbook references aren't stored: the master reads
-- them from the content. Runs keep their own copy of the content (RUN-02),
-- so that changing or deleting a playbook never changes their history.

-- +goose Up
CREATE TABLE playbooks (
    id           TEXT    NOT NULL PRIMARY KEY,
    project_id   TEXT    NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    name         TEXT    NOT NULL,
    description  TEXT    NOT NULL DEFAULT '',
    content      TEXT    NOT NULL CHECK (length(CAST(content AS BLOB)) <= 1048576),
    content_hash TEXT    NOT NULL CHECK (length(content_hash) = 64 AND NOT content_hash GLOB '*[^0-9a-f]*'),
    version      INTEGER NOT NULL DEFAULT 1 CHECK (version >= 1),
    created_at   INTEGER NOT NULL,
    created_by   TEXT    NOT NULL REFERENCES users (id),
    updated_at   INTEGER NOT NULL,
    updated_by   TEXT    NOT NULL REFERENCES users (id),
    -- A project's playbooks are read by project, and the foreign key looks
    -- them up when the project is deleted.
    UNIQUE (project_id, name)
) STRICT;
