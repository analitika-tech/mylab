-- Platform variables for platform playbooks only (DESIGN §10, RES-10): a
-- credential that an admin gives the platform playbooks that name it, which
-- no project's own playbook, stack, Kubernetes resource or server command
-- can read, and no project's variable can replace.
--
-- platform_variables gains:
--   scope  every_project: every project can use the variable, unless it
--          has its own of the same name, which wins: every variable so
--          far, and the default. platform_playbooks: only the runs of the
--          platform playbooks that name it in their platform_only_variables
--          resolve it, always to the platform's value, which no project's
--          variable replaces; everywhere else it resolves as if it didn't
--          exist, and projects don't list it, nor mask it. An admin
--          changes it, either way
--
-- platform_playbooks gains:
--   platform_only_variables  the names of the platform variables that the
--                            playbook may use, whichever their scope, sorted,
--                            each once: a JSON array, [] for none. In its
--                            runs, each name resolves to the platform's
--                            variable, never to the project's. It isn't in
--                            the playbook's file, so an admin sets it, through
--                            the API, even while git manages the file; a
--                            sync that adopts the playbook empties it
--
-- A new column with a default and a check needs no rebuild of the table.

-- +goose Up
ALTER TABLE platform_variables ADD COLUMN scope TEXT NOT NULL DEFAULT 'every_project'
    CHECK (scope IN ('every_project', 'platform_playbooks'));

ALTER TABLE platform_playbooks ADD COLUMN platform_only_variables TEXT NOT NULL DEFAULT '[]'
    CHECK (json_valid(platform_only_variables) AND json_type(platform_only_variables) = 'array');
