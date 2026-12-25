-- Notes (DESIGN §8.1, NOTE-01): what the platform and its projects hold, and
-- what will need doing, each note with the resources that it's about.
--
-- notes: the platform's notes and the projects'.
--   id            the note's ID
--   project_id    its project, which deletes it with itself; NULL for a
--                 platform note
--   title         1 to 200 characters
--   description   Markdown, up to 65,536 bytes: the audit log keeps each
--                 edit, so there are no versions
--   labels        a JSON array of labels, such as ["secret-rotation"]
--   links         a JSON array of links outside myLab: {url, title}, either
--                 of which may be empty, as for a file that a script reads
--   state         open, done or archived: an archived note is read-only
--   done_at       when it was last marked done, by whom, and the comment of
--   done_by       what was done: set by done, kept by archive, and cleared
--   done_comment  by reopen. The audit log keeps every earlier one
--   archived_at   when it was archived, and by whom: only while archived
--   archived_by
--   created_at    when it was created, and last changed, by whom
--   created_by
--   updated_at
--   updated_by
--
-- note_refs: the resources that a note is about, in its order. A reference
-- has no foreign key: it names a resource by its type and ID, which a rename
-- doesn't change, and stays when the resource is deleted, which the API
-- then shows. The service checks, when it writes one, that the resource
-- exists in the note's scope.
--   note_id   the note, which deletes it with itself
--   position  its place in the note's list, from 0
--   type      the resource's type: the target type of its audit events
--   ref_id    the resource's ID
--
-- notes.read and notes.manage are new project permissions: seeding gave
-- the seeded roles their permissions once, so a database that was seeded
-- before gets them here, as the roles' definitions now hold them (RBAC-08):
--
--   viewer, operator, maintainer   notes.read     while it holds project.read
--   operator, maintainer           notes.manage   while it holds project.read
--
-- A role that has the permission already is left as it is.
-- platform_notes.read and platform_notes.manage are platform permissions,
-- which only admins hold by default.

-- +goose Up
CREATE TABLE notes (
    id           TEXT    NOT NULL PRIMARY KEY,
    project_id   TEXT    REFERENCES projects (id) ON DELETE CASCADE,
    title        TEXT    NOT NULL CHECK (length(title) BETWEEN 1 AND 200),
    description  TEXT    NOT NULL DEFAULT '' CHECK (length(CAST(description AS BLOB)) <= 65536),
    labels       TEXT    NOT NULL DEFAULT '[]' CHECK (json_valid(labels) AND json_type(labels) = 'array'),
    links        TEXT    NOT NULL DEFAULT '[]' CHECK (json_valid(links) AND json_type(links) = 'array'),
    state        TEXT    NOT NULL DEFAULT 'open' CHECK (state IN ('open', 'done', 'archived')),
    done_at      INTEGER,
    done_by      TEXT    REFERENCES users (id),
    done_comment TEXT    CHECK (length(done_comment) <= 10000),
    archived_at  INTEGER,
    archived_by  TEXT    REFERENCES users (id),
    created_at   INTEGER NOT NULL,
    created_by   TEXT    NOT NULL REFERENCES users (id),
    updated_at   INTEGER NOT NULL,
    updated_by   TEXT    NOT NULL REFERENCES users (id),
    -- A done note has when, by whom and what; an open one none of it.
    CHECK ((done_at IS NULL) = (done_by IS NULL) AND (done_at IS NULL) = (done_comment IS NULL)),
    CHECK (state <> 'done' OR done_at IS NOT NULL),
    CHECK (state <> 'open' OR done_at IS NULL),
    -- Only an archived note has when and by whom.
    CHECK ((state = 'archived') = (archived_at IS NOT NULL)),
    CHECK ((archived_at IS NULL) = (archived_by IS NULL))
) STRICT;

-- The lists, newest change first: a project's, and the platform's, and the
-- board's, of several projects.
CREATE INDEX notes_project ON notes (project_id, updated_at, id);
CREATE INDEX notes_updated ON notes (updated_at, id);

CREATE TABLE note_refs (
    note_id  TEXT    NOT NULL REFERENCES notes (id) ON DELETE CASCADE,
    position INTEGER NOT NULL CHECK (position BETWEEN 0 AND 49),
    type     TEXT    NOT NULL CHECK (type IN ('variable', 'registry', 'ssh_key', 'server', 'stack', 'resource',
                                              'namespace', 'playbook', 'webhook_token', 'deployment', 'worker',
                                              'join_token', 'platform_variable', 'platform_playbook', 'user',
                                              'project')),
    ref_id   TEXT    NOT NULL CHECK (length(ref_id) BETWEEN 1 AND 100),
    PRIMARY KEY (note_id, position),
    UNIQUE (note_id, type, ref_id)
) STRICT;

-- The notes that reference a resource.
CREATE INDEX note_refs_target ON note_refs (type, ref_id);

WITH grants (role, permission) AS (
    VALUES
        ('viewer',     'notes.read'),
        ('operator',   'notes.read'),
        ('maintainer', 'notes.read'),
        ('operator',   'notes.manage'),
        ('maintainer', 'notes.manage')
)
INSERT INTO role_permissions (role_id, permission)
SELECT r.id, g.permission
FROM grants AS g
JOIN roles AS r ON r.name = g.role AND r.kind = 'seeded' AND r.scope = 'project'
WHERE EXISTS (SELECT 1 FROM role_permissions AS p WHERE p.role_id = r.id AND p.permission = 'project.read')
  AND NOT EXISTS (SELECT 1 FROM role_permissions AS p WHERE p.role_id = r.id AND p.permission = g.permission);
