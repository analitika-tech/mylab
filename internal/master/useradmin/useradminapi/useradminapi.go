// Package useradminapi is the HTTP API of user administration (DESIGN §5,
// §6.3, §7.3): its operations, which package useradmin serves.
package useradminapi

import (
	"context"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/analitika-tech/mylab/internal/master/api"
	"github.com/analitika-tech/mylab/internal/master/auth/authapi"
	"github.com/analitika-tech/mylab/internal/master/oidc/oidcapi"
	"github.com/analitika-tech/mylab/internal/master/pats/patsapi"
	"github.com/analitika-tech/mylab/internal/master/rbac"
	"github.com/analitika-tech/mylab/internal/master/useradmin"
	"github.com/analitika-tech/mylab/internal/master/users"
)

// The paths of the operations.
const (
	// UsersPath is the path of the users.
	UsersPath = api.BasePath + "/users"
	// UserPath is the path of a user.
	UserPath = UsersPath + "/{user_id}"
	// PlatformRolesPath is the path of a user's platform roles.
	PlatformRolesPath = UserPath + "/platform-roles"
	// SessionsPath is the path of a user's sessions.
	SessionsPath = UserPath + "/sessions"
	// TokensPath is the path of a user's personal access tokens.
	TokensPath = UserPath + "/tokens"
	// MFAPath is the path of a user's MFA (LATER-05).
	MFAPath = UserPath + "/mfa"
	// TokenPath is the path of one of them.
	TokenPath = TokensPath + "/{token_id}"
	// OIDCLinksPath is the path of a user's links to OpenID Connect
	// providers (LATER-06), and OIDCLinkPath the path of one of them.
	OIDCLinksPath = UserPath + "/oidc-links"
	OIDCLinkPath  = OIDCLinksPath + "/{link_id}"
)

type userLinksOutput struct {
	Body api.Page[oidcapi.OIDCLink]
}

type userLinkInput struct {
	UserID string `path:"user_id" doc:"The user's ID."`
	LinkID string `path:"link_id" doc:"The link's ID."`
}

// ManagedUser is a user as user administration shows them: never their
// password hash, only whether they have a password.
type ManagedUser struct {
	authapi.User
	PlatformRoles []UserRole `json:"platform_roles" nullable:"false" doc:"The platform roles that the user holds, sorted by name."`
	MFAEnabled    bool       `json:"mfa_enabled" doc:"Whether the user has MFA on: an authenticator app, whose code each sign-in with a password or a link needs."`
}

// ManagedUserDetail is a user as user administration shows one, with the
// projects in which they hold roles.
type ManagedUserDetail struct {
	ManagedUser
	Projects []UserProject `json:"projects" nullable:"false" doc:"The projects in which the user holds roles, and which the signed-in user sees, sorted by name, with those roles."`
}

// UserRole is a role that a user holds.
type UserRole struct {
	ID   string `json:"id" doc:"The role's ID."`
	Name string `json:"name" doc:"The role's name."`
}

// UserProject is a project in which a user holds roles.
type UserProject struct {
	ProjectID   string     `json:"project_id" doc:"The project's ID."`
	ProjectName string     `json:"project_name" doc:"The project's name."`
	Roles       []UserRole `json:"roles" nullable:"false" doc:"The roles that the user holds in the project, sorted by name."`
}

// ManagedUserOf returns u as the API shows them in a list: without their
// projects.
func ManagedUserOf(u useradmin.User) ManagedUser {
	return ManagedUser{User: authapi.UserOf(u.User), PlatformRoles: rolesOf(u.PlatformRoles), MFAEnabled: u.MFAEnabled}
}

// ManagedUserDetailOf returns u as the API shows one user.
func ManagedUserDetailOf(u useradmin.User) ManagedUserDetail {
	projects := make([]UserProject, len(u.Projects))
	for i, p := range u.Projects {
		projects[i] = UserProject{ProjectID: p.ID, ProjectName: p.Name, Roles: rolesOf(p.Roles)}
	}
	return ManagedUserDetail{ManagedUser: ManagedUserOf(u), Projects: projects}
}

// rolesOf returns the roles as the API shows them.
func rolesOf(roles []useradmin.Role) []UserRole {
	out := make([]UserRole, len(roles))
	for i, r := range roles {
		out[i] = UserRole(r)
	}
	return out
}

// UpdateUserRequest is the body of PATCH /api/v1/users/{user_id}: the
// fields that it has change.
type UpdateUserRequest struct {
	Status      *users.Status `json:"status,omitempty" required:"false" enum:"active,disabled" doc:"The new status: active enables the user, and disabled disables them, which revokes their sessions and their sign-in links. DELETE removes a user."`
	DisplayName *string       `json:"display_name,omitempty" required:"false" doc:"The new display name, 1 to 100 characters." example:"Ada Lovelace"`
}

// SetPlatformRolesRequest is the body of PUT
// /api/v1/users/{user_id}/platform-roles.
type SetPlatformRolesRequest struct {
	RoleIDs []string `json:"role_ids" nullable:"false" maxItems:"100" uniqueItems:"true" doc:"The IDs of the platform roles that the user holds from now on, each once: up to 100, or none, which takes every platform role away. A project role is a 422 role_scope_mismatch, and an ID that isn't a role's a 404 role_not_found."`
}

type listUsersInput struct {
	api.ListParams
	Status users.Status `query:"status" enum:"active,disabled,removed" doc:"Lists only the users of the status."`
	Q      string       `query:"q" maxLength:"254" doc:"Lists only the users whose email address starts with it, ignoring case."`
}

type listUsersOutput struct {
	Body api.Page[ManagedUser]
}

type userIDInput struct {
	UserID string `path:"user_id" doc:"The user's ID."`
}

type userTokensInput struct {
	UserID string `path:"user_id" doc:"The user's ID."`
	api.ListParams
}

type userTokensOutput struct {
	Body api.Page[patsapi.Token]
}

type userTokenInput struct {
	UserID  string `path:"user_id" doc:"The user's ID."`
	TokenID string `path:"token_id" doc:"The token's ID."`
}

type userOutput struct {
	Body ManagedUserDetail
}

// ManagedUserWithNotes is a user as their get shows them: with the platform notes that reference them (NOTE-03).
type ManagedUserWithNotes struct {
	ManagedUserDetail
	api.Notes
}

type managedUserWithNotesOutput struct {
	Body ManagedUserWithNotes
}

type updateUserInput struct {
	UserID string `path:"user_id" doc:"The user's ID."`
	Body   UpdateUserRequest
}

type setPlatformRolesInput struct {
	UserID string `path:"user_id" doc:"The user's ID."`
	Body   SetPlatformRolesRequest
}

// rules is what the descriptions of the changes say about their rules.
const rules = "You must hold every platform permission that the user holds, or the change is a 403 " +
	"escalation_denied, whose errors name the user's roles at fault: so only an admin changes an admin. A user " +
	"who doesn't exist is a 404 user_not_found."

// RegisterUsers registers on a the operations of user administration,
// which s serves. s is nil when a serves no requests, as for the OpenAPI
// document.
func RegisterUsers(a *api.API, s *useradmin.Service) {
	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "list-users",
			Method:      http.MethodGet,
			Path:        UsersPath,
			Summary:     "List the users",
			Description: "Lists the users, removed ones included, of every status unless status is given, in the " +
				"order of their IDs, with their platform roles.",
			Tags: []string{"Users"},
		},
		Permission: string(rbac.UsersRead),
	}, func(ctx context.Context, in *listUsersInput) (*listUsersOutput, error) {
		after, err := in.After()
		if err != nil {
			return nil, err
		}
		list, err := s.List(ctx, useradmin.Filter{Status: in.Status, Email: in.Q}, after, in.Limit+1)
		if err != nil {
			return nil, err
		}
		items := make([]ManagedUser, len(list))
		for i, u := range list {
			items[i] = ManagedUserOf(u)
		}
		return &listUsersOutput{Body: api.NewPage(items, in.Limit, func(u ManagedUser) string { return u.ID })}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "get-user",
			Method:      http.MethodGet,
			Path:        UserPath,
			Summary:     "Get a user",
			Description: "Returns the user, removed or not, with their platform roles, the projects in which they " +
				"hold roles, with those roles, only the projects that you see, and the platform notes that reference " +
				"them, for those who read them.",
			Tags:   []string{"Users"},
			Errors: []int{http.StatusNotFound},
		},
		Permission: string(rbac.UsersRead),
	}, func(ctx context.Context, in *userIDInput) (*managedUserWithNotesOutput, error) {
		u, err := s.Get(ctx, in.UserID)
		if err != nil {
			return nil, err
		}
		linked, err := a.LinkedNotes(ctx, "", useradmin.TargetType, u.ID)
		if err != nil {
			return nil, err
		}
		return &managedUserWithNotesOutput{Body: ManagedUserWithNotes{ManagedUserDetail: ManagedUserDetailOf(u), Notes: linked}}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "update-user",
			Method:      http.MethodPatch,
			Path:        UserPath,
			Summary:     "Update a user",
			Description: "Enables or disables the user, or changes their display name. Disabling a user revokes " +
				"their sessions, and their sign-in links: their next request is a 401. Disabling the last active " +
				"admin is a 409 last_admin, and disabling yourself a 409 cannot_modify_self. A removed user can't " +
				"change: 409 user_removed. " + rules,
			Tags:   []string{"Users"},
			Errors: []int{http.StatusNotFound, http.StatusConflict},
		},
		Permission: string(rbac.UsersManage),
	}, func(ctx context.Context, in *updateUserInput) (*userOutput, error) {
		u, err := s.Update(ctx, in.UserID, useradmin.Update{Status: in.Body.Status, DisplayName: in.Body.DisplayName})
		if err != nil {
			return nil, err
		}
		return &userOutput{Body: ManagedUserDetailOf(u)}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "remove-user",
			Method:      http.MethodDelete,
			Path:        UserPath,
			Summary:     "Remove a user",
			Description: "Removes the user for good: revokes their platform and project roles, their sessions and " +
				"their sign-in links. The user is kept, as removed, for what names them, such as the projects that " +
				"they created, and their email address is free for a new invite. Removing the last active admin is " +
				"a 409 last_admin, and removing yourself a 409 cannot_modify_self. Removing the last owner of " +
				"projects is a 409 last_owner, whose errors name, by ID, those of the projects that you see: make " +
				"another user an owner first. A removed user is a 409 user_removed. " + rules,
			Tags:   []string{"Users"},
			Errors: []int{http.StatusNotFound, http.StatusConflict},
		},
		Permission: string(rbac.UsersManage),
	}, func(ctx context.Context, in *userIDInput) (*struct{}, error) {
		if err := s.Remove(ctx, in.UserID); err != nil {
			return nil, err
		}
		return &struct{}{}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "set-platform-roles",
			Method:      http.MethodPut,
			Path:        PlatformRolesPath,
			Summary:     "Set a user's platform roles",
			Description: "Sets the platform roles that the user holds. You must also hold every permission of each " +
				"role that the change grants, or it's a 403 escalation_denied. Taking admin from the last active " +
				"admin is a 409 last_admin, and a removed user is a 409 user_removed. " + rules + " The change " +
				"applies from the user's next request.",
			Tags:   []string{"Users"},
			Errors: []int{http.StatusNotFound, http.StatusConflict},
		},
		Permission: string(rbac.UsersManage),
	}, func(ctx context.Context, in *setPlatformRolesInput) (*userOutput, error) {
		u, err := s.SetPlatformRoles(ctx, in.UserID, in.Body.RoleIDs)
		if err != nil {
			return nil, err
		}
		return &userOutput{Body: ManagedUserDetailOf(u)}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "revoke-user-sessions",
			Method:      http.MethodDelete,
			Path:        SessionsPath,
			Summary:     "Revoke a user's sessions",
			Description: "Revokes all the user's sessions, yours included when you're the user: each of their " +
				"tokens stops working. " + rules,
			Tags:   []string{"Users"},
			Errors: []int{http.StatusNotFound},
		},
		Permission: string(rbac.UsersManage),
	}, func(ctx context.Context, in *userIDInput) (*struct{}, error) {
		if err := s.RevokeSessions(ctx, in.UserID); err != nil {
			return nil, err
		}
		return &struct{}{}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "reset-user-mfa",
			Method:      http.MethodDelete,
			Path:        MFAPath,
			Summary:     "Reset a user's MFA",
			Description: "Turns off the MFA of a user who lost their authenticator app and their recovery codes: they " +
				"sign in without a code again, and are emailed. If MFA is required, they enroll again at their next " +
				"sign-in. Your own is a 409 cannot_modify_self: turn it off with a code. A removed user is a 409 " +
				"user_removed, and a user without MFA on a 409 mfa_not_enabled. " + rules,
			Tags:   []string{"Users"},
			Errors: []int{http.StatusNotFound, http.StatusConflict},
		},
		Permission: string(rbac.UsersManage),
	}, func(ctx context.Context, in *userIDInput) (*struct{}, error) {
		if err := s.ResetMFA(ctx, in.UserID); err != nil {
			return nil, err
		}
		return &struct{}{}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "list-user-tokens",
			Method:      http.MethodGet,
			Path:        TokensPath,
			Summary:     "List a user's personal access tokens",
			Description: "Lists the user's personal access tokens, removed users' included, in the order of their " +
				"creation: the active ones, and those that were revoked or expired in the last 30 days. No answer " +
				"holds a token. A user who doesn't exist is a 404 user_not_found.",
			Tags:   []string{"Users"},
			Errors: []int{http.StatusNotFound},
		},
		Permission: string(rbac.UsersRead),
	}, func(ctx context.Context, in *userTokensInput) (*userTokensOutput, error) {
		after, err := in.After()
		if err != nil {
			return nil, err
		}
		tokens, err := s.ListTokens(ctx, in.UserID, after, in.Limit+1)
		if err != nil {
			return nil, err
		}
		items := make([]patsapi.Token, len(tokens))
		for i, t := range tokens {
			items[i] = patsapi.TokenOf(t)
		}
		return &userTokensOutput{Body: api.NewPage(items, in.Limit, func(t patsapi.Token) string { return t.ID })}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "revoke-user-token",
			Method:      http.MethodDelete,
			Path:        TokenPath,
			Summary:     "Revoke a user's personal access token",
			Description: "Revokes one of the user's personal access tokens: from the next request on, it gets a 401, " +
				"and the streams that it opened end within a minute. A token that isn't the user's, or that's revoked " +
				"or expired already, is a 404 token_not_found. " + rules,
			Tags:   []string{"Users"},
			Errors: []int{http.StatusNotFound},
		},
		Permission: string(rbac.UsersManage),
	}, func(ctx context.Context, in *userTokenInput) (*struct{}, error) {
		if err := s.RevokeToken(ctx, in.UserID, in.TokenID); err != nil {
			return nil, err
		}
		return &struct{}{}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "list-user-oidc-links",
			Method:      http.MethodGet,
			Path:        OIDCLinksPath,
			Summary:     "List a user's single sign-on links",
			Description: "Lists the accounts at OpenID Connect providers that sign the user in, in the order of their " +
				"creation: at most one at each provider. A user who doesn't exist is a 404 user_not_found.",
			Tags:   []string{"Users"},
			Errors: []int{http.StatusNotFound},
		},
		Permission: string(rbac.UsersRead),
	}, func(ctx context.Context, in *userTokensInput) (*userLinksOutput, error) {
		after, err := in.After()
		if err != nil {
			return nil, err
		}
		links, err := s.ListOIDCLinks(ctx, in.UserID, after, in.Limit+1)
		if err != nil {
			return nil, err
		}
		items := make([]oidcapi.OIDCLink, len(links))
		for i, l := range links {
			items[i] = oidcapi.LinkOf(l)
		}
		return &userLinksOutput{Body: api.NewPage(items, in.Limit, func(l oidcapi.OIDCLink) string { return l.ID })}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "delete-user-oidc-link",
			Method:      http.MethodDelete,
			Path:        OIDCLinkPath,
			Summary:     "Unlink a user from a provider",
			Description: "Deletes the link between the user and an account at an OpenID Connect provider. The next " +
				"account at the provider that signs in with the user's verified email address is linked in its place: " +
				"to keep the user out, disable them. Their sessions through that provider end; the others, " +
				"those of device logins and personal access tokens go on. A link that isn't the user's is a 404 " +
				"oidc_link_not_found. " + rules,
			Tags:   []string{"Users"},
			Errors: []int{http.StatusNotFound},
		},
		Permission: string(rbac.UsersManage),
	}, func(ctx context.Context, in *userLinkInput) (*struct{}, error) {
		if err := s.UnlinkOIDC(ctx, in.UserID, in.LinkID); err != nil {
			return nil, err
		}
		return &struct{}{}, nil
	})
}
