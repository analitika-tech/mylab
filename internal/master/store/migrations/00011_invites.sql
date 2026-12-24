-- Invites (DESIGN §6.3, §7.3): the emails through which everyone but the
-- bootstrap admin joins, and the roles that each gives.
--
-- invites: the invites, of every status.
--   id            the invite's ID
--   email         the invitee's email address, normalized
--   status        pending, accepted, revoked or expired
--   token_hash    the SHA-256 of the invite's current token, in lowercase
--                 hex. The token itself is never stored. A resend replaces
--                 it, which stops the old token from working
--   expires_at    when the current token stops working: 7 days after it
--                 was issued
--   resent_count  how many times the invite was resent
--   created_at    when the invite was created
--   created_by    the user who created it: the inviter
--   accepted_at   when it was accepted; NULL unless it was
--   accepted_by   the user that accepting it created; NULL unless it was
--                 accepted
--   revoked_at    when it was revoked; NULL unless it was
--   revoked_by    the user who revoked it; NULL unless it was revoked
--
-- A token works while its invite is pending and expires_at is in the
-- future. A job marks the pending invites past expires_at as expired.
--
-- invite_grants: the roles that a pending invite gives, each at most once.
-- They're deleted when the invite stops being pending, so that only
-- pending invites keep a role from being deleted.
--   invite_id   the invite, whose grants are removed with it
--   project_id  the project of a project grant, whose grants are removed
--               with it; NULL for a platform grant
--   role_id     the role, which can't be deleted while a grant names it
--   role_scope  project for a project grant, and platform for a platform
--               one: with role_id, it references a role of that scope

-- +goose Up
CREATE TABLE invites (
    id           TEXT    NOT NULL PRIMARY KEY,
    email        TEXT    NOT NULL,
    status       TEXT    NOT NULL CHECK (status IN ('pending', 'accepted', 'revoked', 'expired')),
    token_hash   TEXT    NOT NULL UNIQUE,
    expires_at   INTEGER NOT NULL,
    resent_count INTEGER NOT NULL DEFAULT 0 CHECK (resent_count >= 0),
    created_at   INTEGER NOT NULL,
    created_by   TEXT    NOT NULL REFERENCES users (id),
    accepted_at  INTEGER,
    accepted_by  TEXT    REFERENCES users (id),
    revoked_at   INTEGER,
    revoked_by   TEXT    REFERENCES users (id),
    CHECK ((status = 'accepted') = (accepted_at IS NOT NULL)),
    CHECK (accepted_by IS NULL OR status = 'accepted'),
    CHECK ((status = 'revoked') = (revoked_at IS NOT NULL)),
    CHECK (revoked_by IS NULL OR status = 'revoked')
) STRICT;

-- An email address has at most one pending invite.
CREATE UNIQUE INDEX invites_pending_email ON invites (email) WHERE status = 'pending';

-- The expiry job finds the pending invites past their expiry.
CREATE INDEX invites_pending_expiry ON invites (expires_at) WHERE status = 'pending';

CREATE TABLE invite_grants (
    invite_id  TEXT NOT NULL REFERENCES invites (id) ON DELETE CASCADE,
    project_id TEXT REFERENCES projects (id) ON DELETE CASCADE,
    role_id    TEXT NOT NULL,
    role_scope TEXT NOT NULL CHECK (role_scope = iif(project_id IS NULL, 'platform', 'project')),
    FOREIGN KEY (role_id, role_scope) REFERENCES roles (id, scope)
) STRICT;

-- An invite gives each role at most once in each project, and on the
-- platform; and its grants are read, and deleted, by invite.
CREATE UNIQUE INDEX invite_grants_unique ON invite_grants (invite_id, ifnull(project_id, ''), role_id);

-- The foreign key when a project is deleted.
CREATE INDEX invite_grants_project ON invite_grants (project_id);

-- Deleting a role counts the pending invites that give it, and the foreign
-- key looks them up.
CREATE INDEX invite_grants_role ON invite_grants (role_id);
