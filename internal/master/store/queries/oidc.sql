-- name: ListOIDCProviders :many
-- ListOIDCProviders returns up to row_limit of the providers, in the order
-- of their IDs, from the one after after_id.
SELECT *
FROM oidc_providers
WHERE id > @after_id
ORDER BY id
LIMIT @row_limit;

-- name: ListEnabledOIDCProviders :many
-- ListEnabledOIDCProviders returns the ID and the name of each enabled
-- provider, by name: what the sign-in page shows.
SELECT id, name
FROM oidc_providers
WHERE enabled = 1
ORDER BY name;

-- name: ListOIDCProvidersEnforcing :many
-- ListOIDCProvidersEnforcing returns the IDs and the names of the enabled
-- providers that enforce single sign-on for the email domain, a lowercase
-- one, by name.
SELECT oidc_providers.id, oidc_providers.name
FROM oidc_providers
WHERE oidc_providers.enabled = 1
  AND EXISTS (SELECT 1 FROM json_each(oidc_providers.enforced_domains) AS d WHERE d.value = CAST(@domain AS TEXT))
ORDER BY oidc_providers.name;

-- name: GetOIDCProvider :one
-- GetOIDCProvider returns the provider with the ID.
SELECT *
FROM oidc_providers
WHERE id = @id;

-- name: CountOIDCProviders :one
-- CountOIDCProviders returns the number of providers.
SELECT count(*) FROM oidc_providers;

-- name: CreateOIDCProvider :one
-- CreateOIDCProvider stores a new provider, and returns it.
INSERT INTO oidc_providers (id, name, issuer, client_id, client_secret, scopes, enforced_domains, enabled, created_at,
                            created_by, updated_at, updated_by)
VALUES (@id, @name, @issuer, @client_id, @client_secret, @scopes, @enforced_domains, @enabled, @created_at,
        @created_by, @updated_at, @updated_by)
RETURNING *;

-- name: UpdateOIDCProvider :one
-- UpdateOIDCProvider sets every field of the provider with the ID, and
-- returns it.
UPDATE oidc_providers
SET name = @name,
    issuer = @issuer,
    client_id = @client_id,
    client_secret = @client_secret,
    scopes = @scopes,
    enforced_domains = @enforced_domains,
    enabled = @enabled,
    updated_at = @updated_at,
    updated_by = @updated_by
WHERE id = @id
RETURNING *;

-- name: DeleteOIDCProvider :one
-- DeleteOIDCProvider deletes the provider with the ID, with its links and
-- attempts, and returns it.
DELETE FROM oidc_providers
WHERE id = @id
RETURNING *;

-- name: CreateOIDCAttempt :exec
-- CreateOIDCAttempt stores a new sign-in attempt.
INSERT INTO oidc_attempts (id, provider_id, state_hash, attempt_hash, nonce_hash, verifier, created_at, expires_at)
VALUES (@id, @provider_id, @state_hash, @attempt_hash, @nonce_hash, @verifier, @created_at, @expires_at);

-- name: ClaimOIDCAttempt :one
-- ClaimOIDCAttempt marks the attempt whose state has the hash as used at
-- now, and returns it, if it isn't used and expires after now. Otherwise it
-- changes nothing, and returns no row.
UPDATE oidc_attempts
SET used_at = CAST(@now AS INTEGER)
WHERE state_hash = @state_hash AND used_at IS NULL AND expires_at > @now
RETURNING *;

-- name: GetOIDCAttemptByState :one
-- GetOIDCAttemptByState returns the attempt whose state has the hash.
SELECT *
FROM oidc_attempts
WHERE state_hash = @state_hash;

-- name: DeleteOIDCAttemptsOf :exec
-- DeleteOIDCAttemptsOf deletes the provider's attempts, once what they
-- started with no longer holds.
DELETE FROM oidc_attempts
WHERE provider_id = @provider_id;

-- name: DeleteOldOIDCAttempts :execrows
-- DeleteOldOIDCAttempts deletes up to row_limit of the attempts created
-- before created_before.
DELETE FROM oidc_attempts
WHERE id IN (
    SELECT old.id
    FROM oidc_attempts AS old
    WHERE old.created_at < @created_before
    LIMIT @row_limit
);

-- name: GetOIDCLinkBySubject :one
-- GetOIDCLinkBySubject returns the link of the subject at the provider.
SELECT *
FROM oidc_links
WHERE provider_id = @provider_id AND subject = @subject;

-- name: CreateOIDCLink :one
-- CreateOIDCLink stores a new link, and returns it.
INSERT INTO oidc_links (id, provider_id, user_id, subject, email, created_at, last_sign_in_at)
VALUES (@id, @provider_id, @user_id, @subject, @email, @created_at, @last_sign_in_at)
RETURNING *;

-- name: TouchOIDCLink :exec
-- TouchOIDCLink records that the link's identity signed in at now.
UPDATE oidc_links
SET last_sign_in_at = @now
WHERE id = @id;

-- name: ListUserOIDCLinks :many
-- ListUserOIDCLinks returns up to row_limit of the user's links, in the
-- order of their IDs, from the one after after_id, each with its provider's
-- name.
SELECT sqlc.embed(oidc_links), oidc_providers.name AS provider_name
FROM oidc_links
JOIN oidc_providers ON oidc_providers.id = oidc_links.provider_id
WHERE oidc_links.user_id = @user_id AND oidc_links.id > @after_id
ORDER BY oidc_links.id
LIMIT @row_limit;

-- name: DeleteUserOIDCLink :one
-- DeleteUserOIDCLink deletes the user's link with the ID, and returns it.
DELETE FROM oidc_links
WHERE id = @id AND user_id = @user_id
RETURNING *;

-- name: DeleteUserOIDCLinks :exec
-- DeleteUserOIDCLinks deletes the user's links.
DELETE FROM oidc_links
WHERE user_id = @user_id;

-- name: DeleteOIDCLinksOf :many
-- DeleteOIDCLinksOf deletes the links of the provider's identities, whose
-- subjects mean nothing at another issuer, and returns them.
DELETE FROM oidc_links
WHERE provider_id = @provider_id
RETURNING *;
