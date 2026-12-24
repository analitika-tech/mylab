package authapi

import (
	"context"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/analitika-tech/myLab/internal/master/api"
	"github.com/analitika-tech/myLab/internal/master/auth"
	"github.com/analitika-tech/myLab/internal/master/ratelimit"
	"github.com/analitika-tech/myLab/internal/platform/secret"
)

// The paths of the device login operations.
const (
	// DeviceLoginsPath is the path that starts device logins.
	DeviceLoginsPath = api.BasePath + "/auth/device-logins"
	// RedeemDeviceLoginPath is the path of the sign-in with a device code.
	RedeemDeviceLoginPath = DeviceLoginsPath + "/redeem"
	// PreviewDeviceLoginPath, ApproveDeviceLoginPath and
	// DenyDeviceLoginPath are the paths of the user who decides on a login.
	PreviewDeviceLoginPath = DeviceLoginsPath + "/preview"
	ApproveDeviceLoginPath = DeviceLoginsPath + "/approve"
	DenyDeviceLoginPath    = DeviceLoginsPath + "/deny"
)

// The rate limits of the device login operations (DESIGN §6.3).
var (
	// DeviceStartRateLimit limits the logins that each client IP address
	// starts.
	DeviceStartRateLimit = ratelimit.Limit{Count: 10, Per: time.Minute}
	// DeviceRedeemRateLimit limits the redemptions of each client IP
	// address: a client that polls makes 12 a minute.
	DeviceRedeemRateLimit = ratelimit.Limit{Count: 60, Per: time.Minute}
	// DeviceDecideRateLimit limits the previews, approvals and denials of
	// each user, together, so that nobody can guess user codes.
	DeviceDecideRateLimit = ratelimit.Limit{Count: 20, Per: time.Minute}
)

// deviceDecideLimit is the one limit of the operations that take a user
// code.
var deviceDecideLimit = api.RateLimit{Limit: DeviceDecideRateLimit, By: api.PerPrincipal, Shared: "device-login-user-codes"}

// StartDeviceLoginRequest is the body of POST /api/v1/auth/device-logins.
// The service checks the name's length, with its other rules.
type StartDeviceLoginRequest struct {
	ClientName string `json:"client_name,omitempty" required:"false" doc:"What the client calls itself, up to 100 characters without control characters. The user sees it before they approve the login, and with the session afterwards. It's only what the client says: nothing checks or trusts it." example:"labctl on build-01"`
}

// StartedDeviceLogin is the answer that starts a device login.
type StartedDeviceLogin struct {
	DeviceCode              string    `json:"device_code" doc:"The device code, mld_ and 52 characters, which the client keeps to itself and redeems. It's shown only here, since the master keeps only its hash."`
	UserCode                string    `json:"user_code" doc:"The code that the client shows to the user, who compares it or types it in." example:"BDKF-XQTM"`
	VerificationURL         string    `json:"verification_url" doc:"The page of the web UI that asks for the user code." example:"https://lab.example.com/device"`
	VerificationURLComplete string    `json:"verification_url_complete" doc:"The same page with the user code filled in, for the client to open." example:"https://lab.example.com/device?code=BDKF-XQTM"`
	ExpiresAt               time.Time `json:"expires_at" doc:"When both codes stop working: 15 minutes after the login started."`
	IntervalSeconds         int       `json:"interval_seconds" doc:"How many seconds the client waits between two redemptions." example:"5"`
}

// RedeemDeviceLoginRequest is the body of POST
// /api/v1/auth/device-logins/redeem. The code has no schema limits, so that
// huma's validation errors never quote it.
type RedeemDeviceLoginRequest struct {
	DeviceCode string `json:"device_code" doc:"The device code of the answer that started the login."`
}

// UserCodeRequest is the body of the operations that take a user code. It
// has no schema limits, so that every code that names no login gets the same
// answer.
type UserCodeRequest struct {
	UserCode string `json:"user_code" doc:"The code that the client shows. Case, white space and hyphens don't matter." example:"BDKF-XQTM"`
}

// DeviceLogin is a device login that waits for a decision.
type DeviceLogin struct {
	UserCode   string    `json:"user_code" doc:"The user code, to compare with the one that the client shows." example:"BDKF-XQTM"`
	ClientName *string   `json:"client_name" doc:"What the client calls itself, or null. It's only what the client says: nothing checks or trusts it." example:"labctl on build-01"`
	IP         *string   `json:"ip" doc:"The IP address of the client that started the login, or null when it's unknown." example:"192.0.2.10"`
	UserAgent  *string   `json:"user_agent" doc:"The client's User-Agent, cut to 512 bytes, or null without one. It's only what the client says too."`
	CreatedAt  time.Time `json:"created_at" doc:"When the login was started."`
	ExpiresAt  time.Time `json:"expires_at" doc:"When its codes stop working."`
}

type startDeviceLoginInput struct {
	Body StartDeviceLoginRequest
}

type startDeviceLoginOutput struct {
	Body StartedDeviceLogin
}

type redeemDeviceLoginInput struct {
	Body RedeemDeviceLoginRequest
}

type userCodeInput struct {
	Body UserCodeRequest
}

type deviceLoginOutput struct {
	Body DeviceLogin
}

// RegisterDeviceLogins registers on a the operations of device logins, which
// d serves. d is nil when a serves no requests, as for the OpenAPI document.
func RegisterDeviceLogins(a *api.API, d *auth.DeviceLogins) {
	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "start-device-login",
			Method:      http.MethodPost,
			Path:        DeviceLoginsPath,
			Summary:     "Start a device login",
			Description: "Starts the sign-in of a client without a browser, such as a command-line client. The client " +
				"shows user_code and verification_url to its user, or opens verification_url_complete, and redeems " +
				"device_code every interval_seconds. A user who's signed in to the web UI approves the login there, and " +
				"the client's next redemption gets a session of that user, which can do everything that they can do.\n\n" +
				"Both codes work for 15 minutes. Each client IP address can start 10 logins a minute.",
			Tags:          []string{"Auth"},
			DefaultStatus: http.StatusCreated,
		},
		Permission: api.Public,
		RateLimits: []api.RateLimit{{Limit: DeviceStartRateLimit, By: api.PerClientIP}},
	}, func(ctx context.Context, in *startDeviceLoginInput) (*startDeviceLoginOutput, error) {
		l, err := d.Start(ctx, in.Body.ClientName)
		if err != nil {
			return nil, err
		}
		defer l.DeviceCode.Wipe()
		return &startDeviceLoginOutput{Body: StartedDeviceLogin{
			DeviceCode:              string(l.DeviceCode.Reveal()),
			UserCode:                l.UserCode,
			VerificationURL:         l.VerificationURL,
			VerificationURLComplete: l.VerificationURLComplete,
			ExpiresAt:               l.ExpiresAt.UTC(),
			IntervalSeconds:         int(auth.DeviceLoginInterval / time.Second),
		}}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "redeem-device-login",
			Method:      http.MethodPost,
			Path:        RedeemDeviceLoginPath,
			Summary:     "Sign in with a device login",
			Description: "Signs in with the device code of an approved login, and creates a session of the user who " +
				"approved it, as a password sign-in does. A login signs in once.\n\n" +
				"While nobody has decided on the login, the answer is a 409 device_login_pending: try again after " +
				"interval_seconds. A login that a user denied gets a 403 device_login_denied. A code that isn't a " +
				"login's, or whose login is expired or redeemed, or whose user isn't active any more or ended their " +
				"sessions since they approved it, gets a 401 invalid_or_expired_device_login: start a new one. Each " +
				"client IP address can make 60 attempts a minute.",
			Tags:   []string{"Auth"},
			Errors: []int{http.StatusUnauthorized, http.StatusForbidden, http.StatusConflict},
		},
		Permission: api.Public,
		RateLimits: []api.RateLimit{{Limit: DeviceRedeemRateLimit, By: api.PerClientIP}},
	}, func(ctx context.Context, in *redeemDeviceLoginInput) (*signInOutput, error) {
		code := secret.FromString(in.Body.DeviceCode)
		defer code.Wipe()
		si, err := d.Redeem(ctx, code)
		if err != nil {
			return nil, err
		}
		defer si.Wipe()
		return &signInOutput{Body: SignInResponseOf(si)}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "preview-device-login",
			Method:      http.MethodPost,
			Path:        PreviewDeviceLoginPath,
			Summary:     "Preview a device login",
			Description: "Returns the login that waits for a decision under the user code, so that the signed-in user " +
				"can tell whether it's theirs. It changes nothing. The client's name and User-Agent are only what the " +
				"client says about itself: nothing checks or trusts them.\n\n" +
				"A code that's unknown or expired, or whose login was decided on already, gets a 404 " +
				"device_login_not_found, whatever the reason. Each user can preview, approve and deny 20 times a " +
				"minute, together.",
			Tags:   []string{"Auth"},
			Errors: []int{http.StatusNotFound},
		},
		Permission:  api.Authenticated,
		SessionOnly: true,
		RateLimits:  []api.RateLimit{deviceDecideLimit},
	}, func(ctx context.Context, in *userCodeInput) (*deviceLoginOutput, error) {
		l, err := d.Preview(ctx, in.Body.UserCode)
		if err != nil {
			return nil, err
		}
		return &deviceLoginOutput{Body: DeviceLogin{
			UserCode:   l.UserCode,
			ClientName: orNull(l.ClientName),
			IP:         orNull(l.IP),
			UserAgent:  orNull(l.UserAgent),
			CreatedAt:  l.CreatedAt.UTC(),
			ExpiresAt:  l.ExpiresAt.UTC(),
		}}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "approve-device-login",
			Method:      http.MethodPost,
			Path:        ApproveDeviceLoginPath,
			Summary:     "Approve a device login",
			Description: "Approves the login that waits for a decision under the user code: its client gets a session " +
				"of the signed-in user, which can do everything that they can do. Approve only a login that the user " +
				"started, and whose code is the one that the client shows. The first decision stands.\n\n" +
				"The approval ends with the user's sessions: when they're all revoked, or all but the current one, " +
				"before the client redeems the login, it gets no session. The errors and the rate limit are those of " +
				"the preview.",
			Tags:   []string{"Auth"},
			Errors: []int{http.StatusNotFound},
		},
		Permission:  api.Authenticated,
		SessionOnly: true,
		RateLimits:  []api.RateLimit{deviceDecideLimit},
	}, func(ctx context.Context, in *userCodeInput) (*struct{}, error) {
		if err := d.Approve(ctx, in.Body.UserCode); err != nil {
			return nil, err
		}
		return &struct{}{}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "deny-device-login",
			Method:      http.MethodPost,
			Path:        DenyDeviceLoginPath,
			Summary:     "Deny a device login",
			Description: "Denies the login that waits for a decision under the user code: its client gets no session. " +
				"The first decision stands. The errors and the rate limit are those of the preview.",
			Tags:   []string{"Auth"},
			Errors: []int{http.StatusNotFound},
		},
		Permission:  api.Authenticated,
		SessionOnly: true,
		RateLimits:  []api.RateLimit{deviceDecideLimit},
	}, func(ctx context.Context, in *userCodeInput) (*struct{}, error) {
		if err := d.Deny(ctx, in.Body.UserCode); err != nil {
			return nil, err
		}
		return &struct{}{}, nil
	})
}

// orNull returns a pointer to s, or nil, a JSON null, for "".
func orNull(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}
