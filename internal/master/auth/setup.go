package auth

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"

	"github.com/analitika-tech/myLab/internal/master/apperr"
	"github.com/analitika-tech/myLab/internal/master/audit"
	"github.com/analitika-tech/myLab/internal/master/password"
	"github.com/analitika-tech/myLab/internal/master/rbac"
	"github.com/analitika-tech/myLab/internal/master/store"
	"github.com/analitika-tech/myLab/internal/master/store/queries"
	"github.com/analitika-tech/myLab/internal/master/token"
	"github.com/analitika-tech/myLab/internal/master/users"
	"github.com/analitika-tech/myLab/internal/platform/secret"
)

// The errors of setup.
var (
	// ErrInvalidSetupToken is a request to create the admin with a wrong
	// setup token.
	ErrInvalidSetupToken = apperr.New(apperr.Unauthenticated, "invalid_setup_token", "the setup token is wrong")
	// ErrSetupClosed is a request to create the admin once setup is
	// closed.
	ErrSetupClosed = apperr.New(apperr.Conflict, "setup_closed", "setup is closed: the admin exists")
)

// SetupOpenMessage starts the WARN line that Open logs when setup is open.
// It names the operation that authapi registers.
const SetupOpenMessage = "setup is open: create the admin with POST /api/v1/setup/admin and "

// Setup creates the first admin, once, for whoever holds the setup token
// (DESIGN §6.3).
//
// Setup is open while no active user holds the built-in admin role. Open
// decides at startup: when setup is open, Setup keeps the setup token, the
// configured one or a new one, in memory only, and compares tokens with it
// in constant time. Creating the admin closes setup: Setup wipes the token,
// and answers ErrSetupClosed from then on. Setup opens again only at a
// startup that finds no active admin, which the API never leaves behind
// (RBAC-05).
type Setup struct {
	db     *store.DB
	users  *users.Service
	roles  *rbac.Service
	audit  *audit.Recorder
	hasher Hasher

	// mu guards token: the setup token while setup is open, and the zero
	// Value once it's closed.
	mu    sync.Mutex
	token secret.Value
}

// NewSetup returns a Setup that's closed until Open opens it.
func NewSetup(db *store.DB, us *users.Service, roles *rbac.Service, recorder *audit.Recorder, hasher Hasher) *Setup {
	return &Setup{db: db, users: us, roles: roles, audit: recorder, hasher: hasher}
}

// Open opens setup at startup when no active user holds admin: with a copy
// of the configured token, or with a new one when configured is the zero
// Value. It logs a WARN line that starts with SetupOpenMessage. A new token
// is in that line's message, which is the only place it's ever shown, and
// never in an attribute, which the logger would redact; a configured one
// isn't shown. When setup is closed, Open logs nothing and keeps no token.
func (s *Setup) Open(ctx context.Context, log *slog.Logger, configured secret.Value) error {
	n, err := s.roles.ActiveAdmins(ctx, s.db.Read())
	if err != nil {
		return fmt.Errorf("auth: counting the active admins: %w", err)
	}
	if n > 0 {
		return nil
	}
	var tok secret.Value
	if c := configured.Reveal(); len(c) > 0 {
		tok = secret.New(bytes.Clone(c))
		log.Warn(SetupOpenMessage + "the setup token that MYLAB_SETUP_TOKEN configures")
	} else {
		tok, _ = token.New(token.Setup)
		log.Warn(SetupOpenMessage + "setup token " + string(tok.Reveal()))
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.token.Wipe()
	s.token = tok
	return nil
}

// IsOpen reports whether setup is open: whether s holds the setup token,
// and no active user holds admin.
func (s *Setup) IsOpen(ctx context.Context) (bool, error) {
	s.mu.Lock()
	holds := len(s.token.Reveal()) > 0
	s.mu.Unlock()
	if !holds {
		return false, nil
	}
	n, err := s.roles.ActiveAdmins(ctx, s.db.Read())
	if err != nil {
		return false, err
	}
	return n == 0, nil
}

// NewAdmin is a request to create the first admin.
type NewAdmin struct {
	// SetupToken is the token that the request presents.
	SetupToken  secret.Value
	Email       string
	DisplayName string
	Password    secret.Value
}

// CreateAdmin creates the first admin, an active user with the password,
// and closes setup:
//
//   - once setup is closed, the error is ErrSetupClosed, whatever the token;
//   - a wrong token is ErrInvalidSetupToken, and records
//     auth.sign_in_failed;
//   - an invalid email address, display name or password is a validation
//     error about each of them;
//   - one write transaction checks again that no active user holds admin,
//     creates the user, grants them admin and records setup.admin_created.
//     Of concurrent requests with the token, one creates the admin, and the
//     others get ErrSetupClosed.
//
// Then it invalidates the cached permissions, and wipes the token.
func (s *Setup) CreateAdmin(ctx context.Context, na NewAdmin) (users.User, error) {
	open, match := s.checkToken(na.SetupToken.Reveal())
	if !open {
		return users.User{}, ErrSetupClosed
	}
	if !match {
		err := s.audit.RecordNow(ctx, audit.Event{
			Action:  audit.AuthSignInFailed,
			Outcome: audit.Failed,
			Details: audit.Details{"method": "setup"},
		})
		if err != nil {
			return users.User{}, fmt.Errorf("auth: recording a wrong setup token: %w", err)
		}
		return users.User{}, ErrInvalidSetupToken
	}

	email, emailErr := users.NormalizeEmail(na.Email)
	name, nameErr := users.NormalizeDisplayName(na.DisplayName)
	if err := apperr.JoinValidation(emailErr, nameErr, password.CheckPolicy(na.Password, "body.password")); err != nil {
		return users.User{}, err
	}
	// Hashing takes a while, so it's done before the write transaction,
	// which holds the database's one writer.
	hash, err := s.hasher.Hash(ctx, na.Password)
	if err != nil {
		return users.User{}, err
	}
	defer hash.Wipe()

	var admin users.User
	err = s.db.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		n, err := s.roles.ActiveAdmins(ctx, q)
		if err != nil {
			return err
		}
		if n > 0 {
			return ErrSetupClosed
		}
		admin, err = s.users.Create(ctx, q, users.NewUser{Email: email, DisplayName: name, PasswordHash: hash})
		if err != nil {
			return err
		}
		role, err := s.roles.RoleByName(ctx, q, rbac.AdminRole)
		if err != nil {
			return err
		}
		if err := s.roles.GrantPlatformRole(ctx, q, admin.ID, role.ID, ""); err != nil {
			return err
		}
		return s.audit.Record(ctx, q, audit.Event{Action: audit.SetupAdminCreated, TargetType: "user", TargetID: admin.ID})
	})
	if errors.Is(err, ErrSetupClosed) {
		s.close()
	}
	if err != nil {
		return users.User{}, err
	}
	s.roles.Invalidate()
	s.close()
	return admin, nil
}

// checkToken reports whether setup is open, and whether presented is its
// token, compared in constant time.
func (s *Setup) checkToken(presented []byte) (open, match bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	tok := s.token.Reveal()
	if len(tok) == 0 {
		return false, false
	}
	return true, token.Equal(presented, tok)
}

// close closes setup until the next startup, wiping the token.
func (s *Setup) close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.token.Wipe()
	s.token = secret.Value{}
}
