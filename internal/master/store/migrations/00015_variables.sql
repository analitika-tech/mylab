-- Variables (DESIGN §10): the projects' environment variables, which
-- stacks, configs, Swarm secrets and playbooks reference by name.
--
-- variables: the variables of the projects, each name at most once in a
-- project.
--   id           the variable's ID, which the API doesn't show: deploys
--                name Swarm secrets after it (DEP-04)
--   project_id   the project, whose variables are removed with it
--   name         the variable's name, matching ^[A-Z_][A-Z0-9_]{0,127}$,
--                unique in the project. It never changes: stacks and
--                playbooks reference it. The master refuses the reserved
--                names: those that start with MYLAB_ or DOCKER_, and PATH,
--                HOME, USER and SHELL
--   description  what the variable is for, up to 10,000 characters; '' for
--                none
--   secret       1 when the value is write-only and masked in output, and
--                otherwise 0. It's turned on, never off
--   value        the value, sealed with the project's DEK for this column
--                of this row, secret or not: up to 64 KiB of UTF-8 without
--                NUL bytes, at least 8 characters without the white space
--                around it when the variable is secret. It's never stored
--                in the clear, and the API never returns a secret one
--   version      1 at first, and 1 more on each change of the value
--   created_at   when the variable was created
--   created_by   the user who created it
--   updated_at   when the variable last changed
--   updated_by   the user who last changed it

-- +goose Up
CREATE TABLE variables (
    id          TEXT    NOT NULL PRIMARY KEY,
    project_id  TEXT    NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    name        TEXT    NOT NULL CHECK (length(name) BETWEEN 1 AND 128 AND name GLOB '[A-Z_]*'
                                        AND NOT name GLOB '*[^A-Z0-9_]*'),
    description TEXT    NOT NULL DEFAULT '',
    secret      INTEGER NOT NULL DEFAULT 0 CHECK (secret IN (0, 1)),
    value       BLOB    NOT NULL,
    version     INTEGER NOT NULL DEFAULT 1 CHECK (version >= 1),
    created_at  INTEGER NOT NULL,
    created_by  TEXT    NOT NULL REFERENCES users (id),
    updated_at  INTEGER NOT NULL,
    updated_by  TEXT    NOT NULL REFERENCES users (id),
    -- A project's variables are listed, and resolved, by name, and the
    -- foreign key looks them up when the project is deleted.
    UNIQUE (project_id, name)
) STRICT;
