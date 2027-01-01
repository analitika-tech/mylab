package authapi

import (
	"context"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/analitika-tech/mylab/internal/master/api"
	"github.com/analitika-tech/mylab/internal/master/auth"
	"github.com/analitika-tech/mylab/internal/master/ratelimit"
	"github.com/analitika-tech/mylab/internal/platform/secret"
)

// The paths of the sign-in link operations.
const (
	// SignInLinksPath is the path of the requests for sign-in links.
	SignInLinksPath = api.BasePath + "/auth/sign-in-links"
	// RedeemSignInLinkPath is the path of the sign-in with a link.
	RedeemSignInLinkPath = SignInLinksPath + "/redeem"
)

// The rate limits of the sign-in link operations, per client IP address
// (DESIGN §6.3). auth.LinkEmailLimit limits the links of each email address
// too.
var (
	// LinkRequestRateLimit limits the requests for links.
	LinkRequestRateLimit = ratelimit.Limit{Count: 10, Per: time.Minute}
	// LinkRedeemRateLimit limits the sign-ins with a link.
	LinkRedeemRateLimit = ratelimit.Limit{Count: 20, Per: time.Minute}
)

// SignInLinkRequest is the body of POST /api/v1/auth/sign-in-links. The
// email address has no schema limits, so that every address gets the same
// answer.
type SignInLinkRequest struct {
	Email string `json:"email" doc:"The email address of the user to sign in." example:"ada@example.com"`
}

// SignInLinkRequested is the answer to a request for a sign-in link: empty,
// whatever happened.
type SignInLinkRequested struct{}

// RedeemSignInLinkRequest is the body of POST
// /api/v1/auth/sign-in-links/redeem. The token has no schema limits, so
// that huma's validation errors never quote it.
type RedeemSignInLinkRequest struct {
	Token string `json:"token" doc:"The sign-in link's token, mll_ and 52 characters: the link's #token= fragment, which the email also shows on its own line."`
}

type requestLinkInput struct {
	Body SignInLinkRequest
}

type requestLinkOutput struct {
	Body SignInLinkRequested
}

type redeemLinkInput struct {
	Body RedeemSignInLinkRequest
}

// RegisterSignInLinks registers on a the operations of sign-in links, which
// s serves. s is nil when a serves no requests, as for the OpenAPI
// document.
func RegisterSignInLinks(a *api.API, s *auth.SignInLinks) {
	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "request-sign-in-link",
			Method:      http.MethodPost,
			Path:        SignInLinksPath,
			Summary:     "Request a sign-in link",
			Description: "Emails a sign-in link to the active user who has the email address: " +
				"MYLAB_FRONTEND_URL/sign-in#token=<token>. The email also shows the token on its own line, for API " +
				"clients to redeem. The link works once, for 15 minutes, and a newer link of the user supersedes it.\n\n" +
				"The answer is the same 202 with an empty body whether or not the address is an active user's, and " +
				"whether or not an email is sent. Each email address gets at most 3 links within 15 minutes, and each " +
				"client IP address can make 10 requests a minute.\n\n" +
				"On a master without email, every request is a 409 email_not_configured, whatever the address.",
			Tags:          []string{"Auth"},
			DefaultStatus: http.StatusAccepted,
			Errors:        []int{http.StatusConflict},
		},
		Permission: api.Public,
		RateLimits: []api.RateLimit{{Limit: LinkRequestRateLimit, By: api.PerClientIP}},
	}, func(ctx context.Context, in *requestLinkInput) (*requestLinkOutput, error) {
		if err := s.Request(ctx, in.Body.Email); err != nil {
			return nil, err
		}
		return &requestLinkOutput{}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "redeem-sign-in-link",
			Method:      http.MethodPost,
			Path:        RedeemSignInLinkPath,
			Summary:     "Sign in with a sign-in link",
			Description: "Signs in with the token of a sign-in link, and creates a session, as a password sign-in " +
				"does. A token signs in once: a token that isn't a link's, or whose link is used, superseded by a " +
				"newer one or expired, or whose user isn't active, gets 401 invalid_or_expired_link. Each client IP " +
				"address can make 20 attempts a minute.\n\n" +
				"For a user with MFA on, the answer is mfa_required, with the token of the sign-in's second step and " +
				"no session, and the link is used up all the same: POST /api/v1/auth/mfa finishes the sign-in.",
			Tags:   []string{"Auth"},
			Errors: []int{http.StatusUnauthorized},
		},
		Permission: api.Public,
		RateLimits: []api.RateLimit{{Limit: LinkRedeemRateLimit, By: api.PerClientIP}},
	}, func(ctx context.Context, in *redeemLinkInput) (*signInOutput, error) {
		tok := secret.FromString(in.Body.Token)
		defer tok.Wipe()
		si, err := s.Redeem(ctx, tok)
		if err != nil {
			return nil, err
		}
		defer si.Wipe()
		return &signInOutput{Body: SignInResponseOf(si)}, nil
	})
}
