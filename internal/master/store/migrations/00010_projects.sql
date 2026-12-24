-- Projects and project role bindings (DESIGN §7.3, §11).
--
-- projects: the projects, the unit of isolation and of RBAC.
--   id            the project's ID
--   name          the project's name, trimmed, 1 to 100 characters; two
--                 projects may share one
--   description   what the project is for, in markdown, up to 10,000
--                 characters; '' for none
--   cluster_type  the type of the project's one cluster: swarm, or
--                 kubernetes, which is reserved. It's set at creation and
--                 never changes
--   created_at    when the project was created
--   created_by    the user who created it
--   updated_at    when the project last changed
--   updated_by    the user who last changed it
--
-- project_role_bindings: the project roles that each user holds in each
-- project, each at most once.
--   project_id  the project, whose bindings are removed with it
--   user_id     the user, whose bindings are removed with them
--   role_id     the role, which can't be deleted while it's bound
--   role_scope  always project: with role_id, it references a role of the
--               project scope, so that no binding grants a platform role
--               in a project
--   granted_by  the user who granted the role, such as the creator of the
--               project for their owner role; NULL for the master
--   granted_at  when the role was granted
--
-- What a project owns is removed with it. Its DEK, in encryption_keys,
-- doesn't reference it: the project's deletion deletes the DEK in the same
-- transaction. Its audit events stay, as history.

-- +goose Up
CREATE TABLE projects (
    id           TEXT    NOT NULL PRIMARY KEY,
    name         TEXT    NOT NULL,
    description  TEXT    NOT NULL DEFAULT '',
    cluster_type TEXT    NOT NULL CHECK (cluster_type IN ('swarm', 'kubernetes')),
    created_at   INTEGER NOT NULL,
    created_by   TEXT    NOT NULL REFERENCES users (id),
    updated_at   INTEGER NOT NULL,
    updated_by   TEXT    NOT NULL REFERENCES users (id)
) STRICT;

CREATE TABLE project_role_bindings (
    project_id TEXT    NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    user_id    TEXT    NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    role_id    TEXT    NOT NULL,
    role_scope TEXT    NOT NULL DEFAULT 'project' CHECK (role_scope = 'project'),
    granted_by TEXT    REFERENCES users (id),
    granted_at INTEGER NOT NULL,
    PRIMARY KEY (project_id, user_id, role_id),
    FOREIGN KEY (role_id, role_scope) REFERENCES roles (id, scope)
) STRICT;

-- A user's bindings: their effective permissions, the projects they see,
-- and the foreign key when a user is deleted.
CREATE INDEX project_role_bindings_user ON project_role_bindings (user_id, project_id);

-- Deleting a role counts its bindings, and the foreign key looks them up.
CREATE INDEX project_role_bindings_role ON project_role_bindings (role_id);
