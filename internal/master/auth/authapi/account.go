package authapi

import (
	"context"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/analitika-tech/mylab/internal/master/api"
	"github.com/analitika-tech/mylab/internal/master/auth"
	"github.com/analitika-tech/mylab/internal/master/ratelimit"
	"github.com/analitika-tech/mylab/internal/master/request"
	"github.com/analitika-tech/mylab/internal/platform/secret"
)

// The paths of the account operations.
const (
	// SignInPath is the path of the password sign-in.
	SignInPath = api.BasePath + "/auth/password"
	// SignOutPath is the path of the sign-out.
	SignOutPath = api.BasePath + "/auth/sign-out"
	// MePath is the path of the caller's own account.
	MePath = api.BasePath + "/me"
	// MySessionsPath is the path of the caller's sessions.
	MySessionsPath = MePath + "/sessions"
	// MyPasswordPath is the path of the caller's password.
	MyPasswordPath = MePath + "/password"
)

// SignInRateLimit limits the password sign-ins, per client IP address
// (DESIGN §6.3).
var SignInRateLimit = ratelimit.Limit{Count: 20, Per: time.Minute}

// Session is a session as the API shows it.
type Session struct {
	ID            string           `json:"id" doc:"The session's ID."`
	Method        auth.Method      `json:"method" enum:"password,sign_in_link,invite,device,oidc" doc:"How the user signed in: oidc is through an OpenID Connect provider."`
	Provider      *SessionProvider `json:"provider" doc:"The OpenID Connect provider of the sign-in, as it was then, or null for the other methods."`
	ClientName    *string          `json:"client_name" doc:"What the client of a device login calls itself, or null without a name, and for the other methods. It's only what the client says: nothing checks or trusts it." example:"labctl on build-01"`
	CreatedAt     time.Time        `json:"created_at" doc:"When the user signed in."`
	LastSeenAt    time.Time        `json:"last_seen_at" doc:"When a request last used the session. It's written at most once a minute."`
	ExpiresAt     time.Time        `json:"expires_at" doc:"When the session ends, however active it is."`
	IdleExpiresAt time.Time        `json:"idle_expires_at" doc:"When the session ends unless a request uses it before: last_seen_at plus the idle timeout. The session ends at the earlier of expires_at and idle_expires_at."`
	MFA           bool             `json:"mfa" doc:"Whether the session's sign-in passed MFA: a code or a recovery code after the first factor, the enrollment that turned MFA on in it, or a device login that such a session approved."`
}

// SessionProvider is the OpenID Connect provider of a session's sign-in.
type SessionProvider struct {
	ID   string `json:"id" doc:"The provider's ID."`
	Name string `json:"name" doc:"The provider's name." example:"Company SSO"`
}

// SessionOf returns s as the API shows it.
func SessionOf(s auth.Session) Session {
	var provider *SessionProvider
	if s.Provider != nil {
		provider = &SessionProvider{ID: s.Provider.ID, Name: s.Provider.Name}
	}
	return Session{
		ID:            s.ID,
		Method:        s.Method,
		Provider:      provider,
		ClientName:    orNull(s.ClientName),
		CreatedAt:     s.CreatedAt.UTC(),
		LastSeenAt:    s.LastSeenAt.UTC(),
		ExpiresAt:     s.ExpiresAt.UTC(),
		IdleExpiresAt: s.IdleExpiresAt.UTC(),
		MFA:           s.MFA,
	}
}

// OwnSession is one of the caller's sessions.
type OwnSession struct {
	Session
	Current bool `json:"current" doc:"Whether it's the session of the request that lists the sessions."`
}

// PasswordSignInRequest is the body of POST /api/v1/auth/password. The
// password has no schema limits, so that huma's validation errors never
// quote it.
type PasswordSignInRequest struct {
	Email    string `json:"email" doc:"The user's email address." example:"admin@example.com"`
	Password string `json:"password" doc:"The user's password."`
}

// SignInResponse is the answer of a successful sign-in, or, for a user with
// MFA on, of its first step (LATER-05).
type SignInResponse struct {
	MFARequired    bool       `json:"mfa_required" doc:"Whether the user has MFA on, so that the sign-in needs a second step: then the answer has no session, but challenge_token and expires_at, and POST /api/v1/auth/mfa with the user's code finishes the sign-in. Clients must check it."`
	Token          string     `json:"token,omitempty" required:"false" doc:"The session token, mls_ and 52 characters: send it as \"Authorization: Bearer <token>\". It's shown only here, since the master keeps only its hash. Absent when mfa_required is true."`
	Session        *Session   `json:"session,omitempty" required:"false" doc:"The new session. Absent when mfa_required is true."`
	User           *User      `json:"user,omitempty" required:"false" doc:"The user who signed in. Absent when mfa_required is true."`
	ChallengeToken string     `json:"challenge_token,omitempty" required:"false" doc:"With mfa_required, the token of the sign-in's second step, mlc_ and 52 characters, which POST /api/v1/auth/mfa takes with the code. It works once, for 5 minutes, and five wrong codes end it."`
	ExpiresAt      *time.Time `json:"expires_at,omitempty" required:"false" doc:"With mfa_required, when the second step expires."`
}

// SignInResponseOf returns the answer of the sign-in si. The caller wipes
// si's tokens.
func SignInResponseOf(si auth.SignIn) SignInResponse {
	if ch := si.Challenge; ch != nil {
		return SignInResponse{
			MFARequired:    true,
			ChallengeToken: string(ch.Token.Reveal()),
			ExpiresAt:      new(ch.ExpiresAt.UTC()),
		}
	}
	se, u := SessionOf(si.Session), UserOf(si.User)
	return SignInResponse{Token: string(si.Token.Reveal()), Session: &se, User: &u}
}

// UpdateMeRequest is the body of PATCH /api/v1/me: the fields that it holds
// change, and the others stay as they are.
type UpdateMeRequest struct {
	DisplayName *string `json:"display_name,omitempty" required:"false" doc:"The new display name, 1 to 100 characters." example:"Ada Lovelace"`
}

// ChangePasswordRequest is the body of PUT /api/v1/me/password. The
// passwords have no schema limits, so that huma's validation errors never
// quote them.
type ChangePasswordRequest struct {
	CurrentPassword string `json:"current_password" doc:"The user's password."`
	NewPassword     string `json:"new_password" doc:"The new password: 12 to 128 characters, not only whitespace."`
}

type changePasswordInput struct {
	Body ChangePasswordRequest
}

type signInInput struct {
	Body PasswordSignInRequest
}

type signInOutput struct {
	Body SignInResponse
}

type userOutput struct {
	Body User
}

// Me is the signed-in user, as GET /api/v1/me answers, with how the request
// authenticated.
type Me struct {
	User
	Auth MeAuth `json:"auth" doc:"How the request authenticated, and what its credential allows: with a personal access token, its ID, its permissions, its projects and its expiry."`
	MFA  MeMFA  `json:"mfa" doc:"The user's MFA (LATER-05): whether it's on, and whether the master requires it."`
}

// MeMFA is the user's MFA, as GET /api/v1/me shows it.
type MeMFA struct {
	Enabled   bool       `json:"enabled" doc:"Whether the user has an authenticator app, so that each sign-in with a password or a link needs a code."`
	Required  bool       `json:"required" doc:"Whether this credential needs MFA on, as the master requires (MYLAB_MFA_REQUIRED): false for a session of single sign-on, which leaves MFA to its provider, and for a device login or a personal access token that such a session approved or created. A user of whom it's required and doesn't have it may only call GET /api/v1/me, enroll and sign out: everything else answers 403 mfa_enrollment_required."`
	EnabledAt *time.Time `json:"enabled_at" doc:"When the user turned MFA on, or null while it's off."`
}

// MeAuth is how a request authenticated (LATER-01).
type MeAuth struct {
	Method      string     `json:"method" enum:"session,pat" doc:"session, or pat for a personal access token."`
	TokenID     *string    `json:"token_id" doc:"The personal access token's ID, or null for a session."`
	Permissions []string   `json:"permissions" doc:"The permissions that the token may use, sorted, or null for a session, which may use all of the user's."`
	ProjectIDs  []string   `json:"project_ids" doc:"The projects in which the token works, sorted, or null for a session."`
	ExpiresAt   *time.Time `json:"expires_at" doc:"When the token expires, or null for a session."`
}

// MeAuthOf returns how the request whose principal is p authenticated.
func MeAuthOf(p request.Principal) MeAuth {
	a := MeAuth{Method: string(p.Method)}
	if t := p.Token; t != nil {
		a.TokenID, a.Permissions, a.ProjectIDs = &t.ID, t.Permissions, t.ProjectIDs
		a.ExpiresAt = new(t.ExpiresAt.UTC())
	}
	return a
}

type meOutput struct {
	Body Me
}

type updateMeInput struct {
	Body UpdateMeRequest
}

type listSessionsInput struct {
	api.ListParams
}

type listSessionsOutput struct {
	Body api.Page[OwnSession]
}

type sessionInput struct {
	SessionID string `path:"session_id" doc:"The session's ID."`
}

// RegisterAccount registers on a the operations of password sign-in, of
// the sessions, and of the caller's own account, which s serves. s is nil
// when a serves no requests, as for the OpenAPI document.
func RegisterAccount(a *api.API, s *auth.Service) {
	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "sign-in-with-password",
			Method:      http.MethodPost,
			Path:        SignInPath,
			Summary:     "Sign in with a password",
			Description: "Signs in with an email address and a password, and creates a session. The answer holds the " +
				"session's token, which authenticates the requests that send it as \"Authorization: Bearer <token>\". " +
				"A session ends when it's idle for MYLAB_SESSION_IDLE_TIMEOUT (7 days by default), " +
				"MYLAB_SESSION_MAX_AGE after it was created (30 days by default), when it's revoked, or when its user " +
				"is no longer active.\n\n" +
				"An unknown email address, a user without a password, a wrong password, a user who isn't active and a " +
				"locked account all get the same 401 invalid_credentials. Five wrong passwords for an account within " +
				"15 minutes lock it for the next 15 minutes, even for the right password. Each client IP address can " +
				"make 20 attempts a minute.\n\n" +
				"For a user with MFA on, the right password answers mfa_required, with the token of the sign-in's " +
				"second step and no session: POST /api/v1/auth/mfa finishes the sign-in with the user's code.",
			Tags:   []string{"Auth"},
			Errors: []int{http.StatusUnauthorized},
		},
		Permission: api.Public,
		RateLimits: []api.RateLimit{{Limit: SignInRateLimit, By: api.PerClientIP}},
	}, func(ctx context.Context, in *signInInput) (*signInOutput, error) {
		pw := secret.FromString(in.Body.Password)
		defer pw.Wipe()
		si, err := s.SignInWithPassword(ctx, in.Body.Email, pw)
		if err != nil {
			return nil, err
		}
		defer si.Wipe()
		return &signInOutput{Body: SignInResponseOf(si)}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "sign-out",
			Method:      http.MethodPost,
			Path:        SignOutPath,
			Summary:     "Sign out",
			Description: "Revokes the session of the request's token: the token then authenticates no one. A personal " +
				"access token gets a 403 session_required: revoke it instead.",
			Tags: []string{"Auth"},
		},
		Permission:          api.Authenticated,
		SessionOnly:         true,
		BeforeMFAEnrollment: true,
	}, func(ctx context.Context, _ *struct{}) (*struct{}, error) {
		if err := s.SignOut(ctx); err != nil {
			return nil, err
		}
		return &struct{}{}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "get-me",
			Method:      http.MethodGet,
			Path:        MePath,
			Summary:     "Get your account",
			Description: "Returns the signed-in user, and in auth how the request authenticated: with a personal " +
				"access token, what the token allows. A token may call it, to see what it may do. mfa says whether " +
				"the user has MFA on, and whether the master requires it.",
			Tags: []string{"Me"},
		},
		Permission:          api.Authenticated,
		BeforeMFAEnrollment: true,
	}, func(ctx context.Context, _ *struct{}) (*meOutput, error) {
		u, err := s.CurrentUser(ctx)
		if err != nil {
			return nil, err
		}
		p := request.FromContext(ctx).Principal
		since, err := s.MFAEnabledAt(ctx, u.ID)
		if err != nil {
			return nil, err
		}
		mfa := MeMFA{Enabled: since != nil, Required: s.MFARequired() && !p.MFADelegated}
		if since != nil {
			mfa.EnabledAt = new(since.UTC())
		}
		return &meOutput{Body: Me{User: UserOf(u), Auth: MeAuthOf(p), MFA: mfa}}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "update-me",
			Method:      http.MethodPatch,
			Path:        MePath,
			Summary:     "Update your account",
			Description: "Changes the signed-in user's display name, and returns the user. The other fields can't " +
				"change here.",
			Tags: []string{"Me"},
		},
		Permission:  api.Authenticated,
		SessionOnly: true,
	}, func(ctx context.Context, in *updateMeInput) (*userOutput, error) {
		u, err := s.UpdateCurrentUser(ctx, auth.AccountUpdate{DisplayName: in.Body.DisplayName})
		if err != nil {
			return nil, err
		}
		return &userOutput{Body: UserOf(u)}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "change-my-password",
			Method:      http.MethodPut,
			Path:        MyPasswordPath,
			Summary:     "Change your password",
			Description: "Changes the signed-in user's password, and revokes the user's other sessions: the request's " +
				"own goes on. Only the admin that setup created has a password: users who were invited get a 409 " +
				"no_password, and sign in with links.\n\n" +
				"A wrong current password is a 401 invalid_credentials, and counts towards the lockout of the " +
				"password sign-in: five wrong passwords for an account within 15 minutes lock it for the next 15 " +
				"minutes, during which the right password gets the same 401.",
			Tags:   []string{"Me"},
			Errors: []int{http.StatusConflict},
		},
		Permission:  api.Authenticated,
		SessionOnly: true,
	}, func(ctx context.Context, in *changePasswordInput) (*struct{}, error) {
		current, next := secret.FromString(in.Body.CurrentPassword), secret.FromString(in.Body.NewPassword)
		defer current.Wipe()
		defer next.Wipe()
		if err := s.ChangePassword(ctx, current, next); err != nil {
			return nil, err
		}
		return &struct{}{}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "list-my-sessions",
			Method:      http.MethodGet,
			Path:        MySessionsPath,
			Summary:     "List your sessions",
			Description: "Lists the signed-in user's live sessions, in the order of their creation. The one that the " +
				"request uses is current.",
			Tags: []string{"Me"},
		},
		Permission:  api.Authenticated,
		SessionOnly: true,
	}, func(ctx context.Context, in *listSessionsInput) (*listSessionsOutput, error) {
		after, err := in.After()
		if err != nil {
			return nil, err
		}
		sessions, err := s.ListOwnSessions(ctx, after, in.Limit+1)
		if err != nil {
			return nil, err
		}
		current := request.FromContext(ctx).Principal.SessionID
		items := make([]OwnSession, len(sessions))
		for i, se := range sessions {
			items[i] = OwnSession{Session: SessionOf(se), Current: se.ID == current}
		}
		return &listSessionsOutput{Body: api.NewPage(items, in.Limit, func(o OwnSession) string { return o.ID })}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "revoke-my-session",
			Method:      http.MethodDelete,
			Path:        MySessionsPath + "/{session_id}",
			Summary:     "Revoke one of your sessions",
			Description: "Revokes one of the signed-in user's sessions, possibly the request's own: its token then " +
				"authenticates no one. Another user's session is a 404 session_not_found, as is one that's revoked or " +
				"past its expires_at.",
			Tags:   []string{"Me"},
			Errors: []int{http.StatusNotFound},
		},
		Permission:  api.Authenticated,
		SessionOnly: true,
	}, func(ctx context.Context, in *sessionInput) (*struct{}, error) {
		if err := s.RevokeOwnSession(ctx, in.SessionID); err != nil {
			return nil, err
		}
		return &struct{}{}, nil
	})
}
