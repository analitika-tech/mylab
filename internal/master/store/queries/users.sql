-- name: CreateUser :one
-- CreateUser stores a new user, and returns it.
INSERT INTO users (id, email, display_name, status, password_hash, password_changed_at, created_at, created_by)
VALUES (@id, @email, @display_name, @status, @password_hash, @password_changed_at, @created_at, @created_by)
RETURNING *;

-- name: GetUser :one
-- GetUser returns the user with the ID, removed or not.
SELECT *
FROM users
WHERE id = @id;

-- name: GetUserByEmail :one
-- GetUserByEmail returns the user who has the email address, a normalized
-- one, and isn't removed.
SELECT *
FROM users
WHERE email = @email AND status <> 'removed';

-- name: ListUsersWithPlatformRoles :many
-- ListUsersWithPlatformRoles returns up to row_limit users, removed or not,
-- in the order of their IDs, from the one after after_id. Each filter that
-- isn't NULL selects the users that match it: the status, and a prefix of
-- the email address, a lowercased one. Each user comes with the platform
-- roles that they hold, as a JSON array of {"id", "name"} objects, read in
-- the same statement, so that they're consistent, and whether they have
-- MFA on (LATER-05). The password hash isn't read: only when the password
-- changed.
SELECT u.id,
       u.email,
       u.display_name,
       u.status,
       u.password_changed_at,
       u.last_sign_in_at,
       u.created_at,
       CAST(EXISTS (SELECT 1 FROM user_mfa m WHERE m.user_id = u.id AND m.confirmed_at IS NOT NULL) AS INTEGER) AS mfa_enabled,
       CAST((SELECT json_group_array(json_object('id', r.id, 'name', r.name))
             FROM platform_role_bindings b
             JOIN roles r ON r.id = b.role_id
             WHERE b.user_id = u.id) AS TEXT) AS platform_roles
FROM users u
WHERE u.id > @after_id
  AND (sqlc.narg('status') IS NULL OR u.status = sqlc.narg('status'))
  AND (sqlc.narg('email_prefix') IS NULL
       OR substr(u.email, 1, length(sqlc.narg('email_prefix'))) = sqlc.narg('email_prefix'))
ORDER BY u.id
LIMIT @row_limit;

-- name: GetUserWithRoles :one
-- GetUserWithRoles returns the user with the ID, removed or not, as
-- ListUsersWithPlatformRoles does, with the projects in which they hold a
-- role too: a JSON array of {"project_id", "project_name", "roles"}
-- objects, whose roles are arrays of {"id", "name"} objects. Everything is
-- read in the same statement, so that it's consistent.
-- unscoped: a user's roles span every project in which they hold one.
SELECT u.id,
       u.email,
       u.display_name,
       u.status,
       u.password_changed_at,
       u.last_sign_in_at,
       u.created_at,
       CAST(EXISTS (SELECT 1 FROM user_mfa m WHERE m.user_id = u.id AND m.confirmed_at IS NOT NULL) AS INTEGER) AS mfa_enabled,
       CAST((SELECT json_group_array(json_object('id', r.id, 'name', r.name))
             FROM platform_role_bindings b
             JOIN roles r ON r.id = b.role_id
             WHERE b.user_id = u.id) AS TEXT) AS platform_roles,
       CAST((SELECT json_group_array(json_object(
                        'project_id', p.id,
                        'project_name', p.name,
                        'roles', json((SELECT json_group_array(json_object('id', pr.id, 'name', pr.name))
                                       FROM project_role_bindings pb
                                       JOIN roles pr ON pr.id = pb.role_id
                                       WHERE pb.project_id = p.id AND pb.user_id = u.id))))
             FROM projects p
             WHERE p.id IN (SELECT m.project_id FROM project_role_bindings m WHERE m.user_id = u.id)) AS TEXT) AS projects
FROM users u
WHERE u.id = @id;

-- name: SetUserStatus :one
-- SetUserStatus sets the status of the user with the ID, unless they're
-- removed, and returns the user. removed_at is set when the status is
-- removed, and NULL otherwise.
UPDATE users
SET status = @status,
    removed_at = @removed_at
WHERE id = @id AND status <> 'removed'
RETURNING *;

-- name: SetUserPassword :execrows
-- SetUserPassword sets the password hash of the user with the ID, unless
-- they're removed, and when it changed.
UPDATE users
SET password_hash = @password_hash,
    password_changed_at = @password_changed_at
WHERE id = @id AND status <> 'removed';

-- name: ReplaceUserPasswordHash :execrows
-- ReplaceUserPasswordHash replaces the password hash of the user with the
-- ID by a new hash of the same password, if it's still old_hash. When the
-- password changed stays as it is.
UPDATE users
SET password_hash = @new_hash
WHERE id = @id AND password_hash = @old_hash;

-- name: SetUserDisplayName :one
-- SetUserDisplayName sets the display name of the user with the ID, unless
-- they're removed, and returns the user.
UPDATE users
SET display_name = @display_name
WHERE id = @id AND status <> 'removed'
RETURNING *;

-- name: SetUserLockout :execrows
-- SetUserLockout sets the state of the password sign-in lockout of the user
-- with the ID.
UPDATE users
SET failed_sign_ins = @failed_sign_ins,
    failed_sign_ins_since = @failed_sign_ins_since,
    locked_until = @locked_until
WHERE id = @id;

-- name: SetUserLastSignIn :one
-- SetUserLastSignIn records when the user with the ID last signed in,
-- unless they're removed, and returns the user.
UPDATE users
SET last_sign_in_at = @last_sign_in_at
WHERE id = @id AND status <> 'removed'
RETURNING *;
