-- The company docs (DESIGN §8.1, DOC-03): what the syncs of the bindings
-- of the company's docs, platform_docs's, and of the projects', project's,
-- brought, from which the master renders each binding's tree of docs into
-- memory, at startup and after each sync. The folders are the navigation,
-- and the files called README.md are the pages.
--
-- company_docs: each binding's docs, as its last sync that handed them on
-- left them. Removed with the binding, and so with its project.
--   binding_id    the binding
--   commit_id     the commit that the sync read, the links to the forge's
--   committed_at  and its time
--   synced_at     when the sync read it
--
-- company_docs_files: the files of each binding's folder at that commit:
-- those of its docs' folder, docs/ for the platform's and
-- projects/<p>/docs/ for a project's, and the others, which only the
-- links' checks need. Removed with the binding.
--   path          the file's path, from the repository's root
--   content       a page's or an image's content: a README.md, or a PNG,
--                 JPEG, GIF or WebP, of the docs' folder. NULL for the
--                 other files, whose content the docs never serve
--   commit_id     the commit in which the binding's syncs first saw the
--   committed_at  file as it is, and its time: the page's age
--
-- A sync hands DOC-03 only the files that changed since the binding's last
-- one, so the bindings of both kinds that synced before DOC-03 forget their
-- files and their last commit, and their repositories sync again: the next
-- sync hands DOC-03 every file of their folders.

-- +goose Up
CREATE TABLE company_docs (
    binding_id   TEXT    NOT NULL PRIMARY KEY REFERENCES git_bindings (id) ON DELETE CASCADE,
    commit_id    TEXT    NOT NULL CHECK (length(commit_id) = 40),
    committed_at INTEGER NOT NULL,
    synced_at    INTEGER NOT NULL
) STRICT;

CREATE TABLE company_docs_files (
    binding_id   TEXT    NOT NULL REFERENCES company_docs (binding_id) ON DELETE CASCADE,
    path         TEXT    NOT NULL CHECK (length(path) BETWEEN 1 AND 4096),
    content      BLOB,
    commit_id    TEXT    NOT NULL CHECK (length(commit_id) = 40),
    committed_at INTEGER NOT NULL,
    PRIMARY KEY (binding_id, path)
) STRICT;

DELETE FROM git_binding_files
WHERE binding_id IN (SELECT id FROM git_bindings WHERE kind IN ('platform_docs', 'project'));

UPDATE git_bindings
SET last_commit = NULL,
    last_synced_at = NULL
WHERE kind IN ('platform_docs', 'project') AND last_commit IS NOT NULL;

UPDATE git_repositories
SET sync_requested_at = coalesce(sync_requested_at, CAST(strftime('%s', 'now') AS INTEGER) * 1000),
    sync_trigger = coalesce(sync_trigger, 'binding')
WHERE id IN (SELECT repository_id FROM git_bindings WHERE kind IN ('platform_docs', 'project'));
