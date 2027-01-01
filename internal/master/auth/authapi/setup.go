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

// SetupAdminPath is the path of the operation that creates the first admin.
const SetupAdminPath = api.BasePath + "/setup/admin"

// SetupRateLimit limits the requests to create the first admin, per client
// IP address.
var SetupRateLimit = ratelimit.Limit{Count: 5, Per: time.Minute}

// SetupStatus is the answer of GET /api/v1/setup.
type SetupStatus struct {
	Open bool `json:"open" doc:"Whether setup is open: true until the first admin is created."`
	// EmailConfigured is public, since the sign-in page needs it.
	EmailConfigured bool `json:"email_configured" doc:"Whether the master can send email. Without it, invites, sign-in links and notification rules by email are a 409 email_not_configured."`
}

type getSetupOutput struct {
	Body SetupStatus
}

// CreateAdminRequest is the body of POST /api/v1/setup/admin. The setup
// token and the password have no schema limits, so that huma's validation
// errors never quote them: the service checks them.
type CreateAdminRequest struct {
	SetupToken  string `json:"setup_token" doc:"The setup token: the one that MYLAB_SETUP_TOKEN configures, or else the one that the master logged at startup."`
	Email       string `json:"email" doc:"The admin's email address." example:"admin@example.com"`
	DisplayName string `json:"display_name" doc:"The admin's name, 1 to 100 characters." example:"Ada Lovelace"`
	Password    string `json:"password" doc:"The admin's password: 12 to 128 characters, not only whitespace."`
}

type createAdminInput struct {
	Body CreateAdminRequest
}

type createAdminOutput struct {
	Body User
}

// RegisterSetup registers the setup operations on a, which s serves, on a
// master that has email set up or not. s is nil when a serves no requests, as
// for the OpenAPI document.
func RegisterSetup(a *api.API, s *auth.Setup, emailConfigured bool) {
	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "get-setup",
			Method:      http.MethodGet,
			Path:        api.BasePath + "/setup",
			Summary:     "Check whether setup is open",
			Description: "Answers whether setup is open: whether POST " + SetupAdminPath + " can create the first admin. " +
				"Setup is open until it does. It also answers whether email is set up, which a sign-in page needs to know.",
			Tags: []string{"Setup"},
		},
		Permission: api.Public,
	}, func(ctx context.Context, _ *struct{}) (*getSetupOutput, error) {
		open, err := s.IsOpen(ctx)
		if err != nil {
			return nil, err
		}
		return &getSetupOutput{Body: SetupStatus{Open: open, EmailConfigured: emailConfigured}}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "create-setup-admin",
			Method:      http.MethodPost,
			Path:        SetupAdminPath,
			Summary:     "Create the first admin",
			Description: "Creates the first admin, an active user with a password who holds the admin role, " +
				"for whoever holds the setup token: the one that MYLAB_SETUP_TOKEN configures, or else the one " +
				"that the master logged at startup. It creates no session: sign in afterwards.\n\n" +
				"A wrong token is a 401 invalid_setup_token. Once the admin exists, setup is closed: every request " +
				"gets a 409 setup_closed, even with the right token. Each client IP address can make 5 requests a minute.",
			Tags:          []string{"Setup"},
			DefaultStatus: http.StatusCreated,
			Errors:        []int{http.StatusUnauthorized, http.StatusConflict},
		},
		Permission: api.Public,
		RateLimits: []api.RateLimit{{Limit: SetupRateLimit, By: api.PerClientIP}},
	}, func(ctx context.Context, in *createAdminInput) (*createAdminOutput, error) {
		tok, pw := secret.FromString(in.Body.SetupToken), secret.FromString(in.Body.Password)
		defer tok.Wipe()
		defer pw.Wipe()
		u, err := s.CreateAdmin(ctx, auth.NewAdmin{
			SetupToken:  tok,
			Email:       in.Body.Email,
			DisplayName: in.Body.DisplayName,
			Password:    pw,
		})
		if err != nil {
			return nil, err
		}
		return &createAdminOutput{Body: UserOf(u)}, nil
	})
}
