-- name: GetUserMFA :one
-- GetUserMFA returns the user's authenticator and lockout, if they ever
-- started an enrollment.
SELECT * FROM user_mfa WHERE user_id = @user_id;

-- name: UserHasMFA :one
-- UserHasMFA reports whether the user has a confirmed authenticator.
SELECT CAST(EXISTS (SELECT 1 FROM user_mfa WHERE user_id = @user_id AND confirmed_at IS NOT NULL) AS INTEGER);

-- name: StartMFAEnrollment :execrows
-- StartMFAEnrollment keeps the sealed secret of a new enrollment of the
-- user's, which replaces one that they started before, if MFA is off. It
-- changes nothing, and returns 0, when MFA is on.
INSERT INTO user_mfa (user_id, pending_seed, pending_expires_at)
VALUES (@user_id, @pending_seed, @pending_expires_at)
ON CONFLICT (user_id) DO UPDATE SET pending_seed = excluded.pending_seed,
                                    pending_expires_at = excluded.pending_expires_at
WHERE user_mfa.confirmed_at IS NULL;

-- name: ConfirmMFA :execrows
-- ConfirmMFA turns the user's MFA on with the sealed secret, whose code of
-- the step confirmed it, if their enrollment is still pending at now. It
-- clears the enrollment and the lockout.
UPDATE user_mfa
SET seed = @seed,
    confirmed_at = @now,
    last_step = @step,
    pending_seed = NULL,
    pending_expires_at = NULL,
    failed_codes = 0,
    failed_since = NULL,
    locked_until = NULL
WHERE user_id = @user_id AND confirmed_at IS NULL AND pending_expires_at > @now;

-- name: AcceptMFAStep :execrows
-- AcceptMFAStep records that the code of the step was accepted, if no code
-- of that step or a later one was: so a code works once, however many
-- requests race.
UPDATE user_mfa SET last_step = @step
WHERE user_id = @user_id AND confirmed_at IS NOT NULL AND last_step < @step;

-- name: SetMFALockout :exec
-- SetMFALockout sets the user's count of wrong codes and lockout.
UPDATE user_mfa
SET failed_codes = @failed_codes, failed_since = @failed_since, locked_until = @locked_until
WHERE user_id = @user_id;

-- name: DeleteUserMFA :execrows
-- DeleteUserMFA turns the user's MFA off: it deletes their authenticator,
-- a pending enrollment and their lockout.
DELETE FROM user_mfa WHERE user_id = @user_id;

-- name: DeleteMFARecoveryCodes :exec
-- DeleteMFARecoveryCodes deletes all of the user's recovery codes.
DELETE FROM mfa_recovery_codes WHERE user_id = @user_id;

-- name: CreateMFARecoveryCode :exec
-- CreateMFARecoveryCode stores a recovery code of the user's by its hash.
INSERT INTO mfa_recovery_codes (id, user_id, code_hash, created_at)
VALUES (@id, @user_id, @code_hash, @created_at);

-- name: UseMFARecoveryCode :one
-- UseMFARecoveryCode marks the user's unused recovery code with the hash as
-- used at now, and returns its ID: so a code works once, however many
-- requests race. It returns no row when there's no such code.
UPDATE mfa_recovery_codes SET used_at = @now
WHERE id = (SELECT c.id FROM mfa_recovery_codes c
            WHERE c.user_id = @user_id AND c.code_hash = @code_hash AND c.used_at IS NULL
            LIMIT 1)
RETURNING id;

-- name: CountUnusedMFARecoveryCodes :one
-- CountUnusedMFARecoveryCodes counts the user's recovery codes that are
-- left.
SELECT COUNT(*) FROM mfa_recovery_codes WHERE user_id = @user_id AND used_at IS NULL;

-- name: CreateMFAChallenge :exec
-- CreateMFAChallenge stores the second step of a sign-in of the user's.
INSERT INTO mfa_challenges (id, user_id, token_hash, method, created_at, expires_at)
VALUES (@id, @user_id, @token_hash, @method, @created_at, @expires_at);

-- name: GetMFAChallengeByHash :one
-- GetMFAChallengeByHash returns the challenge whose token has the hash.
SELECT * FROM mfa_challenges WHERE token_hash = @token_hash;

-- name: FailMFAChallenge :one
-- FailMFAChallenge counts a wrong code of the challenge, and returns how
-- many it has had.
UPDATE mfa_challenges SET failures = failures + 1 WHERE id = @id RETURNING failures;

-- name: UseMFAChallenge :execrows
-- UseMFAChallenge uses the challenge up, if it's unused, has had fewer
-- than max_failures wrong codes, and expires after now: so a challenge
-- signs in once, however many requests race.
UPDATE mfa_challenges SET used_at = @now
WHERE id = @id AND used_at IS NULL AND failures < @max_failures AND expires_at > @now;

-- name: DeleteUserMFAChallenges :exec
-- DeleteUserMFAChallenges deletes the user's challenges, as their MFA is
-- turned off or reset.
DELETE FROM mfa_challenges WHERE user_id = @user_id;

-- name: DeleteOldMFAChallenges :execrows
-- DeleteOldMFAChallenges deletes up to row_limit challenges created before
-- created_before.
DELETE FROM mfa_challenges
WHERE id IN (SELECT c.id FROM mfa_challenges c WHERE c.created_at < @created_before LIMIT @row_limit);
