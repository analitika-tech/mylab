-- GitOps (DESIGN §8.1, GIT-01): the git repositories that mylab follows,
-- the bindings that map one folder of a repository to the platform or to a
-- project, the files that each binding's last sync saw, and the webhooks'
-- deliveries.
--
-- git_repositories: the repositories, a platform resource of the admins.
--   id                    the repository's ID
--   name                  its name, unique: a DNS label, by default the
--                         URL's last segment without .git
--   url                   its URL: ssh://, SCP's user@host:path, https://
--                         or http://, with neither a password nor a token
--   branch                the branch that it follows
--   auth                  none; ssh_key, the repository's own Ed25519
--                         key, which mylab generated, to add on the forge
--                         as a read-only deploy key; or https, a user and
--                         a token
--   ssh_private_key       the SSH key's private key in OpenSSH's format,
--                         sealed with the platform DEK for its row, and
--   ssh_public_key        its public key, as authorized_keys has it, with
--                         the comment mylab-git:<id>. NULL unless ssh_key
--   https_username        the HTTPS user, and the token, sealed. NULL
--   https_token           unless https
--   webhook_secret        the secret that the forge's webhook signs its
--                         deliveries with, sealed: HMAC needs it in clear
--   poll_interval_seconds how often a poll asks for the branch's head: 0
--                         for never, else 60 s to a day
--   host_key              the SSH host key that the syncs accept, pinned
--                         on first use, as authorized_keys has it. NULL
--                         before, and for HTTP
--   pending_host_key      another host key that a sync saw, which waits
--   pending_host_key_at   to be accepted, and when it was first seen
--   next_poll_at          when the next poll is due. NULL when polling is
--                         off
--   sync_requested_at     when a sync was asked for, which the syncer runs
--   sync_trigger          next, and by what: webhook, user, or binding, a
--                         binding created or resumed. NULL when none waits
--   last_sync_at          when the last sync ended, the head that it saw,
--   last_commit           and whether it failed, how and why, in the
--   last_error_code       master's words: never what the forge sent
--   last_error
--   created_at, created_by, updated_at, updated_by
--
-- git_bindings: what maps a folder of a repository into mylab. The mapping
-- lives here, never in the repository, so that a push can't send files
-- into another project.
--   id                  the binding's ID
--   repository_id       its repository, which can't be deleted while it
--                       has bindings
--   kind                platform_docs, platform_playbooks or project
--   project_id          a project binding's project, by its ID, so that a
--                       rename doesn't break it. NULL for the platform's
--   path                the folder, from the repository's root, ending in
--                       "/", or "" for the root itself. Fixed
--   user_id             whom it acts on behalf of: who created it
--   status              pending, before its first sync; ok; error, when
--                       the last sync failed for it; or paused, by a user
--                       or because its user lost a permission that it
--                       needs
--   paused_reason       why it's paused, for people. NULL unless paused
--   paused_permission   the permission that its user lost, when that's why
--   last_commit         the commit of its last good sync, and when
--   last_synced_at
--   last_error          why its last sync failed. NULL when it didn't
--   problems            the files that it skipped or refused, a JSON array
--                       of {path, message}, for people
--   file_count          how many files its folder held at last_commit
--   created_at, updated_at
--
-- git_binding_files: the files of each binding's folder at its last good
-- sync, with git's ID of their content, which the next sync compares.
--   commit_id is the commit in which the binding first saw the file as it
--   is, and changed_at when.
--
-- git_deliveries: each webhook delivery, with what the master did with
-- it. Each repository keeps its 100 most recent.
--   forge      github, gitlab, gitea, forgejo or unknown, from its headers
--   event      the forge's event, such as push
--   delivery   the forge's ID of the delivery, if it sent one
--   ref, after the branch that a push moved, and the commit that it moved
--              to, as the payload says
--   outcome    accepted, a sync was asked for; ignored, such as a push to
--              another branch; or rejected, such as a bad signature
--   reason     why, as a code
--   status     the HTTP status that it got
--   ip         the client's IP address
--
-- git_repositories.manage is a platform permission that only admins hold.
-- git_bindings.manage is a project permission, a maintainer's: seeding gave
-- the maintainer role its permissions once, so a database that was seeded
-- before gets it here, while the role still holds playbooks.create, since a
-- binding brings playbooks (GIT-02).

-- +goose Up
CREATE TABLE git_repositories (
    id                    TEXT    NOT NULL PRIMARY KEY,
    name                  TEXT    NOT NULL UNIQUE CHECK (length(name) BETWEEN 1 AND 63),
    url                   TEXT    NOT NULL CHECK (length(url) BETWEEN 1 AND 1024),
    branch                TEXT    NOT NULL CHECK (length(branch) BETWEEN 1 AND 255),
    auth                  TEXT    NOT NULL CHECK (auth IN ('none', 'ssh_key', 'https')),
    ssh_private_key       BLOB,
    ssh_public_key        TEXT,
    https_username        TEXT    CHECK (length(https_username) BETWEEN 1 AND 256),
    https_token           BLOB,
    webhook_secret        BLOB    NOT NULL,
    poll_interval_seconds INTEGER NOT NULL CHECK (poll_interval_seconds = 0 OR poll_interval_seconds BETWEEN 60 AND 86400),
    host_key              TEXT,
    pending_host_key      TEXT,
    pending_host_key_at   INTEGER,
    next_poll_at          INTEGER,
    sync_requested_at     INTEGER,
    sync_trigger          TEXT    CHECK (sync_trigger IN ('webhook', 'user', 'binding')),
    last_sync_at          INTEGER,
    last_commit           TEXT    CHECK (length(last_commit) = 40),
    last_error_code       TEXT,
    last_error            TEXT    CHECK (length(last_error) <= 1024),
    created_at            INTEGER NOT NULL,
    created_by            TEXT    NOT NULL REFERENCES users (id),
    updated_at            INTEGER NOT NULL,
    updated_by            TEXT    NOT NULL REFERENCES users (id),
    CHECK ((auth = 'ssh_key') = (ssh_private_key IS NOT NULL AND ssh_public_key IS NOT NULL)),
    CHECK (auth = 'ssh_key' OR (ssh_private_key IS NULL AND ssh_public_key IS NULL)),
    CHECK ((auth = 'https') = (https_username IS NOT NULL AND https_token IS NOT NULL)),
    CHECK (auth = 'https' OR (https_username IS NULL AND https_token IS NULL)),
    CHECK ((pending_host_key IS NULL) = (pending_host_key_at IS NULL)),
    CHECK ((poll_interval_seconds = 0) = (next_poll_at IS NULL)),
    CHECK ((sync_requested_at IS NULL) = (sync_trigger IS NULL)),
    CHECK ((last_error_code IS NULL) = (last_error IS NULL))
) STRICT;

-- The syncer looks for the repositories that are due.
CREATE INDEX git_repositories_next_poll ON git_repositories (next_poll_at) WHERE next_poll_at IS NOT NULL;
CREATE INDEX git_repositories_sync_requested ON git_repositories (sync_requested_at) WHERE sync_requested_at IS NOT NULL;

CREATE TABLE git_bindings (
    id                TEXT    NOT NULL PRIMARY KEY,
    repository_id     TEXT    NOT NULL REFERENCES git_repositories (id),
    kind              TEXT    NOT NULL CHECK (kind IN ('platform_docs', 'platform_playbooks', 'project')),
    project_id        TEXT    REFERENCES projects (id) ON DELETE CASCADE,
    path              TEXT    NOT NULL CHECK (length(path) <= 1024 AND (path = '' OR path GLOB '*/')),
    user_id           TEXT    NOT NULL REFERENCES users (id),
    status            TEXT    NOT NULL CHECK (status IN ('pending', 'ok', 'error', 'paused')),
    paused_reason     TEXT    CHECK (length(paused_reason) <= 1024),
    paused_permission TEXT,
    last_commit       TEXT    CHECK (length(last_commit) = 40),
    last_synced_at    INTEGER,
    last_error        TEXT    CHECK (length(last_error) <= 1024),
    problems          TEXT    NOT NULL DEFAULT '[]' CHECK (json_valid(problems) AND json_type(problems) = 'array'),
    file_count        INTEGER NOT NULL DEFAULT 0 CHECK (file_count >= 0),
    created_at        INTEGER NOT NULL,
    updated_at        INTEGER NOT NULL,
    CHECK ((kind = 'project') = (project_id IS NOT NULL)),
    CHECK ((status = 'paused') = (paused_reason IS NOT NULL)),
    CHECK (paused_permission IS NULL OR status = 'paused'),
    CHECK ((last_commit IS NULL) = (last_synced_at IS NULL))
) STRICT;

-- One binding of each kind for the platform, and one for each project: a
-- project's folder, and the company's docs and playbooks, each come from
-- one place.
CREATE UNIQUE INDEX git_bindings_target ON git_bindings (kind, ifnull(project_id, ''));
CREATE INDEX git_bindings_repository ON git_bindings (repository_id);
CREATE INDEX git_bindings_user ON git_bindings (user_id);

CREATE TABLE git_binding_files (
    binding_id TEXT    NOT NULL REFERENCES git_bindings (id) ON DELETE CASCADE,
    path       TEXT    NOT NULL,
    hash       TEXT    NOT NULL CHECK (length(hash) = 40),
    size       INTEGER NOT NULL CHECK (size >= 0),
    commit_id  TEXT    NOT NULL CHECK (length(commit_id) = 40),
    changed_at INTEGER NOT NULL,
    PRIMARY KEY (binding_id, path)
) STRICT, WITHOUT ROWID;

CREATE TABLE git_deliveries (
    id            TEXT    NOT NULL PRIMARY KEY,
    repository_id TEXT    NOT NULL REFERENCES git_repositories (id) ON DELETE CASCADE,
    received_at   INTEGER NOT NULL,
    forge         TEXT    NOT NULL CHECK (forge IN ('github', 'gitlab', 'gitea', 'forgejo', 'unknown')),
    event         TEXT    NOT NULL CHECK (length(event) <= 64),
    delivery      TEXT    NOT NULL CHECK (length(delivery) <= 128),
    ref           TEXT    CHECK (length(ref) <= 255),
    after         TEXT    CHECK (length(after) <= 64),
    outcome       TEXT    NOT NULL CHECK (outcome IN ('accepted', 'ignored', 'rejected')),
    reason        TEXT    NOT NULL CHECK (length(reason) <= 64),
    status        INTEGER NOT NULL CHECK (status BETWEEN 100 AND 599),
    ip            TEXT    NOT NULL
) STRICT;

CREATE INDEX git_deliveries_repository ON git_deliveries (repository_id, id);

INSERT INTO role_permissions (role_id, permission)
SELECT r.id, 'git_bindings.manage'
FROM roles AS r
WHERE r.name = 'maintainer' AND r.kind = 'seeded' AND r.scope = 'project'
  AND EXISTS (SELECT 1 FROM role_permissions AS p WHERE p.role_id = r.id AND p.permission = 'playbooks.create')
  AND NOT EXISTS (SELECT 1 FROM role_permissions AS p WHERE p.role_id = r.id AND p.permission = 'git_bindings.manage');
