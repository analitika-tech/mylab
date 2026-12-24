-- Playbooks from git (DESIGN §8.1, GIT-02): the projects' and the
-- platform's playbooks whose files a git binding's folder holds (GIT-01). A
-- project binding's playbooks/, and the platform's playbooks' binding's
-- folder, each *.yml or *.yaml directly in it, are playbooks named after
-- their files, which each sync writes.
--
-- playbooks and platform_playbooks gain, each:
--   git_binding_id    the binding whose folder holds the playbook's file: a
--                     project's playbook its project's binding, a platform
--                     playbook the platform's playbooks' binding, which the
--                     service checks. NULL for a playbook that didn't come
--                     from git, and once the binding is deleted: the
--                     playbook stays, as a normal one
--   git_path          its file, from the repository's root, such as
--                     projects/web/playbooks/node-setup.yml
--   git_commit        the commit of the last sync that wrote its content, or
--   git_subject       adopted it, and the first line of its message
--   git_detached      1 when a user detached it: a normal playbook again,
--                     whose file its binding skips until it's attached
--   missing_from_git  1 when its file is gone from git, which deletes
--                     nothing
--
-- A playbook is managed by git, and its changes through the API refused,
-- while git_binding_id is set and git_detached is 0. The columns but the
-- binding's stay as they were when the binding is deleted, and mean nothing
-- then.

-- +goose Up
ALTER TABLE playbooks ADD COLUMN git_binding_id TEXT REFERENCES git_bindings (id) ON DELETE SET NULL;
ALTER TABLE playbooks ADD COLUMN git_path TEXT CHECK (length(git_path) BETWEEN 1 AND 1024);
ALTER TABLE playbooks ADD COLUMN git_commit TEXT CHECK (length(git_commit) = 40);
ALTER TABLE playbooks ADD COLUMN git_subject TEXT CHECK (length(git_subject) <= 200);
ALTER TABLE playbooks ADD COLUMN git_detached INTEGER NOT NULL DEFAULT 0 CHECK (git_detached IN (0, 1));
ALTER TABLE playbooks ADD COLUMN missing_from_git INTEGER NOT NULL DEFAULT 0 CHECK (missing_from_git IN (0, 1));

ALTER TABLE platform_playbooks ADD COLUMN git_binding_id TEXT REFERENCES git_bindings (id) ON DELETE SET NULL;
ALTER TABLE platform_playbooks ADD COLUMN git_path TEXT CHECK (length(git_path) BETWEEN 1 AND 1024);
ALTER TABLE platform_playbooks ADD COLUMN git_commit TEXT CHECK (length(git_commit) = 40);
ALTER TABLE platform_playbooks ADD COLUMN git_subject TEXT CHECK (length(git_subject) <= 200);
ALTER TABLE platform_playbooks ADD COLUMN git_detached INTEGER NOT NULL DEFAULT 0 CHECK (git_detached IN (0, 1));
ALTER TABLE platform_playbooks ADD COLUMN missing_from_git INTEGER NOT NULL DEFAULT 0 CHECK (missing_from_git IN (0, 1));

-- The foreign keys look up a binding's playbooks when it's deleted.
CREATE INDEX playbooks_git_binding ON playbooks (git_binding_id) WHERE git_binding_id IS NOT NULL;
CREATE INDEX platform_playbooks_git_binding ON platform_playbooks (git_binding_id) WHERE git_binding_id IS NOT NULL;
