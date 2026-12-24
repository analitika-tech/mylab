-- Namespaces (DESIGN §8.1, K8S-04): the namespaces of a Kubernetes project,
-- which myLab creates and deletes in its cluster, and the only ones that it
-- manages: the worker writes only in them.
--
-- namespaces: the namespaces of the projects, each name at most once in a
-- project.
--   id           the namespace's ID, its cluster namespace's label
--                mylab.namespace_id
--   project_id   the project, whose namespaces are removed with it, though
--                deleting a project needs its namespaces deleted first
--   name         the namespace's name in the cluster: a DNS label, 1 to 63
--                lower-case letters, digits and hyphens, starting with a
--                letter and ending with a letter or a digit; never default,
--                mylab-system or one that starts with kube-
--   description  what the namespace is for, up to 10,000 characters; ''
--                for none
--   created_at   when the namespace was created
--   created_by   the user who created it
--   updated_at   when its description last changed
--   updated_by   the user who last changed it
--
-- A namespace's name never changes. Its resources (K8S-05) will keep it
-- from being deleted.

-- +goose Up
CREATE TABLE namespaces (
    id          TEXT    NOT NULL PRIMARY KEY,
    project_id  TEXT    NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    name        TEXT    NOT NULL CHECK (length(name) BETWEEN 1 AND 63
                                        AND name NOT GLOB '*[^a-z0-9-]*'
                                        AND name GLOB '[a-z]*'
                                        AND name NOT GLOB '*-'
                                        AND name <> 'default' AND name <> 'mylab-system'
                                        AND name NOT GLOB 'kube-*'),
    description TEXT    NOT NULL DEFAULT '' CHECK (length(description) <= 10000),
    created_at  INTEGER NOT NULL,
    created_by  TEXT    NOT NULL REFERENCES users (id),
    updated_at  INTEGER NOT NULL,
    updated_by  TEXT    NOT NULL REFERENCES users (id),
    -- A project's namespaces are read by project, and the foreign key looks
    -- them up when the project is deleted.
    UNIQUE (project_id, name)
) STRICT;
