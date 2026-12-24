-- Servers (DESIGN §6.4, §7.3): the SSH-reachable hosts of the projects,
-- with their pinned host keys.
--
-- servers: the servers of the projects, each name at most once in a
-- project, and each host key pinned for at most one server.
--   id                    the server's ID
--   project_id            the project, whose servers are removed with it
--   name                  the server's name, a DNS label, unique in the
--                         project: its host name in Ansible inventories
--   description           what the server is for, up to 10,000 characters;
--                         '' for none
--   address               what the master connects to: an IP address or a
--                         DNS name, without a scheme or a port
--   port                  the SSH port, 1 to 65535
--   ssh_user              the user that the master signs in as
--   ssh_key_id            the SSH key of the project that the master signs
--                         in with. A key that servers use can't be deleted
--   cluster_role          manager or worker: the server's role in the
--                         project's cluster, which the cluster playbook reads
--   host_key_type         the type of the pinned host key: ssh-ed25519,
--                         ecdsa-sha2-nistp256, ecdsa-sha2-nistp384,
--                         ecdsa-sha2-nistp521 or ssh-rsa, the types of the
--                         host key algorithms that the master offers
--   host_key              the pinned host key, as SSH's public key format
--                         writes it: its type and its base64, without a
--                         comment. Every connection to the server checks
--                         that the server presents it
--   host_key_fingerprint  the SHA-256 fingerprint of the pinned host key, as
--                         ssh-keygen -l prints it
--   pending_host_key_type, pending_host_key, pending_host_key_fingerprint
--                         the other host key that a connection saw, which
--                         waits to be accepted, as for the pinned key; NULL
--                         when there's none
--   pending_host_key_seen_at
--                         when a connection first saw the pending key
--   created_at            when the server was created
--   created_by            the user who created it
--   updated_at            when the server last changed: its fields, or its
--                         pinned host key
--   updated_by            the user who last changed it
--
-- A host key is pinned for one server at most, across the projects: one
-- host can't be in two projects, whose clusters would fight over one Docker
-- engine. A pending key isn't pinned, so it can be another server's.
--
-- The foreign key on (project_id, ssh_key_id) keeps a server's SSH key in
-- the server's project. Its action is NO ACTION, which SQLite checks at the
-- end of the statement, not RESTRICT, which it checks at once: deleting a
-- project deletes its keys and its servers in one statement, in no set
-- order.

-- +goose Up
-- The parent key of the servers' SSH keys. id alone is unique already.
CREATE UNIQUE INDEX ssh_keys_project_id_id ON ssh_keys (project_id, id);

CREATE TABLE servers (
    id                           TEXT    NOT NULL PRIMARY KEY,
    project_id                   TEXT    NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    name                         TEXT    NOT NULL,
    description                  TEXT    NOT NULL DEFAULT '',
    address                      TEXT    NOT NULL,
    port                         INTEGER NOT NULL CHECK (port BETWEEN 1 AND 65535),
    ssh_user                     TEXT    NOT NULL,
    ssh_key_id                   TEXT    NOT NULL,
    cluster_role                 TEXT    NOT NULL CHECK (cluster_role IN ('manager', 'worker')),
    host_key_type                TEXT    NOT NULL CHECK (host_key_type IN ('ssh-ed25519', 'ecdsa-sha2-nistp256',
                                                                   'ecdsa-sha2-nistp384', 'ecdsa-sha2-nistp521',
                                                                   'ssh-rsa')),
    host_key                     TEXT    NOT NULL UNIQUE,
    host_key_fingerprint         TEXT    NOT NULL,
    pending_host_key_type        TEXT    CHECK (pending_host_key_type IN ('ssh-ed25519', 'ecdsa-sha2-nistp256',
                                                                      'ecdsa-sha2-nistp384', 'ecdsa-sha2-nistp521',
                                                                      'ssh-rsa')),
    pending_host_key             TEXT,
    pending_host_key_fingerprint TEXT,
    pending_host_key_seen_at     INTEGER,
    created_at                   INTEGER NOT NULL,
    created_by                   TEXT    NOT NULL REFERENCES users (id),
    updated_at                   INTEGER NOT NULL,
    updated_by                   TEXT    NOT NULL REFERENCES users (id),
    FOREIGN KEY (project_id, ssh_key_id) REFERENCES ssh_keys (project_id, id),
    -- A pending key has all its columns, or none.
    CHECK ((pending_host_key IS NULL) = (pending_host_key_type IS NULL)
        AND (pending_host_key IS NULL) = (pending_host_key_fingerprint IS NULL)
        AND (pending_host_key IS NULL) = (pending_host_key_seen_at IS NULL)),
    -- A project's servers are read by project, and the foreign key looks
    -- them up when the project is deleted.
    UNIQUE (project_id, name)
) STRICT;

-- The foreign key looks up a key's servers when the key is deleted, and so
-- does the check that refuses to delete a key in use.
CREATE INDEX servers_ssh_key ON servers (project_id, ssh_key_id);
