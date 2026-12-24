-- The seeded roles of a database seeded before DEP-07, K8S-04, K8S-05 and
-- K8S-06 (DESIGN §7.2, RBAC-08): seeding creates them once, so that an
-- admin's edits stick, and gave them only the permissions of the catalog of
-- then. Their definitions have since gained:
--
--   viewer, operator, maintainer   namespaces.read, resources.read
--   maintainer                     webhooks.manage, namespaces.manage,
--                                  resources.create, resources.update,
--                                  resources.delete, resources.undeploy
--
-- Each is given to the seeded role that its definition names, by name, and
-- only while the role still holds its Swarm counterpart, which lets it do
-- the same to a Swarm project: an admin who took that away keeps the
-- choice. A role that has the permission already is left as it is.
--
--   namespaces.read     monitoring.read
--   resources.read      stacks.read
--   namespaces.manage   stacks.create
--   resources.create    stacks.create
--   resources.update    stacks.update
--   resources.delete    stacks.delete
--   resources.undeploy  stacks.undeploy
--   webhooks.manage     deployments.create
--
-- A fresh database's seeding gives them all, after the migrations.

-- +goose Up
WITH grants (role, permission, counterpart) AS (
    VALUES
        ('viewer',     'namespaces.read',    'monitoring.read'),
        ('operator',   'namespaces.read',    'monitoring.read'),
        ('maintainer', 'namespaces.read',    'monitoring.read'),
        ('viewer',     'resources.read',     'stacks.read'),
        ('operator',   'resources.read',     'stacks.read'),
        ('maintainer', 'resources.read',     'stacks.read'),
        ('maintainer', 'namespaces.manage',  'stacks.create'),
        ('maintainer', 'resources.create',   'stacks.create'),
        ('maintainer', 'resources.update',   'stacks.update'),
        ('maintainer', 'resources.delete',   'stacks.delete'),
        ('maintainer', 'resources.undeploy', 'stacks.undeploy'),
        ('maintainer', 'webhooks.manage',    'deployments.create')
)
INSERT INTO role_permissions (role_id, permission)
SELECT r.id, g.permission
FROM grants AS g
JOIN roles AS r ON r.name = g.role AND r.kind = 'seeded' AND r.scope = 'project'
WHERE EXISTS (SELECT 1 FROM role_permissions AS p WHERE p.role_id = r.id AND p.permission = g.counterpart)
  AND NOT EXISTS (SELECT 1 FROM role_permissions AS p WHERE p.role_id = r.id AND p.permission = g.permission);
