-- SSH keys (DESIGN §6.1, §6.2): the keys with which the master reaches a
-- project's servers.
--
-- ssh_keys: the SSH keys of the projects, each name at most once in a
-- project.
--   id           the key's ID
--   project_id   the project, whose keys are removed with it
--   name         the key's name, trimmed, 1 to 100 characters, unique in
--                the project
--   description  what the key is for, up to 10,000 characters; '' for none
--   key_type     the key's SSH type: ssh-ed25519, ecdsa-sha2-nistp256,
--                ecdsa-sha2-nistp384, ecdsa-sha2-nistp521 or ssh-rsa
--   public_key   the public key, as one authorized_keys line whose comment
--                is mylab:<id>
--   fingerprint  the SHA-256 fingerprint of the public key, as ssh-keygen
--                -l prints it: SHA256: and the unpadded base64 of the hash
--   private_key  the private key, in OpenSSH's format, sealed with the
--                project's DEK for this column of this row. It's never
--                stored in the clear, and the API never returns it
--   created_at   when the key was created
--   created_by   the user who created it, by generating or importing it
--   updated_at   when the key's name or description last changed
--   updated_by   the user who last changed them
--
-- The key material never changes: a new key replaces an old one. Servers
-- that use a key will keep it from being deleted (RES-02).

-- +goose Up
CREATE TABLE ssh_keys (
    id          TEXT    NOT NULL PRIMARY KEY,
    project_id  TEXT    NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    name        TEXT    NOT NULL,
    description TEXT    NOT NULL DEFAULT '',
    key_type    TEXT    NOT NULL CHECK (key_type IN ('ssh-ed25519', 'ecdsa-sha2-nistp256', 'ecdsa-sha2-nistp384',
                                                     'ecdsa-sha2-nistp521', 'ssh-rsa')),
    public_key  TEXT    NOT NULL,
    fingerprint TEXT    NOT NULL,
    private_key BLOB    NOT NULL,
    created_at  INTEGER NOT NULL,
    created_by  TEXT    NOT NULL REFERENCES users (id),
    updated_at  INTEGER NOT NULL,
    updated_by  TEXT    NOT NULL REFERENCES users (id),
    -- A project's keys are read by project, and the foreign key looks them
    -- up when the project is deleted.
    UNIQUE (project_id, name)
) STRICT;
