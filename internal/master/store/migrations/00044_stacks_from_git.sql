-- Stacks and Kubernetes resources from git (DESIGN §8.1, GIT-03): a Swarm
-- project's stacks, each <stack>/compose.yaml in its binding's folder, and a
-- Kubernetes project's resources, each <namespace>/<name>.yaml or .yml,
-- which each sync writes as revisions, and, with the binding's
-- auto-deploy, deploys.
--
-- stacks and resources gain the git columns of playbooks (00042):
--   git_binding_id     the binding whose folder holds the object's file: its
--                      project's binding, which the service checks. NULL for
--                      one that didn't come from git, and once the binding
--                      is deleted: the object stays, as a normal one
--   git_path           its file, from the repository's root, such as
--                      projects/web/caddy/compose.yaml
--   git_commit         the commit of the last sync that wrote a revision of
--   git_subject        it, or adopted it, and the first line of its message
--   git_hash           the SHA-256 of the file as that sync read it: a sync
--                      writes the file as a revision when it differs from
--                      this, and, while it's NULL, as at an adoption and
--                      after an attach, when it differs from the latest
--                      revision. A restore that differs from the file so
--                      stays until the file changes
--   git_detached       1 when a user detached it: a normal object again,
--                      whose file its binding skips until it's attached
--   missing_from_git   1 when its file is gone from git, which deletes
--                      nothing and undeploys nothing
--   git_paused_at      when a restore of an older revision paused its
--   git_paused_by      binding's auto-deploy for it, who restored it, and
--   git_paused_reason  why, for people. NULL unless it's paused: the next
--                      sync that finds its file changed resumes it
--
-- stack_revisions and resource_revisions gain:
--   git_commit, git_subject  a revision's commit, and the first line of its
--                            message, when a sync wrote it (source git);
--                            NULL for the others
--
-- git_bindings gains:
--   auto_deploy  1 when a project's binding deploys each revision that its
--                syncs write, with the trigger gitops, on behalf of its
--                user; 0, the default, and always the platform's
--
-- An object is managed by git, and its changes through the API refused,
-- while git_binding_id is set and git_detached is 0. The columns but the
-- binding's stay as they were when the binding is deleted, and mean nothing
-- then.

-- +goose Up
ALTER TABLE stacks ADD COLUMN git_binding_id TEXT REFERENCES git_bindings (id) ON DELETE SET NULL;
ALTER TABLE stacks ADD COLUMN git_path TEXT CHECK (length(git_path) BETWEEN 1 AND 1024);
ALTER TABLE stacks ADD COLUMN git_commit TEXT CHECK (length(git_commit) = 40);
ALTER TABLE stacks ADD COLUMN git_subject TEXT CHECK (length(git_subject) <= 200);
ALTER TABLE stacks ADD COLUMN git_hash TEXT CHECK (length(git_hash) = 64);
ALTER TABLE stacks ADD COLUMN git_detached INTEGER NOT NULL DEFAULT 0 CHECK (git_detached IN (0, 1));
ALTER TABLE stacks ADD COLUMN missing_from_git INTEGER NOT NULL DEFAULT 0 CHECK (missing_from_git IN (0, 1));
ALTER TABLE stacks ADD COLUMN git_paused_at INTEGER;
ALTER TABLE stacks ADD COLUMN git_paused_by TEXT REFERENCES users (id);
ALTER TABLE stacks ADD COLUMN git_paused_reason TEXT CHECK (length(git_paused_reason) <= 1024);

ALTER TABLE resources ADD COLUMN git_binding_id TEXT REFERENCES git_bindings (id) ON DELETE SET NULL;
ALTER TABLE resources ADD COLUMN git_path TEXT CHECK (length(git_path) BETWEEN 1 AND 1024);
ALTER TABLE resources ADD COLUMN git_commit TEXT CHECK (length(git_commit) = 40);
ALTER TABLE resources ADD COLUMN git_subject TEXT CHECK (length(git_subject) <= 200);
ALTER TABLE resources ADD COLUMN git_hash TEXT CHECK (length(git_hash) = 64);
ALTER TABLE resources ADD COLUMN git_detached INTEGER NOT NULL DEFAULT 0 CHECK (git_detached IN (0, 1));
ALTER TABLE resources ADD COLUMN missing_from_git INTEGER NOT NULL DEFAULT 0 CHECK (missing_from_git IN (0, 1));
ALTER TABLE resources ADD COLUMN git_paused_at INTEGER;
ALTER TABLE resources ADD COLUMN git_paused_by TEXT REFERENCES users (id);
ALTER TABLE resources ADD COLUMN git_paused_reason TEXT CHECK (length(git_paused_reason) <= 1024);

ALTER TABLE stack_revisions ADD COLUMN git_commit TEXT CHECK (length(git_commit) = 40);
ALTER TABLE stack_revisions ADD COLUMN git_subject TEXT CHECK (length(git_subject) <= 200);
ALTER TABLE resource_revisions ADD COLUMN git_commit TEXT CHECK (length(git_commit) = 40);
ALTER TABLE resource_revisions ADD COLUMN git_subject TEXT CHECK (length(git_subject) <= 200);

ALTER TABLE git_bindings ADD COLUMN auto_deploy INTEGER NOT NULL DEFAULT 0 CHECK (auto_deploy IN (0, 1));

-- The foreign keys look up a binding's stacks and resources when it's
-- deleted, and a binding's view lists those whose auto-deploy is paused.
CREATE INDEX stacks_git_binding ON stacks (git_binding_id) WHERE git_binding_id IS NOT NULL;
CREATE INDEX resources_git_binding ON resources (git_binding_id) WHERE git_binding_id IS NOT NULL;
