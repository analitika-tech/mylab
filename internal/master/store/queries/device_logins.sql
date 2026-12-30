-- name: CreateDeviceLogin :exec
-- CreateDeviceLogin stores a new device login, which is pending.
INSERT INTO device_logins (id, device_code_hash, user_code, client_name, ip, user_agent, created_at, expires_at)
VALUES (@id, @device_code_hash, @user_code, @client_name, @ip, @user_agent, @created_at, @expires_at);

-- name: PendingUserCodeExists :one
-- PendingUserCodeExists returns whether a pending login, expired or not, has
-- the user code.
SELECT EXISTS (SELECT 1 FROM device_logins WHERE user_code = @user_code AND status = 'pending');

-- name: GetPendingDeviceLogin :one
-- GetPendingDeviceLogin returns the pending login with the user code, if it
-- expires after now.
SELECT *
FROM device_logins
WHERE user_code = @user_code AND status = 'pending' AND expires_at > @now;

-- name: DecideDeviceLogin :one
-- DecideDeviceLogin gives the pending login with the user code the status,
-- approved or denied, as the user decided_by decided at now, with a session
-- that passed MFA or not, and that leaves MFA to a provider or not, and
-- returns it, if it expires after now.
-- Otherwise it changes nothing, and returns no row: so the first decision
-- stands.
UPDATE device_logins
SET status = @status,
    decided_at = CAST(@now AS INTEGER),
    decided_by = CAST(@decided_by AS TEXT),
    decided_with_mfa = @decided_with_mfa,
    decided_provider_id = @decided_provider_id
WHERE user_code = @user_code AND status = 'pending' AND expires_at > @now
RETURNING *;

-- name: ClaimDeviceLogin :one
-- ClaimDeviceLogin marks the approved login whose device code has the hash
-- as redeemed, and returns it, if it expires after now. Otherwise it changes
-- nothing, and returns no row.
UPDATE device_logins
SET status = 'redeemed'
WHERE device_code_hash = @device_code_hash AND status = 'approved' AND expires_at > @now
RETURNING *;

-- name: GetDeviceLoginByHash :one
-- GetDeviceLoginByHash returns the login whose device code has the hash.
SELECT *
FROM device_logins
WHERE device_code_hash = @device_code_hash;

-- name: RevokeApprovedDeviceLogins :execrows
-- RevokeApprovedDeviceLogins ends the logins that the user approved, and
-- that aren't redeemed yet.
UPDATE device_logins
SET status = 'revoked'
WHERE decided_by = CAST(@user_id AS TEXT) AND status = 'approved';

-- name: RevokeProviderDeviceLogins :execrows
-- RevokeProviderDeviceLogins ends the logins that sessions of the provider's
-- approved, those of the user with the ID, or everyone's when it's '', and
-- that aren't redeemed yet.
UPDATE device_logins
SET status = 'revoked'
WHERE decided_provider_id = CAST(@provider_id AS TEXT) AND status = 'approved'
  AND (CAST(@user_id AS TEXT) = '' OR decided_by = CAST(@user_id AS TEXT));

-- name: DeleteOldDeviceLogins :execrows
-- DeleteOldDeviceLogins deletes up to row_limit of the logins created before
-- created_before.
DELETE FROM device_logins
WHERE id IN (
    SELECT old.id
    FROM device_logins AS old
    WHERE old.created_at < @created_before
    LIMIT @row_limit
);
