// Package users stores the master's users (DESIGN §6.3, §8): their email
// addresses, display names and statuses, the bootstrap admin's password
// hash, the state of the password sign-in lockout, which package auth
// keeps, and when they last signed in.
//
// A user is active, disabled or removed. Users are never deleted: removing
// one sets the status, so that the history that names them stays valid. An
// email address belongs to at most one user who isn't removed, so a removed
// user's address can be invited again as a new user.
//
// Every email address is normalized (NormalizeEmail) before it's stored or
// looked up, and every display name (NormalizeDisplayName) before it's
// stored.
//
// The Service has no HTTP API of its own, and checks no permissions: the
// services that use it do. Each operation runs with the queries it's given,
// a write transaction's or the read pool's, so it's part of the caller's
// transaction.
package users

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/analitika-tech/mylab/internal/master/apperr"
	"github.com/analitika-tech/mylab/internal/master/ids"
	"github.com/analitika-tech/mylab/internal/master/store"
	"github.com/analitika-tech/mylab/internal/master/store/queries"
	"github.com/analitika-tech/mylab/internal/platform/secret"
)

// Status is a user's status.
type Status string

// The statuses.
const (
	// Active users can sign in.
	Active Status = "active"
	// Disabled users can't sign in until they're enabled again.
	Disabled Status = "disabled"
	// Removed users are gone for good. They're kept for the history that
	// names them, and their email address is free for a new user.
	Removed Status = "removed"
)

// Valid reports whether s is one of the statuses.
func (s Status) Valid() bool {
	return s == Active || s == Disabled || s == Removed
}

// The errors of the Service, besides validation errors.
var (
	// ErrNotFound is a user who doesn't exist.
	ErrNotFound = apperr.New(apperr.NotFound, "user_not_found", "the user doesn't exist")
	// ErrEmailTaken is an email address that a user who isn't removed has.
	ErrEmailTaken = apperr.New(apperr.Conflict, "email_taken", "a user with this email address already exists").
			WithDetails(apperr.Detail{Location: "body.email", Message: "is taken"})
	// ErrRemoved is a change to a removed user, which can't change.
	ErrRemoved = apperr.New(apperr.Conflict, "user_removed", "the user was removed")
)

// userErrors translates the errors of the users queries.
var userErrors = store.ErrorMap{
	NotFound: ErrNotFound,
	Unique: map[string]*apperr.Error{
		"users.email": ErrEmailTaken,
	},
}

// User is a user of the master.
type User struct {
	ID string
	// Email is the normalized email address.
	Email       string
	DisplayName string
	Status      Status
	// PasswordHash is the PHC string of the password's hash
	// (internal/master/password), or the zero Value when the user has no
	// password, as every invited user.
	PasswordHash secret.Value
	// PasswordChangedAt is when the password was last set, the zero time
	// without a password.
	PasswordChangedAt time.Time
	// FailedSignIns is how many password sign-ins failed since
	// FailedSignInsSince, the zero time when none did.
	FailedSignIns      int
	FailedSignInsSince time.Time
	// LockedUntil is when the lockout of password sign-in ends, the zero
	// time when there's none.
	LockedUntil time.Time
	// LastSignInAt is when the user last signed in, the zero time before
	// that.
	LastSignInAt time.Time
	CreatedAt    time.Time
	// CreatedBy is the ID of the user who created this one, such as the
	// inviter, or "" for the bootstrap admin.
	CreatedBy string
	// RemovedAt is when the user was removed, the zero time unless the
	// status is Removed.
	RemovedAt time.Time
}

// HasPassword reports whether the user has a password.
func (u User) HasPassword() bool {
	return !u.PasswordChangedAt.IsZero()
}

// NewUser is a user to create.
type NewUser struct {
	// Email and DisplayName are normalized before they're stored.
	Email       string
	DisplayName string
	// PasswordHash is a hash from password.Hasher, or the zero Value for a
	// user without a password.
	PasswordHash secret.Value
	// CreatedBy is the ID of the user who creates this one, such as the
	// inviter, or "" for the bootstrap admin.
	CreatedBy string
}

// Service stores users.
type Service struct {
	now func() time.Time
}

// NewService returns a Service.
func NewService() *Service {
	return &Service{now: time.Now}
}

// Create creates an active user, and returns them.
//
// The email address and the display name must be valid: otherwise the error
// is an apperr.Validation error about body.email or body.display_name. When
// a user who isn't removed has the email address, the error is
// ErrEmailTaken.
func (s *Service) Create(ctx context.Context, q *queries.Queries, nu NewUser) (User, error) {
	email, err := NormalizeEmail(nu.Email)
	if err != nil {
		return User{}, err
	}
	name, err := NormalizeDisplayName(nu.DisplayName)
	if err != nil {
		return User{}, err
	}
	params := queries.CreateUserParams{
		ID:          ids.New(),
		Email:       email,
		DisplayName: name,
		Status:      string(Active),
		CreatedAt:   store.TimeToDB(s.now()),
	}
	if hash := nu.PasswordHash.Reveal(); len(hash) > 0 {
		params.PasswordHash = new(string(hash))
		params.PasswordChangedAt = new(params.CreatedAt)
	}
	if nu.CreatedBy != "" {
		// A reference to a missing row would fail as in_use (DESIGN §8).
		if _, err := q.GetUser(ctx, nu.CreatedBy); errors.Is(err, sql.ErrNoRows) {
			return User{}, fmt.Errorf("users: the creator %s doesn't exist", nu.CreatedBy)
		} else if err != nil {
			return User{}, err
		}
		params.CreatedBy = &nu.CreatedBy
	}
	row, err := q.CreateUser(ctx, params)
	if err != nil {
		return User{}, userErrors.Translate(err)
	}
	return fromRow(row), nil
}

// Get returns the user with the ID, removed or not, or ErrNotFound.
func (s *Service) Get(ctx context.Context, q *queries.Queries, id string) (User, error) {
	row, err := q.GetUser(ctx, id)
	if err != nil {
		return User{}, userErrors.Translate(err)
	}
	return fromRow(row), nil
}

// GetByEmail returns the user who has the email address, once it's
// normalized, and isn't removed, or ErrNotFound. No user has an address
// that isn't valid.
func (s *Service) GetByEmail(ctx context.Context, q *queries.Queries, email string) (User, error) {
	email, err := NormalizeEmail(email)
	if err != nil {
		return User{}, ErrNotFound
	}
	row, err := q.GetUserByEmail(ctx, email)
	if err != nil {
		return User{}, userErrors.Translate(err)
	}
	return fromRow(row), nil
}

// SetStatus sets the status of the user with the ID, and returns the user.
// Removing a user records when. A removed user can't change: the error is
// ErrRemoved. A user who doesn't exist is ErrNotFound.
func (s *Service) SetStatus(ctx context.Context, q *queries.Queries, id string, status Status) (User, error) {
	if !status.Valid() {
		return User{}, fmt.Errorf("users: unknown status %q", status)
	}
	params := queries.SetUserStatusParams{ID: id, Status: string(status)}
	if status == Removed {
		params.RemovedAt = new(store.TimeToDB(s.now()))
	}
	row, err := q.SetUserStatus(ctx, params)
	if errors.Is(err, sql.ErrNoRows) {
		return User{}, unchanged(ctx, q, id)
	}
	if err != nil {
		return User{}, err
	}
	return fromRow(row), nil
}

// SetPassword sets the password hash of the user with the ID, a hash from
// password.Hasher, and when it changed. A removed user can't change: the
// error is ErrRemoved. A user who doesn't exist is ErrNotFound.
func (s *Service) SetPassword(ctx context.Context, q *queries.Queries, id string, hash secret.Value) error {
	h := hash.Reveal()
	if len(h) == 0 {
		return errors.New("users: SetPassword needs a hash")
	}
	n, err := q.SetUserPassword(ctx, queries.SetUserPasswordParams{
		ID:                id,
		PasswordHash:      new(string(h)),
		PasswordChangedAt: new(store.TimeToDB(s.now())),
	})
	if err != nil {
		return err
	}
	if n == 0 {
		return unchanged(ctx, q, id)
	}
	return nil
}

// ReplacePasswordHash replaces the password hash of the user with the ID,
// if it's still oldHash, by newHash: a new hash of the same password, such
// as one with the current parameters. When the password changed stays as
// it is. It reports whether it replaced the hash, which it doesn't when the
// password changed meanwhile.
func (s *Service) ReplacePasswordHash(ctx context.Context, q *queries.Queries, id string, oldHash, newHash secret.Value) (bool, error) {
	o, n := oldHash.Reveal(), newHash.Reveal()
	if len(o) == 0 || len(n) == 0 {
		return false, errors.New("users: ReplacePasswordHash needs both hashes")
	}
	rows, err := q.ReplaceUserPasswordHash(ctx, queries.ReplaceUserPasswordHashParams{
		ID:      id,
		OldHash: new(string(o)),
		NewHash: new(string(n)),
	})
	return rows == 1, err
}

// SetDisplayName sets the display name of the user with the ID, once it's
// normalized, and returns the user. An invalid name is an apperr.Validation
// error about body.display_name. A removed user can't change: the error is
// ErrRemoved. A user who doesn't exist is ErrNotFound.
func (s *Service) SetDisplayName(ctx context.Context, q *queries.Queries, id, name string) (User, error) {
	name, err := NormalizeDisplayName(name)
	if err != nil {
		return User{}, err
	}
	row, err := q.SetUserDisplayName(ctx, queries.SetUserDisplayNameParams{ID: id, DisplayName: name})
	if errors.Is(err, sql.ErrNoRows) {
		return User{}, unchanged(ctx, q, id)
	}
	if err != nil {
		return User{}, err
	}
	return fromRow(row), nil
}

// Lockout is the state of a user's password sign-in lockout (DESIGN §6.3),
// which package auth keeps. The zero Lockout has no failures and no
// lockout.
type Lockout struct {
	// FailedSignIns is how many password sign-ins failed since
	// FailedSignInsSince, the zero time when none did.
	FailedSignIns      int
	FailedSignInsSince time.Time
	// LockedUntil is when the lockout ends, the zero time when there's
	// none.
	LockedUntil time.Time
}

// IsZero reports whether l is the zero Lockout: no failures, and no
// lockout.
func (l Lockout) IsZero() bool {
	return l.FailedSignIns == 0 && l.FailedSignInsSince.IsZero() && l.LockedUntil.IsZero()
}

// Lockout returns the state of the user's password sign-in lockout.
func (u User) Lockout() Lockout {
	return Lockout{FailedSignIns: u.FailedSignIns, FailedSignInsSince: u.FailedSignInsSince, LockedUntil: u.LockedUntil}
}

// SetLockout sets the state of the password sign-in lockout of the user
// with the ID. A user who doesn't exist is ErrNotFound.
func (s *Service) SetLockout(ctx context.Context, q *queries.Queries, id string, l Lockout) error {
	if l.FailedSignIns < 0 {
		return fmt.Errorf("users: %d failed sign-ins", l.FailedSignIns)
	}
	n, err := q.SetUserLockout(ctx, queries.SetUserLockoutParams{
		ID:                 id,
		FailedSignIns:      int64(l.FailedSignIns),
		FailedSignInsSince: store.NullTimeToDB(l.FailedSignInsSince),
		LockedUntil:        store.NullTimeToDB(l.LockedUntil),
	})
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// RecordSignIn records that the user with the ID signed in at the time, and
// returns the user. A removed user can't change: the error is ErrRemoved. A
// user who doesn't exist is ErrNotFound.
func (s *Service) RecordSignIn(ctx context.Context, q *queries.Queries, id string, at time.Time) (User, error) {
	row, err := q.SetUserLastSignIn(ctx, queries.SetUserLastSignInParams{ID: id, LastSignInAt: new(store.TimeToDB(at))})
	if errors.Is(err, sql.ErrNoRows) {
		return User{}, unchanged(ctx, q, id)
	}
	if err != nil {
		return User{}, err
	}
	return fromRow(row), nil
}

// unchanged returns the error for a change to the user with the ID that
// changed no row: ErrRemoved or ErrNotFound.
func unchanged(ctx context.Context, q *queries.Queries, id string) error {
	row, err := q.GetUser(ctx, id)
	if err != nil {
		return userErrors.Translate(err)
	}
	if Status(row.Status) == Removed {
		return ErrRemoved
	}
	return fmt.Errorf("users: the user %s didn't change", id)
}

// fromRow returns the user that a row of the users table stores.
func fromRow(r queries.User) User {
	u := User{
		ID:                 r.ID,
		Email:              r.Email,
		DisplayName:        r.DisplayName,
		Status:             Status(r.Status),
		PasswordChangedAt:  store.NullTimeFromDB(r.PasswordChangedAt),
		FailedSignIns:      int(r.FailedSignIns),
		FailedSignInsSince: store.NullTimeFromDB(r.FailedSignInsSince),
		LockedUntil:        store.NullTimeFromDB(r.LockedUntil),
		LastSignInAt:       store.NullTimeFromDB(r.LastSignInAt),
		CreatedAt:          store.TimeFromDB(r.CreatedAt),
		RemovedAt:          store.NullTimeFromDB(r.RemovedAt),
	}
	if r.PasswordHash != nil {
		u.PasswordHash = secret.FromString(*r.PasswordHash)
	}
	if r.CreatedBy != nil {
		u.CreatedBy = *r.CreatedBy
	}
	return u
}
