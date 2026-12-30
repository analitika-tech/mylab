-- name: CreateSession :one
-- CreateSession stores a new session, and returns it.
INSERT INTO sessions (id, user_id, token_hash, method, client_name, created_at, last_seen_at, expires_at, ip, user_agent,
                      mfa_verified_at, provider_id, provider_name, approved_provider_id)
VALUES (@id, @user_id, @token_hash, @method, @client_name, @created_at, @last_seen_at, @expires_at, @ip, @user_agent,
        @mfa_verified_at, @provider_id, @provider_name, @approved_provider_id)
RETURNING *;

-- name: GetSessionByTokenHash :one
-- GetSessionByTokenHash returns the session whose token has the hash, with
-- its user's email address and status, whether the user has MFA on, and
-- what says whether a provider did MFA: what the authenticator checks.
SELECT sessions.id, sessions.user_id, sessions.last_seen_at, sessions.expires_at, sessions.revoked_at,
       sessions.method, sessions.approved_provider_id,
       users.email AS user_email, users.status AS user_status,
       CAST(EXISTS (SELECT 1 FROM user_mfa
                    WHERE user_mfa.user_id = sessions.user_id AND user_mfa.confirmed_at IS NOT NULL) AS INTEGER) AS user_mfa
FROM sessions
JOIN users ON users.id = sessions.user_id
WHERE sessions.token_hash = @token_hash;

-- name: GetSessionByID :one
-- GetSessionByID returns the session with the ID, with its user's status:
-- what the guard of a stream that the session opened checks, and whether
-- the session passed MFA, and the provider that it leaves MFA to, which a
-- device login that it approves inherits.
SELECT sessions.id, sessions.last_seen_at, sessions.expires_at, sessions.revoked_at, sessions.mfa_verified_at,
       sessions.provider_id, sessions.approved_provider_id,
       users.status AS user_status
FROM sessions
JOIN users ON users.id = sessions.user_id
WHERE sessions.id = @id;

-- name: TouchSession :execrows
-- TouchSession sets when a request last used the session with the ID,
-- unless that's after stale_at already: of the concurrent requests that
-- find it stale, only the first writes it.
UPDATE sessions
SET last_seen_at = @last_seen_at
WHERE id = @id AND last_seen_at <= @stale_at;

-- name: ListLiveUserSessions :many
-- ListLiveUserSessions returns up to row_limit of the user's live sessions,
-- in the order of their IDs, from the one after after_id: those that aren't
-- revoked, expire after now, and were last seen after seen_after, which is
-- now less the idle timeout.
SELECT *
FROM sessions
WHERE user_id = @user_id
  AND id > @after_id
  AND revoked_at IS NULL
  AND expires_at > @now
  AND last_seen_at > @seen_after
ORDER BY id
LIMIT @row_limit;

-- name: RevokeSession :execrows
-- RevokeSession revokes the user's session with the ID at now, for the
-- reason, unless it's revoked already or expired at now. A session that
-- only idled out is revoked, so that a longer idle timeout can't revive it.
UPDATE sessions
SET revoked_at = CAST(@now AS INTEGER),
    revoked_reason = CAST(@reason AS TEXT)
WHERE id = @id AND user_id = @user_id AND revoked_at IS NULL AND expires_at > @now;

-- name: RevokeUserSessions :many
-- RevokeUserSessions revokes the user's sessions at now, for the reason, as
-- RevokeSession does, except the one with the ID except_id, and returns the
-- IDs of those it revoked.
UPDATE sessions
SET revoked_at = CAST(@now AS INTEGER),
    revoked_reason = CAST(@reason AS TEXT)
WHERE user_id = @user_id AND id <> @except_id AND revoked_at IS NULL AND expires_at > @now
RETURNING id;

-- name: RevokeProviderSessions :many
-- RevokeProviderSessions revokes the sessions that sign-ins through the
-- OpenID Connect provider with the ID started, those of the user with the ID,
-- or everyone's when it's '', at now, for the reason, as RevokeSession does,
-- and returns those it revoked.
UPDATE sessions
SET revoked_at = CAST(@now AS INTEGER),
    revoked_reason = CAST(@reason AS TEXT)
WHERE provider_id = CAST(@provider_id AS TEXT)
  AND (CAST(@user_id AS TEXT) = '' OR user_id = CAST(@user_id AS TEXT))
  AND revoked_at IS NULL AND expires_at > @now
RETURNING id, user_id;

-- name: DeleteEndedSessions :execrows
-- DeleteEndedSessions deletes up to row_limit of the sessions that ended
-- before ended_before: those revoked or expired before then, and those last
-- seen before idle_before, which is ended_before less the idle timeout.
DELETE FROM sessions
WHERE id IN (
    SELECT old.id
    FROM sessions AS old
    WHERE old.expires_at < @ended_before
       OR old.revoked_at < @ended_before
       OR old.last_seen_at < @idle_before
    LIMIT @row_limit
);

-- name: MarkSessionMFAVerified :exec
-- MarkSessionMFAVerified records that the session with the ID passed MFA
-- at now: the session in which its user turned MFA on (LATER-05).
UPDATE sessions SET mfa_verified_at = @now WHERE id = @id;
