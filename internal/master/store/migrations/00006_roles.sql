-- Roles and platform role bindings (DESIGN §7).
--
-- roles: the roles that bindings grant.
--   id           the role's ID
--   name         the role's name, unique, such as maintainer
--   description  what the role is for
--   scope        platform or project: where the role is granted, and the
--                scope of every permission it holds
--   kind         builtin (admin and owner, whose permissions the master
--                computes from the catalog), seeded (created once, at the
--                first startup, and editable) or custom (created by an
--                admin)
--   created_at   when the role was created
--   created_by   the user who created it; NULL for the master, which
--                creates the built-in and seeded roles
--   updated_at   when the role last changed
--   updated_by   the user who changed it; NULL for the master
--
-- role_permissions: the permissions that each role holds, named as in the
-- catalog (DESIGN §7.1), which is in the code. Built-in roles hold none
-- here. A role's permissions are removed with it.
--
-- platform_role_bindings: the platform roles that each user holds, each at
-- most once.
--   user_id     the user, whose bindings are removed with them
--   role_id     the role, which can't be deleted while it's bound
--   role_scope  always platform: with role_id, it references a role of the
--               platform scope, so that no binding grants a project role
--               for the whole platform
--   granted_by  the user who granted the role; NULL for the master, as for
--               the bootstrap admin's admin
--   granted_at  when the role was granted
--
-- Seeding records in instance_metadata, as roles_seeded_at, when it created
-- the seeded roles, so that it never creates them again: an admin's edits
-- and deletions stick.

-- +goose Up
CREATE TABLE roles (
    id          TEXT    NOT NULL PRIMARY KEY,
    name        TEXT    NOT NULL UNIQUE,
    description TEXT    NOT NULL,
    scope       TEXT    NOT NULL CHECK (scope IN ('platform', 'project')),
    kind        TEXT    NOT NULL CHECK (kind IN ('builtin', 'seeded', 'custom')),
    created_at  INTEGER NOT NULL,
    created_by  TEXT    REFERENCES users (id),
    updated_at  INTEGER NOT NULL,
    updated_by  TEXT    REFERENCES users (id),
    -- The parent key of the bindings' references, which name the scope.
    UNIQUE (id, scope)
) STRICT;

CREATE TABLE role_permissions (
    role_id    TEXT NOT NULL REFERENCES roles (id) ON DELETE CASCADE,
    permission TEXT NOT NULL,
    PRIMARY KEY (role_id, permission)
) STRICT;

CREATE TABLE platform_role_bindings (
    user_id    TEXT    NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    role_id    TEXT    NOT NULL,
    role_scope TEXT    NOT NULL DEFAULT 'platform' CHECK (role_scope = 'platform'),
    granted_by TEXT    REFERENCES users (id),
    granted_at INTEGER NOT NULL,
    PRIMARY KEY (user_id, role_id),
    FOREIGN KEY (role_id, role_scope) REFERENCES roles (id, scope)
) STRICT;

-- Deleting a role counts its bindings, and the foreign key looks them up.
CREATE INDEX platform_role_bindings_role ON platform_role_bindings (role_id);
