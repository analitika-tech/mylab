// Package invitesapi is the HTTP API of the invites (DESIGN §5, §6.3): their
// operations, which package invites serves.
package invitesapi

import (
	"context"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/analitika-tech/mylab/internal/master/api"
	"github.com/analitika-tech/mylab/internal/master/auth/authapi"
	"github.com/analitika-tech/mylab/internal/master/invites"
	"github.com/analitika-tech/mylab/internal/master/ratelimit"
	"github.com/analitika-tech/mylab/internal/master/rbac"
	"github.com/analitika-tech/mylab/internal/platform/secret"
)

// The paths of the operations.
const (
	// InvitesPath is the path of the invites.
	InvitesPath = api.BasePath + "/invites"
	// InvitePath is the path of an invite.
	InvitePath = InvitesPath + "/{invite_id}"
	// ResendInvitePath is the path of an invite's resend.
	ResendInvitePath = InvitePath + "/resend"
	// PreviewInvitePath is the path of the preview of an invite by its
	// token.
	PreviewInvitePath = InvitesPath + "/preview"
	// AcceptInvitePath is the path of the acceptance of an invite by its
	// token.
	AcceptInvitePath = InvitesPath + "/accept"
)

// TokenRateLimit limits the previews, and separately the acceptances, of
// invites, per client IP address.
var TokenRateLimit = ratelimit.Limit{Count: 20, Per: time.Minute}

// Invite is an invite as the API shows it. It never shows the token.
type Invite struct {
	ID          string         `json:"id" doc:"The invite's ID."`
	Email       string         `json:"email" doc:"The invitee's email address, trimmed and lowercased." example:"ada@example.com"`
	Status      invites.Status `json:"status" enum:"pending,accepted,revoked,expired" doc:"The invite's status: pending until it's accepted, revoked or expired. A pending invite past expires_at is expired."`
	Grants      []InviteGrant  `json:"grants" nullable:"false" doc:"The roles that the invite gives, while it's pending: an invite that isn't gives none. Those in projects that the signed-in user doesn't see are left out."`
	ExpiresAt   time.Time      `json:"expires_at" doc:"When the invite's current token stops working."`
	ResentCount int            `json:"resent_count" doc:"How many times the invite was resent."`
	CreatedAt   time.Time      `json:"created_at" doc:"When the invite was created."`
	CreatedBy   string         `json:"created_by" doc:"The ID of the user who created the invite."`
}

// InviteGrant is a role that an invite gives.
type InviteGrant struct {
	ProjectID   *string `json:"project_id" doc:"The project's ID, or null for a platform role."`
	ProjectName *string `json:"project_name" doc:"The project's name, or null for a platform role."`
	RoleID      string  `json:"role_id" doc:"The role's ID."`
	RoleName    string  `json:"role_name" doc:"The role's name."`
}

// InviteOf returns inv as the API shows it.
func InviteOf(inv invites.Invite) Invite {
	return Invite{
		ID:          inv.ID,
		Email:       inv.Email,
		Status:      inv.Status,
		Grants:      grantsOf(inv.Grants),
		ExpiresAt:   inv.ExpiresAt,
		ResentCount: inv.ResentCount,
		CreatedAt:   inv.CreatedAt,
		CreatedBy:   inv.CreatedBy,
	}
}

// grantsOf returns the grants as the API shows them.
func grantsOf(grants []invites.Grant) []InviteGrant {
	out := make([]InviteGrant, len(grants))
	for i, g := range grants {
		out[i] = InviteGrant{RoleID: g.RoleID, RoleName: g.RoleName}
		if g.ProjectID != "" {
			out[i].ProjectID, out[i].ProjectName = &g.ProjectID, &g.ProjectName
		}
	}
	return out
}

// CreateInviteRequest is the body of POST /api/v1/invites.
type CreateInviteRequest struct {
	Email  string               `json:"email" doc:"The invitee's email address." example:"ada@example.com"`
	Grants []InviteGrantRequest `json:"grants" nullable:"false" minItems:"1" maxItems:"100" doc:"The roles that the invite gives, each once: 1 to 100."`
}

// InviteGrantRequest is a role that an invite is to give.
type InviteGrantRequest struct {
	ProjectID *string `json:"project_id,omitempty" required:"false" nullable:"true" minLength:"1" doc:"The ID of the project in which the invite gives the role, which must be a project role. Leave it out, or null, for a platform role."`
	RoleID    string  `json:"role_id" minLength:"1" doc:"The role's ID."`
}

// PreviewInviteRequest is the body of POST /api/v1/invites/preview. The
// token has no schema limits, so that huma's validation errors never quote
// it.
type PreviewInviteRequest struct {
	Token string `json:"token" doc:"The invite's token, mli_ and 52 characters: the invite link's #token= fragment, which the email also shows on its own line."`
}

// InvitePreview is what the holder of an invite's token learns about it
// before they accept it.
type InvitePreview struct {
	Email              string               `json:"email" doc:"The invitee's email address, which the account will have." example:"ada@example.com"`
	InviterDisplayName string               `json:"inviter_display_name" doc:"The display name of the user who sent the invite." example:"Grace Hopper"`
	Grants             []InvitePreviewGrant `json:"grants" nullable:"false" doc:"The roles that the invite gives, if the inviter can still give them when it's accepted."`
	ExpiresAt          time.Time            `json:"expires_at" doc:"When the invite stops working."`
}

// InvitePreviewGrant is a role that an invite gives, as its preview shows it.
type InvitePreviewGrant struct {
	ProjectName *string `json:"project_name" doc:"The project's name, or null for a platform role."`
	RoleName    string  `json:"role_name" doc:"The role's name."`
}

// AcceptInviteRequest is the body of POST /api/v1/invites/accept. The token
// has no schema limits, so that huma's validation errors never quote it.
type AcceptInviteRequest struct {
	Token       string `json:"token" doc:"The invite's token, mli_ and 52 characters: the invite link's #token= fragment, which the email also shows on its own line."`
	DisplayName string `json:"display_name" doc:"The new user's display name, 1 to 100 characters." example:"Ada Lovelace"`
}

// AcceptInviteResponse is the answer to the acceptance of an invite: the
// new user's sign-in, as a password sign-in answers, and the grants that
// they didn't get.
type AcceptInviteResponse struct {
	Token         string          `json:"token" doc:"The session token, mls_ and 52 characters: send it as \"Authorization: Bearer <token>\". It's shown only here, since the master keeps only its hash."`
	Session       authapi.Session `json:"session" doc:"The new session."`
	User          authapi.User    `json:"user" doc:"The new user."`
	DroppedGrants []InviteGrant   `json:"dropped_grants" nullable:"false" doc:"The invite's roles that the user didn't get, since the inviter could no longer give them: they lack members.manage in the project, or a permission of the role, by now."`
}

type createInviteInput struct {
	Body CreateInviteRequest
}

type inviteOutput struct {
	Body Invite
}

type listInvitesInput struct {
	api.ListParams
	Status invites.Status `query:"status" enum:"pending,accepted,revoked,expired" doc:"Lists only the invites of the status. A pending invite past its expiry is expired."`
}

type listInvitesOutput struct {
	Body api.Page[Invite]
}

type inviteIDInput struct {
	InviteID string `path:"invite_id" doc:"The invite's ID."`
}

type previewInviteInput struct {
	Body PreviewInviteRequest
}

type previewInviteOutput struct {
	Body InvitePreview
}

type acceptInviteInput struct {
	Body AcceptInviteRequest
}

type acceptInviteOutput struct {
	Body AcceptInviteResponse
}

// RegisterInvites registers on a the operations of the invites, which s
// serves. s is nil when a serves no requests, as for the OpenAPI document.
func RegisterInvites(a *api.API, s *invites.Service) {
	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "create-invite",
			Method:      http.MethodPost,
			Path:        InvitesPath,
			Summary:     "Invite a user",
			Description: "Invites the email address with roles: project roles, each in a project, platform roles, or " +
				"both. The invite's email links to MYLAB_FRONTEND_URL/accept-invite#token=<token>, and shows the " +
				"token on its own line, for API clients. The token works once, for 7 days; the answer never shows " +
				"it.\n\n" +
				"The rules are those of granting the roles yourself. A project that you don't see is a 404 " +
				"project_not_found, and one in which you lack members.manage a 403 permission_denied. You must hold " +
				"every permission of each role, in its project or on the platform, or the invite is a 403 " +
				"escalation_denied, whose errors name those roles: so only an admin invites an admin. A role that " +
				"doesn't exist is a 404 role_not_found, and one of the wrong scope a 422 role_scope_mismatch.\n\n" +
				"An address of an existing user is a 409 user_exists, and one that has a pending invite a 409 " +
				"invite_pending: resend that one instead. On a master without email, every invite is a 409 " +
				"email_not_configured.",
			Tags:          []string{"Invites"},
			DefaultStatus: http.StatusCreated,
			Errors:        []int{http.StatusNotFound, http.StatusConflict},
		},
		Permission: string(rbac.UsersInvite),
	}, func(ctx context.Context, in *createInviteInput) (*inviteOutput, error) {
		specs := make([]invites.GrantSpec, len(in.Body.Grants))
		for i, g := range in.Body.Grants {
			specs[i] = invites.GrantSpec{RoleID: g.RoleID}
			if g.ProjectID != nil {
				specs[i].ProjectID = *g.ProjectID
			}
		}
		inv, err := s.Create(ctx, in.Body.Email, specs)
		if err != nil {
			return nil, err
		}
		return &inviteOutput{Body: InviteOf(inv)}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "list-invites",
			Method:      http.MethodGet,
			Path:        InvitesPath,
			Summary:     "List the invites",
			Description: "Lists the invites, of every status unless status is given, in the order of their IDs. An " +
				"invite's grants in projects that you don't see are left out.",
			Tags: []string{"Invites"},
		},
		Permission: string(rbac.UsersInvite),
	}, func(ctx context.Context, in *listInvitesInput) (*listInvitesOutput, error) {
		after, err := in.After()
		if err != nil {
			return nil, err
		}
		list, err := s.List(ctx, in.Status, after, in.Limit+1)
		if err != nil {
			return nil, err
		}
		items := make([]Invite, len(list))
		for i, inv := range list {
			items[i] = InviteOf(inv)
		}
		return &listInvitesOutput{Body: api.NewPage(items, in.Limit, func(inv Invite) string { return inv.ID })}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "revoke-invite",
			Method:      http.MethodDelete,
			Path:        InvitePath,
			Summary:     "Revoke an invite",
			Description: "Revokes the pending invite, so that its token no longer works. An invite that isn't " +
				"pending, since it was accepted, revoked or expired, is a 409 invite_not_pending.",
			Tags:   []string{"Invites"},
			Errors: []int{http.StatusNotFound, http.StatusConflict},
		},
		Permission: string(rbac.UsersInvite),
	}, func(ctx context.Context, in *inviteIDInput) (*struct{}, error) {
		if err := s.Revoke(ctx, in.InviteID); err != nil {
			return nil, err
		}
		return &struct{}{}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "resend-invite",
			Method:      http.MethodPost,
			Path:        ResendInvitePath,
			Summary:     "Resend an invite",
			Description: "Emails the pending invite again, with a new token that works for 7 days from now: the old " +
				"token stops working. An invite that isn't pending is a 409 invite_not_pending. Each invite is " +
				"resent at most 5 times a day: then the answer is a 429 rate_limited, with Retry-After. On a master " +
				"without email, it's a 409 email_not_configured, and the old token keeps working.",
			Tags:   []string{"Invites"},
			Errors: []int{http.StatusNotFound, http.StatusConflict, http.StatusTooManyRequests},
		},
		Permission: string(rbac.UsersInvite),
	}, func(ctx context.Context, in *inviteIDInput) (*inviteOutput, error) {
		inv, err := s.Resend(ctx, in.InviteID)
		if err != nil {
			return nil, err
		}
		return &inviteOutput{Body: InviteOf(inv)}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "preview-invite",
			Method:      http.MethodPost,
			Path:        PreviewInvitePath,
			Summary:     "Preview an invite",
			Description: "Shows the invite whose token this is, before it's accepted. A token that isn't a pending " +
				"invite's, or one that a resend replaced, or whose invite expired, or whose inviter isn't active, " +
				"gets 401 invalid_or_expired_invite. Each client IP address can make 20 previews a minute.",
			Tags:   []string{"Invites"},
			Errors: []int{http.StatusUnauthorized},
		},
		Permission: api.Public,
		RateLimits: []api.RateLimit{{Limit: TokenRateLimit, By: api.PerClientIP}},
	}, func(ctx context.Context, in *previewInviteInput) (*previewInviteOutput, error) {
		tok := secret.FromString(in.Body.Token)
		defer tok.Wipe()
		p, err := s.Preview(ctx, tok)
		if err != nil {
			return nil, err
		}
		grants := make([]InvitePreviewGrant, len(p.Grants))
		for i, g := range p.Grants {
			grants[i] = InvitePreviewGrant{RoleName: g.RoleName}
			if g.ProjectID != "" {
				grants[i].ProjectName = &g.ProjectName
			}
		}
		return &previewInviteOutput{Body: InvitePreview{
			Email:              p.Email,
			InviterDisplayName: p.InviterDisplayName,
			Grants:             grants,
			ExpiresAt:          p.ExpiresAt,
		}}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "accept-invite",
			Method:      http.MethodPost,
			Path:        AcceptInvitePath,
			Summary:     "Accept an invite",
			Description: "Accepts the invite whose token this is: creates the account, active and without a " +
				"password, gives it the invite's roles, and signs in, with a session of the method invite, as a " +
				"password sign-in does. The new user signs in again with sign-in links, or sets a password.\n\n" +
				"Each role is checked again against the inviter's permissions as they are now: the roles that the " +
				"inviter can no longer give are left out, and listed in dropped_grants.\n\n" +
				"An invite is accepted once. A token that isn't a pending invite's, or one that a resend replaced, " +
				"or whose invite expired, or whose inviter isn't active, gets 401 invalid_or_expired_invite. An " +
				"address that a user has by now is a 409 user_exists. Each client IP address can make 20 attempts a " +
				"minute.",
			Tags:   []string{"Invites"},
			Errors: []int{http.StatusUnauthorized, http.StatusConflict},
		},
		Permission: api.Public,
		RateLimits: []api.RateLimit{{Limit: TokenRateLimit, By: api.PerClientIP}},
	}, func(ctx context.Context, in *acceptInviteInput) (*acceptInviteOutput, error) {
		tok := secret.FromString(in.Body.Token)
		defer tok.Wipe()
		acc, err := s.Accept(ctx, tok, in.Body.DisplayName)
		if err != nil {
			return nil, err
		}
		defer acc.Token.Wipe()
		return &acceptInviteOutput{Body: AcceptInviteResponse{
			Token:         string(acc.Token.Reveal()),
			Session:       authapi.SessionOf(acc.Session),
			User:          authapi.UserOf(acc.User),
			DroppedGrants: grantsOf(acc.Dropped),
		}}, nil
	})
}
