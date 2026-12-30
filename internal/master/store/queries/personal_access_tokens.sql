-- name: CreatePersonalAccessToken :one
-- CreatePersonalAccessToken stores a new token, and returns it.
INSERT INTO personal_access_tokens (id, user_id, name, token_hash, permissions, project_ids, expires_at, created_at,
                                    created_with_oidc)
VALUES (@id, @user_id, @name, @token_hash, @permissions, @project_ids, @expires_at, @created_at, @created_with_oidc)
RETURNING *;

-- name: CountActivePersonalAccessTokens :one
-- CountActivePersonalAccessTokens returns how many of the user's tokens are
-- active at now: neither revoked nor expired.
SELECT count(*)
FROM personal_access_tokens
WHERE user_id = @user_id AND revoked_at IS NULL AND expires_at > @now;

-- name: ActivePersonalAccessTokenNamed :one
-- ActivePersonalAccessTokenNamed reports whether the user has an active
-- token at now with the name.
SELECT EXISTS (
    SELECT 1
    FROM personal_access_tokens
    WHERE user_id = @user_id AND name = @name AND revoked_at IS NULL AND expires_at > @now
);

-- name: GetPersonalAccessTokenByHash :one
-- GetPersonalAccessTokenByHash returns the token whose hash it is, with its
-- user's email address and status, and whether the user has MFA on: what
-- the authenticator checks.
SELECT personal_access_tokens.*, users.email AS user_email, users.status AS user_status,
       CAST(EXISTS (SELECT 1 FROM user_mfa
                    WHERE user_mfa.user_id = personal_access_tokens.user_id
                      AND user_mfa.confirmed_at IS NOT NULL) AS INTEGER) AS user_mfa
FROM personal_access_tokens
JOIN users ON users.id = personal_access_tokens.user_id
WHERE personal_access_tokens.token_hash = @token_hash;

-- name: GetPersonalAccessTokenState :one
-- GetPersonalAccessTokenState returns what the guard of a stream that the
-- token with the ID opened checks: its expiry and revocation, and its
-- user's status.
SELECT personal_access_tokens.expires_at, personal_access_tokens.revoked_at, users.status AS user_status
FROM personal_access_tokens
JOIN users ON users.id = personal_access_tokens.user_id
WHERE personal_access_tokens.id = @id;

-- name: GetUserPersonalAccessToken :one
-- GetUserPersonalAccessToken returns the user's token with the ID, unless
-- it was deleted.
SELECT *
FROM personal_access_tokens
WHERE id = @id AND user_id = @user_id;

-- name: ListUserPersonalAccessTokens :many
-- ListUserPersonalAccessTokens returns up to row_limit of the user's tokens,
-- in the order of their IDs, from the one after after_id: the active ones,
-- and those that were revoked or expired since ended_after, which the
-- cleanup deletes after 30 days.
SELECT *
FROM personal_access_tokens
WHERE user_id = @user_id
  AND id > @after_id
  AND (revoked_at IS NULL OR revoked_at > @ended_after)
  AND expires_at > @ended_after
ORDER BY id
LIMIT @row_limit;

-- name: TouchPersonalAccessToken :execrows
-- TouchPersonalAccessToken sets when a request last used the token with the
-- ID, and from which IP address, unless that's after stale_at already: of
-- the concurrent requests that find it stale, only the first writes it.
UPDATE personal_access_tokens
SET last_used_at = @last_used_at,
    last_used_ip = @last_used_ip
WHERE id = @id AND (last_used_at IS NULL OR last_used_at <= @stale_at);

-- name: RevokePersonalAccessToken :execrows
-- RevokePersonalAccessToken revokes the user's token with the ID at now, for
-- the reason, by the user revoked_by, unless it's revoked already or
-- expired at now.
UPDATE personal_access_tokens
SET revoked_at = CAST(@now AS INTEGER),
    revoked_reason = CAST(@reason AS TEXT),
    revoked_by = sqlc.narg('revoked_by')
WHERE id = @id AND user_id = @user_id AND revoked_at IS NULL AND expires_at > @now;

-- name: RevokeUserPersonalAccessTokens :many
-- RevokeUserPersonalAccessTokens revokes every active token of the user at
-- now, as RevokePersonalAccessToken does, and returns the IDs of those that
-- it revoked.
UPDATE personal_access_tokens
SET revoked_at = CAST(@now AS INTEGER),
    revoked_reason = CAST(@reason AS TEXT),
    revoked_by = sqlc.narg('revoked_by')
WHERE user_id = @user_id AND revoked_at IS NULL AND expires_at > @now
RETURNING id;

-- name: ListPersonalAccessTokensToNotify :many
-- ListPersonalAccessTokensToNotify returns up to row_limit of the active
-- tokens whose users are active, and which expire before notify_before,
-- whose users weren't told yet, with their users' email addresses: in the
-- order of their expiries. A token created with less than notice_ms to
-- live, the length of the window, gets no notice: its user chose so short
-- a life.
SELECT personal_access_tokens.*, users.email AS user_email
FROM personal_access_tokens
JOIN users ON users.id = personal_access_tokens.user_id
WHERE personal_access_tokens.revoked_at IS NULL
  AND personal_access_tokens.expiry_notified_at IS NULL
  AND personal_access_tokens.expires_at > @now
  AND personal_access_tokens.expires_at <= @notify_before
  AND personal_access_tokens.created_at <= personal_access_tokens.expires_at - @notice_ms
  AND users.status = 'active'
ORDER BY personal_access_tokens.expires_at, personal_access_tokens.id
LIMIT @row_limit;

-- name: MarkPersonalAccessTokenNotified :execrows
-- MarkPersonalAccessTokenNotified records that the token's user was told of
-- its expiry at now, unless they were already.
UPDATE personal_access_tokens
SET expiry_notified_at = @now
WHERE id = @id AND expiry_notified_at IS NULL;

-- name: DeleteEndedPersonalAccessTokens :execrows
-- DeleteEndedPersonalAccessTokens deletes up to row_limit of the tokens that
-- ended before ended_before: those revoked or expired before then.
DELETE FROM personal_access_tokens
WHERE id IN (
    SELECT old.id
    FROM personal_access_tokens AS old
    WHERE old.expires_at < @ended_before
       OR old.revoked_at < @ended_before
    LIMIT @row_limit
);

-- name: ListProjectIDs :many
-- ListProjectIDs returns the IDs of every project, sorted: the projects in
-- which an admin's personal access token may act (LATER-01), since an
-- admin sees every project.
SELECT id
FROM projects
ORDER BY id;
