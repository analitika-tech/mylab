-- name: CreateInvite :one
-- CreateInvite stores a new pending invite, and returns it.
INSERT INTO invites (id, email, status, token_hash, expires_at, created_at, created_by)
VALUES (@id, @email, 'pending', @token_hash, @expires_at, @created_at, @created_by)
RETURNING *;

-- name: AddInviteGrant :exec
-- AddInviteGrant adds a grant to the invite: the role, in the project for a
-- project grant, whose role_scope is project, or on the platform when
-- project_id is NULL, whose role_scope is platform.
INSERT INTO invite_grants (invite_id, project_id, role_id, role_scope)
VALUES (@invite_id, @project_id, @role_id, @role_scope);

-- name: GetInvite :one
-- GetInvite returns the invite with the ID.
SELECT *
FROM invites
WHERE id = @id;

-- name: GetInviteByTokenHash :one
-- GetInviteByTokenHash returns the invite whose current token has the hash.
SELECT *
FROM invites
WHERE token_hash = @token_hash;

-- name: ListInvites :many
-- ListInvites returns up to row_limit of the invites, in the order of their
-- IDs, from the one after after_id: those of the status, unless status is
-- ''. A pending invite that expires at or before now counts as expired.
-- Each comes with its grants, as a JSON array of {"project_id",
-- "project_name", "role_id", "role_name"} objects, read in the same
-- statement, so that they're consistent; the project's are null for a
-- platform grant.
-- unscoped: an invite's grants span projects.
SELECT i.*,
       CAST((SELECT json_group_array(json_object('project_id', g.project_id, 'project_name', p.name,
                                                 'role_id', g.role_id, 'role_name', r.name))
             FROM invite_grants g
             JOIN roles r ON r.id = g.role_id
             LEFT JOIN projects p ON p.id = g.project_id
             WHERE g.invite_id = i.id) AS TEXT) AS grants
FROM invites i
WHERE i.id > @after_id
  AND (CAST(@status AS TEXT) = ''
    OR iif(i.status = 'pending' AND i.expires_at <= @now, 'expired', i.status) = @status)
ORDER BY i.id
LIMIT @row_limit;

-- name: ListInviteGrants :many
-- ListInviteGrants returns the grants of the invite, with the names of
-- their projects and roles, in no particular order. A platform grant's
-- project_id and project_name are NULL.
-- unscoped: an invite's grants span projects.
SELECT g.project_id,
       p.name AS project_name,
       g.role_id,
       r.name AS role_name
FROM invite_grants g
JOIN roles r ON r.id = g.role_id
LEFT JOIN projects p ON p.id = g.project_id
WHERE g.invite_id = @invite_id;

-- name: DeleteInviteGrants :exec
-- DeleteInviteGrants deletes the grants of the invite.
-- unscoped: an invite's grants span projects.
DELETE FROM invite_grants
WHERE invite_id = @invite_id;

-- name: ClaimInvite :one
-- ClaimInvite marks the invite whose current token has the hash accepted at
-- now, and returns it, if it's pending and expires after now. Otherwise it
-- changes nothing, and returns no row.
UPDATE invites
SET status = 'accepted',
    accepted_at = CAST(@now AS INTEGER)
WHERE token_hash = @token_hash AND status = 'pending' AND expires_at > @now
RETURNING *;

-- name: SetInviteAcceptedBy :exec
-- SetInviteAcceptedBy records the user that accepting the invite with the
-- ID created, once ClaimInvite marked it accepted.
UPDATE invites
SET accepted_by = @accepted_by
WHERE id = @id;

-- name: RevokeInvite :execrows
-- RevokeInvite marks the invite with the ID revoked at now by the user with
-- the ID revoked_by, if it's pending and expires after now.
UPDATE invites
SET status = 'revoked',
    revoked_at = CAST(@now AS INTEGER),
    revoked_by = @revoked_by
WHERE id = @id AND status = 'pending' AND expires_at > @now;

-- name: ReissueInvite :one
-- ReissueInvite gives the invite with the ID a new token, whose hash is
-- token_hash, and the expiry expires_at, counts the resend, and returns the
-- invite. The caller checks that the invite is pending, in the same
-- transaction.
UPDATE invites
SET token_hash = @token_hash,
    expires_at = @expires_at,
    resent_count = resent_count + 1
WHERE id = @id
RETURNING *;

-- name: ExpireDueInviteOf :many
-- ExpireDueInviteOf marks the pending invite of the email address expired,
-- if it expires at or before now, and returns its ID.
UPDATE invites
SET status = 'expired'
WHERE email = @email AND status = 'pending' AND expires_at <= @now
RETURNING id;

-- name: ExpireInvites :many
-- ExpireInvites marks up to row_limit of the pending invites that expire at
-- or before now as expired, and returns their IDs.
UPDATE invites
SET status = 'expired'
WHERE id IN (
    SELECT due.id
    FROM invites AS due
    WHERE due.status = 'pending' AND due.expires_at <= @now
    LIMIT @row_limit
)
RETURNING id;
