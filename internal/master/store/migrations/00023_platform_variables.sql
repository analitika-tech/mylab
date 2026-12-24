-- Platform variables (DESIGN §10, RES-07): the variables that the
-- installation's admins keep for every project, which stacks, configs, Swarm
-- secrets and playbooks reference as they do the project's own. A project's
-- own variable of the same name wins.
--
-- platform_variables: the platform's variables, each name at most once. The
-- columns are those of variables (00015_variables.sql), without a project.
--   id           the variable's ID, which the API doesn't show: deploys
--                name Swarm secrets after it (DEP-04)
--   name         the variable's name, matching ^[A-Z_][A-Z0-9_]{0,127}$,
--                unique on the platform. It never changes. The master
--                refuses the reserved names, as for a project's variable
--   description  what the variable is for, up to 10,000 characters; '' for
--                none
--   secret       1 when the value is write-only and masked in the output of
--                every project, and otherwise 0. It's turned on, never off
--   value        the value, sealed with the platform's DEK for this column
--                of this row, secret or not. It's never stored in the clear,
--                and the API never returns a secret one
--   version      1 at first, and 1 more on each change of the value
--   created_at   when the variable was created
--   created_by   the user who created it
--   updated_at   when the variable last changed
--   updated_by   the user who last changed it
--
-- Each item of the variables_used of playbook_runs and stack_deployments,
-- {name, version, secret}, gains a scope: 'project' or 'platform'. The runs
-- and deployments so far used the variables of their projects.

-- +goose Up
CREATE TABLE platform_variables (
    id          TEXT    NOT NULL PRIMARY KEY,
    name        TEXT    NOT NULL UNIQUE
                        CHECK (length(name) BETWEEN 1 AND 128 AND name GLOB '[A-Z_]*'
                               AND NOT name GLOB '*[^A-Z0-9_]*'),
    description TEXT    NOT NULL DEFAULT '',
    secret      INTEGER NOT NULL DEFAULT 0 CHECK (secret IN (0, 1)),
    value       BLOB    NOT NULL,
    version     INTEGER NOT NULL DEFAULT 1 CHECK (version >= 1),
    created_at  INTEGER NOT NULL,
    created_by  TEXT    NOT NULL REFERENCES users (id),
    updated_at  INTEGER NOT NULL,
    updated_by  TEXT    NOT NULL REFERENCES users (id)
) STRICT;

-- json_each reads an array in its order, which json_group_array keeps.
UPDATE playbook_runs
SET variables_used = (SELECT json_group_array(json_set(u.value, '$.scope', 'project'))
                      FROM json_each(playbook_runs.variables_used) AS u)
WHERE json_array_length(variables_used) > 0;

UPDATE stack_deployments
SET variables_used = (SELECT json_group_array(json_set(u.value, '$.scope', 'project'))
                      FROM json_each(stack_deployments.variables_used) AS u)
WHERE json_array_length(variables_used) > 0;
