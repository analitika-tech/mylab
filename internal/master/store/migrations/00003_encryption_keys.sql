-- Encryption keys (DESIGN §6.2): the data-encryption keys (DEKs), each
-- stored only wrapped under a key-encryption key (KEK).
--
--   id           the DEK's ID, a UUIDv7, which every ciphertext names
--   scope        platform for the one platform DEK, or project
--   project_id   the project of a project DEK, NULL for the platform DEK.
--                It isn't a foreign key: the project's deletion deletes its
--                DEK in the same transaction (PRJ-01)
--   kek_id       the ID of the KEK that wraps the DEK
--   wrapped_key  the DEK, wrapped under that KEK (DESIGN §6.2 has the layout)
--   created_at   when the DEK was created
--   rotated_at   when keys rotate last re-wrapped it, NULL if never

-- +goose Up
CREATE TABLE encryption_keys (
    id          TEXT    NOT NULL PRIMARY KEY,
    scope       TEXT    NOT NULL CHECK (scope IN ('platform', 'project')),
    project_id  TEXT,
    kek_id      TEXT    NOT NULL,
    wrapped_key BLOB    NOT NULL,
    created_at  INTEGER NOT NULL,
    rotated_at  INTEGER,
    CHECK ((scope = 'platform') = (project_id IS NULL))
) STRICT;

-- At most one platform DEK, and at most one DEK per project.
CREATE UNIQUE INDEX encryption_keys_platform ON encryption_keys (scope) WHERE scope = 'platform';
CREATE UNIQUE INDEX encryption_keys_project ON encryption_keys (project_id);
