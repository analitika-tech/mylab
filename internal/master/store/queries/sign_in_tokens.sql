-- name: SupersedeSignInTokens :execrows
-- SupersedeSignInTokens marks the user's tokens that are neither used nor
-- superseded as superseded at now.
UPDATE sign_in_tokens
SET superseded_at = CAST(@now AS INTEGER)
WHERE user_id = @user_id AND used_at IS NULL AND superseded_at IS NULL;

-- name: DeleteUnusedSignInTokens :execrows
-- DeleteUnusedSignInTokens deletes the user's tokens that aren't used,
-- superseded or not, so that none of them can be redeemed.
DELETE FROM sign_in_tokens
WHERE user_id = @user_id AND used_at IS NULL;

-- name: CreateSignInToken :exec
-- CreateSignInToken stores a new sign-in token.
INSERT INTO sign_in_tokens (id, user_id, token_hash, created_at, expires_at, ip)
VALUES (@id, @user_id, @token_hash, @created_at, @expires_at, @ip);

-- name: ClaimSignInToken :one
-- ClaimSignInToken marks the token with the hash as used at now, and returns
-- it, if it's neither used nor superseded and expires after now. Otherwise
-- it changes nothing, and returns no row.
UPDATE sign_in_tokens
SET used_at = CAST(@now AS INTEGER)
WHERE token_hash = @token_hash AND used_at IS NULL AND superseded_at IS NULL AND expires_at > @now
RETURNING *;

-- name: GetSignInTokenByHash :one
-- GetSignInTokenByHash returns the token with the hash.
SELECT *
FROM sign_in_tokens
WHERE token_hash = @token_hash;

-- name: DeleteOldSignInTokens :execrows
-- DeleteOldSignInTokens deletes up to row_limit of the tokens created before
-- created_before.
DELETE FROM sign_in_tokens
WHERE id IN (
    SELECT old.id
    FROM sign_in_tokens AS old
    WHERE old.created_at < @created_before
    LIMIT @row_limit
);
