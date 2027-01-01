// Package pats is the master's personal access tokens (DESIGN §6.3,
// LATER-01): named, expiring bearer tokens, mlp_ and 52 characters, which a
// signed-in user creates for scripts, CI jobs and labctl.
//
// A token works per project (the user's rule of 2026-12-17): it names
// project permissions alone, and one or more projects, and may do only what
// its user may do now, what its permissions name, and only in its projects.
// The authenticator puts its limits in the request's principal
// (request.Token), and rbac applies them to every check of the caller. It
// works wherever a session does, except on the session-only operations,
// which manage the user's account (package api's SessionOnly).
//
// A revoked or expired token does nothing more: what it set up that acts
// later on its own, a git binding, an alert check or a webhook, records it,
// and stops while it's ended (Ended); its join tokens go with it.
//
// The master keeps only a token's SHA-256: the token appears once, in the
// answer that creates it. A token is revoked by its user, by an admin, and
// when its user is disabled or removed. Its user is emailed 7 days before
// it expires. Revoked and expired tokens stay listed for 30 days, and are
// then deleted: the audit log keeps their history.
package pats

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/analitika-tech/mylab/internal/master/apperr"
	"github.com/analitika-tech/mylab/internal/master/audit"
	"github.com/analitika-tech/mylab/internal/master/ids"
	"github.com/analitika-tech/mylab/internal/master/lifecycle"
	"github.com/analitika-tech/mylab/internal/master/mail"
	"github.com/analitika-tech/mylab/internal/master/rbac"
	"github.com/analitika-tech/mylab/internal/master/request"
	"github.com/analitika-tech/mylab/internal/master/store"
	"github.com/analitika-tech/mylab/internal/master/store/queries"
	"github.com/analitika-tech/mylab/internal/master/token"
	"github.com/analitika-tech/mylab/internal/master/users"
	"github.com/analitika-tech/mylab/internal/platform/secret"
)

// The limits of the tokens.
const (
	// MaxActive is how many active tokens a user may have at once.
	MaxActive = 50
	// MinLifetime and MaxLifetime bound how long after its creation a
	// token may expire, the minimum with a minute's slack for the time
	// that a request takes: no token lives forever.
	MinLifetime = 24 * time.Hour
	MaxLifetime = 366 * 24 * time.Hour
	// MaxNameLen is the longest name, in Unicode code points.
	MaxNameLen = 100
	// MaxProjects is how many projects a token may be limited to.
	MaxProjects = 100
	// NoticeBefore is how long before its expiry a token's user is
	// emailed.
	NoticeBefore = 7 * 24 * time.Hour
	// EndedRetention is how long a revoked or expired token stays listed.
	EndedRetention = 30 * 24 * time.Hour
)

const (
	// touchEvery is how often last_used_at is written, at most.
	touchEvery = time.Minute
	// jobEvery is how often the expiry notices and the cleanup run.
	jobEvery = time.Hour
	// batch is how many tokens a transaction of a job handles.
	batch = 1000
	// auditTarget is the target type of the tokens' audit events.
	auditTarget = "personal_access_token"
	// expiryLayout is how the expiry email gives the time.
	expiryLayout = "2006-01-02 15:04 MST"
)

// Status is a token's status.
type Status string

// The statuses of a token.
const (
	Active  Status = "active"
	Expired Status = "expired"
	Revoked Status = "revoked"
)

// Reason is why a token was revoked.
type Reason string

// The reasons for which a token is revoked.
const (
	ReasonRevokedByUser  Reason = "revoked_by_user"
	ReasonRevokedByAdmin Reason = "revoked_by_admin"
	ReasonUserDisabled   Reason = "user_disabled"
	ReasonUserRemoved    Reason = "user_removed"
)

// Token is a personal access token, never its secret.
type Token struct {
	ID     string
	UserID string
	Name   string
	// Permissions are the permissions of the catalog that it may use,
	// sorted.
	Permissions []string
	// ProjectIDs are the projects to which it's limited, sorted.
	ProjectIDs []string
	ExpiresAt  time.Time
	CreatedAt  time.Time
	// LastUsedAt and LastUsedIP are when a request last used it, and from
	// which address: the zero time and "" before its first use.
	LastUsedAt time.Time
	LastUsedIP string
	// RevokedAt, RevokedReason and RevokedBy are when it was revoked,
	// why, and by whom, a user's ID or "" for the master: the zero time
	// and "" for a token that isn't revoked.
	RevokedAt     time.Time
	RevokedReason Reason
	RevokedBy     string
	// Status is its status when it was read.
	Status Status
}

// NewToken is what a user asks for when they create a token: of project
// permissions, in some of the user's projects.
type NewToken struct {
	// Name is what they call it: trimmed, 1 to MaxNameLen code points,
	// without control characters, nor those that change the direction of
	// the text, as a device login's client name (AUTH-08).
	Name string
	// Permissions are the project permissions of the catalog that it may
	// use: at least one, and only those that the user holds in each of
	// its projects.
	Permissions []string
	// ProjectIDs are the projects to which it's limited, which the user
	// must see: 1 to MaxProjects of them.
	ProjectIDs []string
	// ExpiresAt is when it expires: from MinLifetime to MaxLifetime from
	// now.
	ExpiresAt time.Time
}

// The errors of the tokens.
var (
	// ErrNotFound is a token that isn't the user's, or that's revoked or
	// expired, where an active one is needed.
	ErrNotFound = apperr.New(apperr.NotFound, "token_not_found", "the token doesn't exist")
	// ErrNameTaken is a name that one of the user's active tokens has.
	ErrNameTaken = apperr.New(apperr.Conflict, "token_name_taken",
		"you have an active token with this name: choose another, or revoke that one first")
	// ErrLimitReached is a token beyond the user's MaxActive.
	ErrLimitReached = apperr.New(apperr.Validation, "token_limit_reached",
		fmt.Sprintf("you have %d active tokens, the most at once: revoke one first", MaxActive))
	// ErrExpired is a token past its expiry, as a bearer token.
	ErrExpired = apperr.New(apperr.Unauthenticated, "token_expired", "the personal access token has expired")
	// ErrInvalid is any other token that doesn't authenticate: unknown,
	// revoked, or of a user who isn't active. It's the API's own answer
	// to an invalid bearer token.
	ErrInvalid = apperr.New(apperr.Unauthenticated, "unauthenticated", "the bearer token is invalid")
)

// CodePermissionNotHeld is the code of the 422 for a permission that the
// creator of a token doesn't hold, which its details name.
const CodePermissionNotHeld = "token_permission_not_held"

// CodePermissionNotAllowed is the code of the 422 for a platform
// permission, which a token may not name: a token works per project.
const CodePermissionNotAllowed = "token_permission_not_allowed"

// CodeProjectInvalid is the code of the 422 for a project that the creator
// of a token doesn't see.
const CodeProjectInvalid = "token_project_invalid"

// Mailer enqueues emails in the caller's transaction: the outbox.
type Mailer interface {
	Enqueue(ctx context.Context, q *queries.Queries, m mail.Message) (string, error)
	// Configured reports whether email is set up.
	Configured() bool
}

// Renderer renders the emails.
type Renderer interface {
	Render(kind mail.Kind, to string, data mail.Data) (mail.Message, error)
}

// Service stores the tokens, and authenticates them. It's safe for
// concurrent use.
type Service struct {
	db       *store.DB
	rbac     *rbac.Service
	audit    *audit.Recorder
	mailer   Mailer
	renderer Renderer
	log      *slog.Logger
	now      func() time.Time
	// touching holds the IDs of the tokens whose last_used_at a request
	// is writing.
	touching sync.Map
}

// New returns a Service of the tokens in db, which emails through mailer,
// with the templates of renderer.
func New(db *store.DB, roles *rbac.Service, recorder *audit.Recorder, mailer Mailer, renderer Renderer,
	log *slog.Logger) *Service {
	return &Service{db: db, rbac: roles, audit: recorder, mailer: mailer, renderer: renderer, log: log, now: time.Now}
}

// Create creates a token of the user who makes the request that ctx
// carries, and returns it with the token itself, which only this answer
// shows: the master keeps its hash. The request is a session's, which the
// API's session-only marker sees to.
//
// The name, the expiry and the permissions must be valid, or it's a
// Validation error about each field at fault. A platform permission is a
// 422 token_permission_not_allowed, and no projects, or one that the user
// doesn't see, a 422 token_project_invalid. The user must hold each
// permission in each of the projects now: otherwise it's a 422
// token_permission_not_held that names those that they don't. A name that
// an active token of theirs has is ErrNameTaken, and a token beyond
// MaxActive ErrLimitReached. It records token.created.
func (s *Service) Create(ctx context.Context, nt NewToken) (secret.Value, Token, error) {
	e, err := s.rbac.Caller(ctx)
	if err != nil {
		return secret.Value{}, Token{}, err
	}
	p := request.FromContext(ctx).Principal
	now := s.now()
	name, perms, projectIDs, err := validate(nt, now)
	if err != nil {
		return secret.Value{}, Token{}, err
	}
	if err := checkProjectScope(perms); err != nil {
		return secret.Value{}, Token{}, err
	}
	if err := s.checkProjects(ctx, e, projectIDs); err != nil {
		return secret.Value{}, Token{}, err
	}
	if err := checkHeld(e, perms, projectIDs); err != nil {
		return secret.Value{}, Token{}, err
	}
	permsJSON, err := json.Marshal(perms)
	if err != nil {
		return secret.Value{}, Token{}, err
	}
	projectsJSON, err := json.Marshal(projectIDs)
	if err != nil {
		return secret.Value{}, Token{}, err
	}

	// The token inherits whether its session leaves MFA to a provider
	// (LATER-06).
	var withOIDC int64
	if p.MFADelegated {
		withOIDC = 1
	}

	tok, hash := token.New(token.PAT)
	var t Token
	err = s.db.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		n, err := q.CountActivePersonalAccessTokens(ctx, queries.CountActivePersonalAccessTokensParams{
			UserID: p.ID, Now: store.TimeToDB(now),
		})
		if err != nil {
			return err
		}
		if n >= MaxActive {
			return ErrLimitReached
		}
		taken, err := q.ActivePersonalAccessTokenNamed(ctx, queries.ActivePersonalAccessTokenNamedParams{
			UserID: p.ID, Name: name, Now: store.TimeToDB(now),
		})
		if err != nil {
			return err
		}
		if taken {
			return ErrNameTaken
		}
		row, err := q.CreatePersonalAccessToken(ctx, queries.CreatePersonalAccessTokenParams{
			ID: ids.New(), UserID: p.ID, Name: name, TokenHash: hash, Permissions: string(permsJSON),
			ProjectIDs: string(projectsJSON), ExpiresAt: store.TimeToDB(nt.ExpiresAt), CreatedAt: store.TimeToDB(now),
			CreatedWithOIDC: withOIDC,
		})
		if err != nil {
			return err
		}
		if t, err = tokenOf(row, now); err != nil {
			return err
		}
		details := audit.Details{"name": name, "permissions": perms, "project_ids": projectIDs,
			"expires_at": t.ExpiresAt.UTC().Format(time.RFC3339)}
		return s.audit.Record(ctx, q, audit.Event{
			Action: audit.TokenCreated, TargetType: auditTarget, TargetID: t.ID, Details: details,
		})
	})
	if err != nil {
		tok.Wipe()
		return secret.Value{}, Token{}, fmt.Errorf("pats: create a token: %w", err)
	}
	return tok, t, nil
}

// validate returns nt's name, trimmed, its permissions and its projects,
// sorted and without repeats, or the Validation errors about each of its
// fields at fault, at now.
func validate(nt NewToken, now time.Time) (string, []string, []string, error) {
	var errs []error
	name := strings.TrimSpace(nt.Name)
	if n := utf8.RuneCountInString(name); n == 0 || n > MaxNameLen || strings.ContainsFunc(name, func(r rune) bool {
		return unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r)
	}) {
		errs = append(errs, fieldError("body.name", fmt.Sprintf(
			"a name is 1 to %d characters, without control characters, nor those that change the text's direction", MaxNameLen)))
	}
	// A minute's slack below the minimum: a client that asks for a day
	// computes it before the request reaches the master.
	switch life := nt.ExpiresAt.Sub(now); {
	case life < MinLifetime-time.Minute:
		errs = append(errs, fieldError("body.expires_at", "a token expires at least a day from now"))
	case life > MaxLifetime:
		errs = append(errs, fieldError("body.expires_at", "a token expires at most 366 days from now"))
	}
	if len(nt.Permissions) == 0 {
		errs = append(errs, fieldError("body.permissions", "a token needs at least one permission"))
	}
	for i, p := range nt.Permissions {
		if _, ok := rbac.Lookup(rbac.Permission(p)); !ok {
			errs = append(errs, fieldError("body.permissions["+strconv.Itoa(i)+"]", "unknown permission "+strconv.Quote(p)))
		}
	}
	if len(nt.ProjectIDs) > MaxProjects {
		errs = append(errs, fieldError("body.project_ids", fmt.Sprintf("a token is limited to %d projects at most", MaxProjects)))
	}
	for i, id := range nt.ProjectIDs {
		if !ids.Valid(id) {
			errs = append(errs, fieldError("body.project_ids["+strconv.Itoa(i)+"]", "not a project's ID"))
		}
	}
	if err := apperr.JoinValidation(errs...); err != nil {
		return "", nil, nil, err
	}
	if len(nt.ProjectIDs) == 0 {
		return "", nil, nil, apperr.New(apperr.Validation, CodeProjectInvalid,
			"a token works per project: give one or more of the projects that you see").
			WithDetails(apperr.Detail{Location: "body.project_ids", Message: "is required"})
	}
	perms := slices.Compact(slices.Sorted(slices.Values(nt.Permissions)))
	projectIDs := slices.Compact(slices.Sorted(slices.Values(nt.ProjectIDs)))
	return name, perms, projectIDs, nil
}

// fieldError is the Validation error about the field at the location.
func fieldError(location, message string) error {
	return apperr.New(apperr.Validation, "validation_failed", "the request is invalid").
		WithDetails(apperr.Detail{Location: location, Message: message})
}

// checkProjects returns token_project_invalid unless the user whose
// effective permissions are e sees each of the projects with the IDs, and
// each exists.
func (s *Service) checkProjects(ctx context.Context, e rbac.Effective, projectIDs []string) error {
	var details []apperr.Detail
	for i, id := range projectIDs {
		ok := e.SeesProject(id)
		if ok {
			var err error
			if ok, err = s.db.Read().ProjectExists(ctx, id); err != nil {
				return err
			}
		}
		if !ok {
			details = append(details, apperr.Detail{Location: "body.project_ids[" + strconv.Itoa(i) + "]",
				Message: "you don't see the project " + id})
		}
	}
	if details == nil {
		return nil
	}
	return apperr.New(apperr.Validation, CodeProjectInvalid,
		"a token may be limited only to projects that you see").WithDetails(details...)
}

// checkProjectScope returns token_permission_not_allowed, naming each,
// unless every permission is a project permission: a token works per
// project, and never holds one of the platform's.
func checkProjectScope(perms []string) error {
	var details []apperr.Detail
	for _, name := range perms {
		if def, _ := rbac.Lookup(rbac.Permission(name)); def.Scope != rbac.ScopeProject {
			details = append(details, apperr.Detail{Location: "body.permissions", Message: name})
		}
	}
	if details == nil {
		return nil
	}
	names := make([]string, len(details))
	for i, d := range details {
		names[i] = d.Message
	}
	return apperr.New(apperr.Validation, CodePermissionNotAllowed,
		"a token works per project, and may hold only project permissions, not "+strings.Join(names, ", ")).
		WithDetails(details...)
}

// checkHeld returns token_permission_not_held unless the user whose
// effective permissions are e holds each of the project permissions in
// each of the projects with the IDs.
func checkHeld(e rbac.Effective, perms, projectIDs []string) error {
	var details []apperr.Detail
	for _, name := range perms {
		def, _ := rbac.Lookup(rbac.Permission(name))
		held := !slices.ContainsFunc(projectIDs, func(id string) bool { return !e.HasProject(id, def.Name) })
		if !held {
			details = append(details, apperr.Detail{Location: "body.permissions", Message: name})
		}
	}
	if details == nil {
		return nil
	}
	names := make([]string, len(details))
	for i, d := range details {
		names[i] = d.Message
	}
	return apperr.New(apperr.Validation, CodePermissionNotHeld,
		"a token may use only permissions that you hold, and you don't hold "+strings.Join(names, ", ")).
		WithDetails(details...)
}

// Authenticate returns the principal that a personal access token
// authenticates: it's the authenticator of mlp_ tokens (DESIGN §6.1). The
// principal is the token's user, with the method pat and the token's ID
// and limits.
//
// A token past its expiry is ErrExpired. Any other token that isn't an
// active token of an active user, such as an unknown or a revoked one, is
// ErrInvalid. Authenticate writes when the token was last used, and from
// where, at most once a minute, however many requests use it concurrently.
func (s *Service) Authenticate(ctx context.Context, tok secret.Value) (request.Principal, error) {
	t := tok.Reveal()
	if !token.PAT.Valid(t) {
		return request.Principal{}, ErrInvalid
	}
	row, err := s.db.Read().GetPersonalAccessTokenByHash(ctx, token.Hash(t))
	if errors.Is(err, sql.ErrNoRows) {
		return request.Principal{}, ErrInvalid
	}
	if err != nil {
		return request.Principal{}, fmt.Errorf("pats: look up a token: %w", err)
	}
	if row.RevokedAt != nil || users.Status(row.UserStatus) != users.Active {
		return request.Principal{}, ErrInvalid
	}
	now := s.now()
	expires := store.TimeFromDB(row.ExpiresAt)
	if !now.Before(expires) {
		return request.Principal{}, ErrExpired
	}
	perms, projectIDs, err := limitsOf(row.Permissions, row.ProjectIDs)
	if err != nil {
		return request.Principal{}, fmt.Errorf("pats: the token %s: %w", row.ID, err)
	}
	if row.LastUsedAt == nil || now.Sub(store.TimeFromDB(*row.LastUsedAt)) >= touchEvery {
		s.touch(ctx, row.ID, now)
	}
	return request.Principal{
		Kind:       request.User,
		ID:         row.UserID,
		Email:      row.UserEmail,
		Method:     request.MethodPAT,
		Token:      &request.Token{ID: row.ID, Permissions: perms, ProjectIDs: projectIDs, ExpiresAt: expires},
		MFAEnabled: row.UserMfa != 0,
		// As the session was that created it.
		MFADelegated: row.CreatedWithOIDC != 0,
	}, nil
}

// Check checks that the token with the ID still authenticates, by the
// rules of Authenticate, for the guard of a stream that the token opened
// (DESIGN §5): it returns ErrExpired or ErrInvalid when it doesn't.
func (s *Service) Check(ctx context.Context, id string) error {
	row, err := s.db.Read().GetPersonalAccessTokenState(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrInvalid
	}
	if err != nil {
		return fmt.Errorf("pats: look up a token: %w", err)
	}
	switch {
	case row.RevokedAt != nil || users.Status(row.UserStatus) != users.Active:
		return ErrInvalid
	case !s.now().Before(store.TimeFromDB(row.ExpiresAt)):
		return ErrExpired
	}
	return nil
}

// touch writes that a request from the request's client used the token
// with the ID at now, unless another request is writing it already, as for
// sessions: of the requests that found it stale, only the first writes
// it, and a failed write leaves it as it was.
func (s *Service) touch(ctx context.Context, id string, now time.Time) {
	if _, busy := s.touching.LoadOrStore(id, struct{}{}); busy {
		return
	}
	defer s.touching.Delete(id)
	var ip *string
	if addr := request.FromContext(ctx).ClientIP; addr.IsValid() {
		ip = new(addr.String())
	}
	err := s.db.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		_, err := q.TouchPersonalAccessToken(ctx, queries.TouchPersonalAccessTokenParams{
			ID:         id,
			LastUsedAt: new(store.TimeToDB(now)),
			LastUsedIp: ip,
			StaleAt:    new(store.TimeToDB(now.Add(-touchEvery))),
		})
		return err
	})
	if err != nil && ctx.Err() == nil {
		s.log.Warn("can't record when a token was last used", "pat_id", id, "error", err.Error())
	}
}

// ListOwn returns up to limit of the tokens of the user who makes the
// request that ctx carries, in the order of their IDs, from the one after
// the ID after: the active ones, and those that ended in the last
// EndedRetention.
func (s *Service) ListOwn(ctx context.Context, after string, limit int) ([]Token, error) {
	p, err := s.caller(ctx)
	if err != nil {
		return nil, err
	}
	return s.list(ctx, s.db.Read(), p.ID, after, limit)
}

// ListUser returns up to limit of the tokens of the user with the ID, as
// ListOwn does. The caller checks that the request may read them.
func (s *Service) ListUser(ctx context.Context, q *queries.Queries, userID, after string, limit int) ([]Token, error) {
	return s.list(ctx, q, userID, after, limit)
}

// list returns up to limit of the user's tokens, from the one after the ID
// after.
func (s *Service) list(ctx context.Context, q *queries.Queries, userID, after string, limit int) ([]Token, error) {
	now := s.now()
	rows, err := q.ListUserPersonalAccessTokens(ctx, queries.ListUserPersonalAccessTokensParams{
		UserID: userID, AfterID: after, EndedAfter: new(store.TimeToDB(now.Add(-EndedRetention))), RowLimit: int64(limit),
	})
	if err != nil {
		return nil, fmt.Errorf("pats: list the tokens of the user %s: %w", userID, err)
	}
	out := make([]Token, len(rows))
	for i, r := range rows {
		if out[i], err = tokenOf(r, now); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// GetOwn returns the token with the ID of the user who makes the request
// that ctx carries: ErrNotFound for another user's, and for one that was
// deleted.
func (s *Service) GetOwn(ctx context.Context, id string) (Token, error) {
	p, err := s.caller(ctx)
	if err != nil {
		return Token{}, err
	}
	return s.get(ctx, s.db.Read(), p.ID, id)
}

// get returns the user's token with the ID, or ErrNotFound.
func (s *Service) get(ctx context.Context, q *queries.Queries, userID, id string) (Token, error) {
	row, err := q.GetUserPersonalAccessToken(ctx, queries.GetUserPersonalAccessTokenParams{ID: id, UserID: userID})
	if errors.Is(err, sql.ErrNoRows) {
		return Token{}, ErrNotFound
	}
	if err != nil {
		return Token{}, fmt.Errorf("pats: get the token %s: %w", id, err)
	}
	return tokenOf(row, s.now())
}

// RevokeOwn revokes the token with the ID of the user who makes the request
// that ctx carries, and records token.revoked. Another user's token, and
// one that's revoked or expired already, is ErrNotFound.
func (s *Service) RevokeOwn(ctx context.Context, id string) error {
	p, err := s.caller(ctx)
	if err != nil {
		return err
	}
	err = s.db.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		return s.Revoke(ctx, q, p.ID, id, ReasonRevokedByUser)
	})
	if err != nil {
		return err
	}
	// What acts on behalf of users looks again, such as the git bindings
	// that the token set up, which pause.
	s.rbac.Invalidate()
	return nil
}

// Revoke revokes the token with the ID of the user with the ID userID, for
// the reason, in the caller's write transaction q, as the request's
// principal, and records token.revoked; and revokes the join tokens that it
// created (RevokeJoinTokens). A token that isn't the user's, or that's
// revoked or expired already, is ErrNotFound. It's for the user
// administration, which checks that the request may revoke it.
func (s *Service) Revoke(ctx context.Context, q *queries.Queries, userID, id string, reason Reason) error {
	n, err := q.RevokePersonalAccessToken(ctx, queries.RevokePersonalAccessTokenParams{
		Now: store.TimeToDB(s.now()), Reason: string(reason), RevokedBy: revokedBy(ctx), ID: id, UserID: userID,
	})
	if err != nil {
		return fmt.Errorf("pats: revoke the token %s: %w", id, err)
	}
	if n == 0 {
		return ErrNotFound
	}
	if err := s.recordRevoked(ctx, q, userID, id, reason); err != nil {
		return err
	}
	return s.revokeJoinTokens(ctx, q, id)
}

// RevokeAll revokes every active token of the user with the ID, for the
// reason, in the caller's write transaction q, as Revoke does, and returns
// the IDs of those that it revoked: for a user who's disabled or removed.
func (s *Service) RevokeAll(ctx context.Context, q *queries.Queries, userID string, reason Reason) ([]string, error) {
	revoked, err := q.RevokeUserPersonalAccessTokens(ctx, queries.RevokeUserPersonalAccessTokensParams{
		Now: store.TimeToDB(s.now()), Reason: string(reason), RevokedBy: revokedBy(ctx), UserID: userID,
	})
	if err != nil {
		return nil, fmt.Errorf("pats: revoke the tokens of the user %s: %w", userID, err)
	}
	for _, id := range revoked {
		if err := s.recordRevoked(ctx, q, userID, id, reason); err != nil {
			return nil, err
		}
		if err := s.revokeJoinTokens(ctx, q, id); err != nil {
			return nil, err
		}
	}
	return revoked, nil
}

// revokeJoinTokens revokes the join tokens that the token with the ID
// created through the API, which go with it, through q, and records
// join_token.revoked for each, with the token's ID. A run's own join token
// isn't the token's: a run that's under way finishes.
func (s *Service) revokeJoinTokens(ctx context.Context, q *queries.Queries, id string) error {
	rows, err := q.RevokePATJoinTokens(ctx, queries.RevokePATJoinTokensParams{
		Now: new(store.TimeToDB(s.now())), RevokedBy: revokedBy(ctx), PatID: &id,
	})
	if err != nil {
		return fmt.Errorf("pats: revoke the join tokens of the token %s: %w", id, err)
	}
	for _, r := range rows {
		if err := s.audit.Record(ctx, q, audit.Event{
			Action: audit.JoinTokenRevoked, ProjectID: r.ProjectID, TargetType: "join_token", TargetID: r.ID,
			Details: audit.Details{"pat_id": id},
		}); err != nil {
			return err
		}
	}
	return nil
}

// Why things that a token set up stop: they record its ID, and do nothing
// more while it's revoked or expired (LATER-01).
const (
	// EndedRevoked is a token that's revoked, deleted, or whose user
	// isn't active.
	EndedRevoked = "revoked"
	// EndedExpired is a token past its expiry.
	EndedExpired = "expired"
)

// Ended returns why the personal access token with the ID does nothing
// more at now, EndedRevoked or EndedExpired, or "" while it's active, as q
// reads it: for what the token set up that acts later on its own, such as
// a git binding's syncs, an alert check's runs or a webhook's triggers.
func Ended(ctx context.Context, q *queries.Queries, id string, now time.Time) (string, error) {
	row, err := q.GetPersonalAccessTokenState(ctx, id)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return EndedRevoked, nil
	case err != nil:
		return "", fmt.Errorf("pats: look up the token %s: %w", id, err)
	case row.RevokedAt != nil || users.Status(row.UserStatus) != users.Active:
		return EndedRevoked, nil
	case !now.Before(store.TimeFromDB(row.ExpiresAt)):
		return EndedExpired, nil
	}
	return "", nil
}

// Limits returns the limits of the personal access token with the ID, of
// the user with the ID, as a request that it authenticated carries them:
// for what the token set up that acts later on the user's behalf, such as
// a job's runs (RUN-10), which may do no more than the token allowed. A
// token that the user doesn't have, or that was deleted, is ErrInvalid;
// whether it ended is Ended's.
func Limits(ctx context.Context, q *queries.Queries, userID, id string) (*request.Token, error) {
	row, err := q.GetUserPersonalAccessToken(ctx, queries.GetUserPersonalAccessTokenParams{ID: id, UserID: userID})
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, ErrInvalid
	case err != nil:
		return nil, fmt.Errorf("pats: look up the token %s: %w", id, err)
	}
	perms, projectIDs, err := limitsOf(row.Permissions, row.ProjectIDs)
	if err != nil {
		return nil, fmt.Errorf("pats: the token %s: %w", id, err)
	}
	return &request.Token{ID: row.ID, Permissions: perms, ProjectIDs: projectIDs, ExpiresAt: store.TimeFromDB(row.ExpiresAt)}, nil
}

// Stopped says, for people, why something that the token set up stopped,
// when its token ended for the reason, EndedRevoked or EndedExpired.
func Stopped(ended string) string {
	what := "was revoked"
	if ended == EndedExpired {
		what = "has expired"
	}
	return "the personal access token that set it up " + what +
		": a change with a session or another active token takes it over"
}

// IDOf returns the ID of the personal access token with which the request
// that ctx carries authenticated, or nil for any other credential: what a
// token sets up records it.
func IDOf(ctx context.Context) *string {
	if t := request.FromContext(ctx).Principal.Token; t != nil {
		return &t.ID
	}
	return nil
}

// revokedBy returns the ID of the user who makes the request that ctx
// carries, or nil for none.
func revokedBy(ctx context.Context) *string {
	if p := request.FromContext(ctx).Principal; p.Kind == request.User {
		return new(p.ID)
	}
	return nil
}

// recordRevoked records token.revoked about the user's token with the ID,
// which was revoked for the reason.
func (s *Service) recordRevoked(ctx context.Context, q *queries.Queries, userID, id string, reason Reason) error {
	return s.audit.Record(ctx, q, audit.Event{
		Action: audit.TokenRevoked, TargetType: auditTarget, TargetID: id,
		Details: audit.Details{"user_id": userID, "reason": string(reason)},
	})
}

// caller returns the request's principal, who must be a user: a check of
// the caller, as rbac's, refuses the others.
func (s *Service) caller(ctx context.Context) (request.Principal, error) {
	if _, err := s.rbac.Caller(ctx); err != nil {
		return request.Principal{}, err
	}
	return request.FromContext(ctx).Principal, nil
}

// NotifyExpiring emails the users of the active tokens that expire within
// NoticeBefore, once for each token, in a transaction each, and returns how
// many it emailed. A token created with less than NoticeBefore to live
// gets none. While email isn't set up, it emails no one and marks no token,
// so that a token that still expires soon once it is gets its email then.
func (s *Service) NotifyExpiring(ctx context.Context) (int, error) {
	if !s.mailer.Configured() {
		return 0, nil
	}
	var total int
	for {
		now := s.now()
		rows, err := s.db.Read().ListPersonalAccessTokensToNotify(ctx, queries.ListPersonalAccessTokensToNotifyParams{
			Now: store.TimeToDB(now), NotifyBefore: store.TimeToDB(now.Add(NoticeBefore)),
			NoticeMs: NoticeBefore.Milliseconds(), RowLimit: batch,
		})
		if err != nil {
			return total, fmt.Errorf("pats: list the tokens that expire soon: %w", err)
		}
		for _, r := range rows {
			if err := s.notify(ctx, r, now); err != nil {
				return total, err
			}
			total++
		}
		if len(rows) < batch {
			return total, nil
		}
	}
}

// notify emails the user of a token that it expires soon, and records that
// they were told, in one transaction.
func (s *Service) notify(ctx context.Context, r queries.ListPersonalAccessTokensToNotifyRow, now time.Time) error {
	m, err := s.renderer.Render(mail.KindTokenExpiring, r.UserEmail, mail.Data{
		"Name": r.Name, "ExpiresAt": store.TimeFromDB(r.ExpiresAt).UTC().Format(expiryLayout),
	})
	if err != nil {
		return err
	}
	defer m.Text.Wipe()
	return s.db.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		n, err := q.MarkPersonalAccessTokenNotified(ctx, queries.MarkPersonalAccessTokenNotifiedParams{
			ID: r.ID, Now: new(store.TimeToDB(now)),
		})
		if err != nil || n == 0 {
			return err
		}
		if _, err := s.mailer.Enqueue(ctx, q, m); err != nil {
			return fmt.Errorf("pats: email the user of the token %s: %w", r.ID, err)
		}
		return nil
	})
}

// DeleteEnded deletes the tokens that were revoked or expired more than
// EndedRetention ago, in batches of a transaction each, and returns how
// many it deleted.
func (s *Service) DeleteEnded(ctx context.Context) (int64, error) {
	endedBefore := s.now().Add(-EndedRetention)
	var total int64
	for {
		var n int64
		err := s.db.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
			var err error
			n, err = q.DeleteEndedPersonalAccessTokens(ctx, queries.DeleteEndedPersonalAccessTokensParams{
				EndedBefore: store.TimeToDB(endedBefore), RowLimit: batch,
			})
			return err
		})
		total += n
		if err != nil {
			return total, fmt.Errorf("pats: delete the ended tokens: %w", err)
		}
		if n < batch {
			return total, nil
		}
	}
}

// Job returns the lifecycle component that emails the users of the tokens
// that expire soon, and deletes those that ended more than EndedRetention
// ago: in the background at startup, and then every hour.
func (s *Service) Job() *lifecycle.Periodic {
	return lifecycle.NewPeriodic(s.log, "personal access tokens", jobEvery, func(ctx context.Context) error {
		notified, err := s.NotifyExpiring(ctx)
		if notified > 0 {
			s.log.Info("emailed the users of the tokens that expire within 7 days", "count", notified)
		}
		if err != nil {
			return err
		}
		deleted, err := s.DeleteEnded(ctx)
		if deleted > 0 {
			s.log.Info("deleted the tokens that ended more than 30 days ago", "count", deleted)
		}
		return err
	})
}

// tokenOf returns the token that a row stores, with its status at now.
func tokenOf(r queries.PersonalAccessToken, now time.Time) (Token, error) {
	perms, projectIDs, err := limitsOf(r.Permissions, r.ProjectIDs)
	if err != nil {
		return Token{}, fmt.Errorf("pats: the token %s: %w", r.ID, err)
	}
	t := Token{
		ID: r.ID, UserID: r.UserID, Name: r.Name, Permissions: perms, ProjectIDs: projectIDs,
		ExpiresAt: store.TimeFromDB(r.ExpiresAt), CreatedAt: store.TimeFromDB(r.CreatedAt), Status: Active,
	}
	if r.LastUsedAt != nil {
		t.LastUsedAt = store.TimeFromDB(*r.LastUsedAt)
	}
	if r.LastUsedIp != nil {
		t.LastUsedIP = *r.LastUsedIp
	}
	switch {
	case r.RevokedAt != nil:
		t.RevokedAt, t.Status = store.TimeFromDB(*r.RevokedAt), Revoked
		if r.RevokedReason != nil {
			t.RevokedReason = Reason(*r.RevokedReason)
		}
		if r.RevokedBy != nil {
			t.RevokedBy = *r.RevokedBy
		}
	case !now.Before(t.ExpiresAt):
		t.Status = Expired
	}
	return t, nil
}

// limitsOf returns the permissions and the projects that a row stores as
// JSON.
func limitsOf(permsJSON, projectsJSON string) ([]string, []string, error) {
	var perms []string
	if err := json.Unmarshal([]byte(permsJSON), &perms); err != nil {
		return nil, nil, fmt.Errorf("its permissions: %w", err)
	}
	var projectIDs []string
	if err := json.Unmarshal([]byte(projectsJSON), &projectIDs); err != nil {
		return nil, nil, fmt.Errorf("its projects: %w", err)
	}
	return perms, projectIDs, nil
}
