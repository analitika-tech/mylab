-- Registries (DESIGN §6.1, §6.2, §6.4): the container registries whose
-- credentials the master keeps for a project's deploys.
--
-- registries: the registries of the projects, each name and each host at
-- most once in a project.
--   id           the registry's ID
--   project_id   the project, whose registries are removed with it
--   name         the registry's name, trimmed, 1 to 100 characters, unique
--                in the project
--   description  what the registry is for, up to 10,000 characters; '' for
--                none
--   url          the registry's URL: https:// or http://, its host in lower
--                case, its port, if any, and its path, if any, without a
--                trailing slash. http:// is only ever what a user gave
--   host         the URL's host and port, in lower case, unique in the
--                project: what deploys match the images' registries with
--                (DEP-04). docker.io, index.docker.io and
--                registry-1.docker.io are all docker.io
--   username     the user that the master signs in to the registry as
--   password     the password, sealed with the project's DEK for this
--                column of this row. It's never stored in the clear, and
--                the API never returns it
--   created_at   when the registry was created
--   created_by   the user who created it
--   updated_at   when the registry last changed
--   updated_by   the user who last changed it
--
-- A registry always has a password: has_password, in the API, is always
-- true. Deleting a registry checks nothing: deploys look the credentials up
-- when they start.

-- +goose Up
CREATE TABLE registries (
    id          TEXT    NOT NULL PRIMARY KEY,
    project_id  TEXT    NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    name        TEXT    NOT NULL,
    description TEXT    NOT NULL DEFAULT '',
    url         TEXT    NOT NULL CHECK (url GLOB 'https://?*' OR url GLOB 'http://?*'),
    host        TEXT    NOT NULL,
    username    TEXT    NOT NULL,
    password    BLOB    NOT NULL,
    created_at  INTEGER NOT NULL,
    created_by  TEXT    NOT NULL REFERENCES users (id),
    updated_at  INTEGER NOT NULL,
    updated_by  TEXT    NOT NULL REFERENCES users (id),
    -- A project's registries are read by project, and the foreign key
    -- looks them up when the project is deleted.
    UNIQUE (project_id, name),
    -- Deploys look the credentials up by host.
    UNIQUE (project_id, host)
) STRICT;
