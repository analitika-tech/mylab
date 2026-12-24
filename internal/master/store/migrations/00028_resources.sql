-- Resources (DESIGN §8.1, K8S-05): a Kubernetes project's resources, each a
-- named YAML file of one or more Kubernetes objects, with revisions, as a
-- Swarm project's stacks (DEP-01).
--
-- resources: the resources of the projects, each name at most once in a
-- project.
--   id           the resource's ID
--   project_id   the project, whose resources are removed with it
--   name         1 to 63 lower-case letters, digits and hyphens, starting
--                with a letter: unique in the project, and never changed
--   description  what the resource is for, up to 10,000 characters
--   namespace    the default namespace of the objects that name none, a
--                namespace of the project's (K8S-04) when it was set; ''
--                for none
--   created_at   when it was created, and by whom
--   created_by
--   updated_at   when it, or its latest revision, last changed, and by
--   updated_by   whom
--
-- resource_revisions: as stack_revisions, each resource's immutable
-- revisions, numbered from 1, the highest of which is its desired state.
--   content_type  application/vnd.mylab.kubernetes+yaml
--   content       the YAML file, at most 1 MiB
--   source        save, restore, or git (#59, reserved)
--   restored_from the number of the revision that a restore copied
--
-- resource_objects: the objects of each resource's latest revision, which
-- the revision's transaction replaces: each object, by its group, kind,
-- namespace and name, belongs to one resource of the project, which the
-- unique key holds however many requests race.
--   api_group     the object's API group, '' for the core group
--   version       its API version, such as v1
--   kind          its kind, such as Deployment
--   namespace     its namespace, a namespace of the project's
--   name          its name

-- +goose Up
CREATE TABLE resources (
    id          TEXT    NOT NULL PRIMARY KEY,
    project_id  TEXT    NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    name        TEXT    NOT NULL CHECK (length(name) BETWEEN 1 AND 63
                                        AND name GLOB '[a-z]*'
                                        AND NOT name GLOB '*[^a-z0-9-]*'),
    description TEXT    NOT NULL DEFAULT '' CHECK (length(description) <= 10000),
    namespace   TEXT    NOT NULL DEFAULT '',
    created_at  INTEGER NOT NULL,
    created_by  TEXT    NOT NULL REFERENCES users (id),
    updated_at  INTEGER NOT NULL,
    updated_by  TEXT    NOT NULL REFERENCES users (id),
    UNIQUE (project_id, name),
    -- The parent key of the revisions and the objects.
    UNIQUE (project_id, id)
) STRICT;

CREATE TABLE resource_revisions (
    id            TEXT    NOT NULL PRIMARY KEY,
    project_id    TEXT    NOT NULL,
    resource_id   TEXT    NOT NULL,
    number        INTEGER NOT NULL CHECK (number >= 1),
    description   TEXT    NOT NULL DEFAULT '',
    content_type  TEXT    NOT NULL CHECK (content_type = 'application/vnd.mylab.kubernetes+yaml'),
    content       TEXT    NOT NULL CHECK (length(CAST(content AS BLOB)) <= 1048576),
    content_hash  TEXT    NOT NULL CHECK (length(content_hash) = 64 AND NOT content_hash GLOB '*[^0-9a-f]*'),
    source        TEXT    NOT NULL CHECK (source IN ('save', 'restore', 'git')),
    restored_from INTEGER CHECK (restored_from >= 1),
    created_at    INTEGER NOT NULL,
    created_by    TEXT    NOT NULL REFERENCES users (id),
    -- A restore names the revision that it copied, and only a restore.
    CHECK ((source = 'restore') = (restored_from IS NOT NULL)),
    -- Also the index of a resource's revisions, newest first.
    UNIQUE (resource_id, number),
    FOREIGN KEY (project_id, resource_id) REFERENCES resources (project_id, id) ON DELETE CASCADE
) STRICT;

CREATE TABLE resource_objects (
    project_id  TEXT NOT NULL,
    resource_id TEXT NOT NULL,
    api_group   TEXT NOT NULL,
    version     TEXT NOT NULL,
    kind        TEXT NOT NULL,
    namespace   TEXT NOT NULL,
    name        TEXT NOT NULL,
    -- An object belongs to one resource of the project.
    UNIQUE (project_id, api_group, kind, namespace, name),
    FOREIGN KEY (project_id, resource_id) REFERENCES resources (project_id, id) ON DELETE CASCADE
) STRICT;

-- A resource's objects, and a namespace's.
CREATE INDEX resource_objects_resource ON resource_objects (project_id, resource_id);
CREATE INDEX resource_objects_namespace ON resource_objects (project_id, namespace);
