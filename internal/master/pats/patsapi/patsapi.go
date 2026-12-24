// Package patsapi is the HTTP API of package pats (DESIGN §6.3, LATER-01):
// the caller's own personal access tokens, under /api/v1/me/tokens, which
// only a session may call. The user administration serves an admin's view
// of anyone's (package useradminapi), with this package's view of a token,
// Token, which never shows the token after the answer that created it.
package patsapi

import (
	"context"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/analitika-tech/mylab/internal/master/api"
	"github.com/analitika-tech/mylab/internal/master/pats"
)

// The paths of the caller's tokens.
const (
	// MyTokensPath is the path of the caller's tokens.
	MyTokensPath = api.BasePath + "/me/tokens"
	// MyTokenPath is the path of one of them.
	MyTokenPath = MyTokensPath + "/{token_id}"
)

// Token is a personal access token as the API shows it: never the token
// itself, which only the answer that creates it shows.
type Token struct {
	ID            string     `json:"id" doc:"The token's ID."`
	Name          string     `json:"name" doc:"What its user calls it, unique among their active tokens." example:"ci"`
	Permissions   []string   `json:"permissions" nullable:"false" doc:"The project permissions of the catalog that the token may use, sorted: on each request, it may do only what both these and its user's permissions at the time allow, in its projects." example:"[\"servers.read\"]"`
	ProjectIDs    []string   `json:"project_ids" nullable:"false" doc:"The projects in which the token works, sorted. Every other project is a 404 for it, and missing from lists, and nothing of the platform's own is visible to it."`
	ExpiresAt     time.Time  `json:"expires_at" doc:"When the token expires: from then on, it gets 401 token_expired."`
	Status        string     `json:"status" enum:"active,expired,revoked" doc:"active until it expires or is revoked."`
	CreatedAt     time.Time  `json:"created_at" doc:"When it was created."`
	LastUsedAt    *time.Time `json:"last_used_at" doc:"When a request last used it, written at most once a minute, or null before its first use."`
	LastUsedIP    *string    `json:"last_used_ip" doc:"The client IP address of that request, or null."`
	RevokedAt     *time.Time `json:"revoked_at" doc:"When it was revoked, or null."`
	RevokedReason *string    `json:"revoked_reason" enum:"revoked_by_user,revoked_by_admin,user_disabled,user_removed" doc:"Why it was revoked: by its user, by an admin, or because its user was disabled or removed; or null."`
	RevokedBy     *string    `json:"revoked_by" doc:"The ID of the user who revoked it, or who disabled or removed its user, or null."`
}

// TokenOf returns t as the API shows it.
func TokenOf(t pats.Token) Token {
	out := Token{
		ID: t.ID, Name: t.Name, Permissions: t.Permissions, ProjectIDs: t.ProjectIDs,
		ExpiresAt: t.ExpiresAt.UTC(), Status: string(t.Status), CreatedAt: t.CreatedAt.UTC(),
		LastUsedIP: orNull(t.LastUsedIP), RevokedReason: orNull(string(t.RevokedReason)), RevokedBy: orNull(t.RevokedBy),
	}
	if out.Permissions == nil {
		out.Permissions = []string{}
	}
	if out.ProjectIDs == nil {
		out.ProjectIDs = []string{}
	}
	if !t.LastUsedAt.IsZero() {
		out.LastUsedAt = new(t.LastUsedAt.UTC())
	}
	if !t.RevokedAt.IsZero() {
		out.RevokedAt = new(t.RevokedAt.UTC())
	}
	return out
}

// orNull returns a pointer to s, or nil for "".
func orNull(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// CreateTokenRequest is the body of POST /api/v1/me/tokens.
type CreateTokenRequest struct {
	Name        string    `json:"name" minLength:"1" maxLength:"400" doc:"What you call it: 1 to 100 characters, unique among your active tokens." example:"ci"`
	Permissions []string  `json:"permissions" nullable:"false" minItems:"1" maxItems:"200" doc:"The project permissions of the catalog that the token may use: at least one, each of which you hold in each of project_ids now. A platform permission is a 422 token_permission_not_allowed: a token works per project. There's no wildcard." example:"[\"servers.read\"]"`
	ProjectIDs  []string  `json:"project_ids,omitempty" required:"false" maxItems:"100" doc:"Required: the projects in which the token works, 1 to 100, which you must see. Without it, or with a project that you don't see, it's a 422 token_project_invalid."`
	ExpiresAt   time.Time `json:"expires_at" doc:"When the token expires: 1 to 366 days from now. No token lives forever."`
}

// CreatedToken is the answer of POST /api/v1/me/tokens: the token, which
// only it shows, and what the token is.
type CreatedToken struct {
	Secret string `json:"token" doc:"The token, mlp_ and 52 characters: send it as \"Authorization: Bearer <token>\". It's shown only here, since the master keeps only its hash."`
	Token
}

type createInput struct {
	Body CreateTokenRequest
}

type createOutput struct {
	Body CreatedToken
}

type listInput struct {
	api.ListParams
}

type listOutput struct {
	Body api.Page[Token]
}

type tokenInput struct {
	TokenID string `path:"token_id" doc:"The token's ID."`
}

type tokenOutput struct {
	Body Token
}

// sessionOnly is what the descriptions of the operations say about
// tokens.
const sessionOnly = "Only a session may call it: a personal access token gets a 403 session_required."

// RegisterTokens registers on a the operations of the caller's tokens,
// which s serves. s is nil when a serves no requests, as for the OpenAPI
// document.
func RegisterTokens(a *api.API, s *pats.Service) {
	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "list-my-tokens",
			Method:      http.MethodGet,
			Path:        MyTokensPath,
			Summary:     "List your personal access tokens",
			Description: "Lists your personal access tokens, in the order of their creation: the active ones, and those " +
				"that were revoked or expired in the last 30 days. No answer but the creation's holds a token. " + sessionOnly,
			Tags: []string{"Me"},
		},
		Permission:  api.Authenticated,
		SessionOnly: true,
	}, func(ctx context.Context, in *listInput) (*listOutput, error) {
		after, err := in.After()
		if err != nil {
			return nil, err
		}
		tokens, err := s.ListOwn(ctx, after, in.Limit+1)
		if err != nil {
			return nil, err
		}
		items := make([]Token, len(tokens))
		for i, t := range tokens {
			items[i] = TokenOf(t)
		}
		return &listOutput{Body: api.NewPage(items, in.Limit, func(t Token) string { return t.ID })}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID:   "create-my-token",
			Method:        http.MethodPost,
			Path:          MyTokensPath,
			Summary:       "Create a personal access token",
			DefaultStatus: http.StatusCreated,
			Description: "Creates a personal access token, which authenticates requests as you, as a session does: " +
				"\"Authorization: Bearer mlp_…\". A token works per project: on each request, it may do only what both " +
				"its project permissions and yours at the time allow, and only in its projects: every other project is " +
				"a 404 for it. It can't call the operations that manage your account, which are session-only. Once " +
				"it's revoked or expired, it does nothing more: the git bindings, alert checks and webhooks that it set " +
				"up stop, and its join tokens are revoked.\n\n" +
				"The answer holds the token, which no other answer shows: the master keeps only its hash. A platform " +
				"permission is a 422 token_permission_not_allowed, and a permission that you don't hold in each of its " +
				"projects a 422 token_permission_not_held, which name each; no projects, or one that you don't see, " +
				"is a 422 token_project_invalid. A name that one of your active tokens has is a 409 " +
				"token_name_taken, and a 51st active token a 422 token_limit_reached. Seven days before it expires, " +
				"you get an email. " + sessionOnly,
			Tags:   []string{"Me"},
			Errors: []int{http.StatusConflict},
		},
		Permission:  api.Authenticated,
		SessionOnly: true,
	}, func(ctx context.Context, in *createInput) (*createOutput, error) {
		nt := pats.NewToken{Name: in.Body.Name, Permissions: in.Body.Permissions, ProjectIDs: in.Body.ProjectIDs,
			ExpiresAt: in.Body.ExpiresAt}
		tok, t, err := s.Create(ctx, nt)
		if err != nil {
			return nil, err
		}
		defer tok.Wipe()
		return &createOutput{Body: CreatedToken{Secret: string(tok.Reveal()), Token: TokenOf(t)}}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "get-my-token",
			Method:      http.MethodGet,
			Path:        MyTokenPath,
			Summary:     "Get one of your personal access tokens",
			Description: "Returns one of your tokens, never the token itself. Another user's is a 404 token_not_found, " +
				"as is one that ended more than 30 days ago. " + sessionOnly,
			Tags:   []string{"Me"},
			Errors: []int{http.StatusNotFound},
		},
		Permission:  api.Authenticated,
		SessionOnly: true,
	}, func(ctx context.Context, in *tokenInput) (*tokenOutput, error) {
		t, err := s.GetOwn(ctx, in.TokenID)
		if err != nil {
			return nil, err
		}
		return &tokenOutput{Body: TokenOf(t)}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "revoke-my-token",
			Method:      http.MethodDelete,
			Path:        MyTokenPath,
			Summary:     "Revoke one of your personal access tokens",
			Description: "Revokes one of your tokens: from the next request on, it gets a 401, and the streams that it " +
				"opened end within a minute. The runs and deployments that it started go on. Another user's token is a " +
				"404 token_not_found, as is one that's revoked or expired already. " + sessionOnly,
			Tags:   []string{"Me"},
			Errors: []int{http.StatusNotFound},
		},
		Permission:  api.Authenticated,
		SessionOnly: true,
	}, func(ctx context.Context, in *tokenInput) (*struct{}, error) {
		if err := s.RevokeOwn(ctx, in.TokenID); err != nil {
			return nil, err
		}
		return &struct{}{}, nil
	})
}
