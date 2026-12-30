// Package oidcapi is the HTTP API of single sign-on with OpenID Connect
// (DESIGN §5, §6.3, LATER-06): the sign-ins, which anyone may start, and the
// administration of the providers. No operation returns a client secret.
package oidcapi

import (
	"context"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/analitika-tech/mylab/internal/master/api"
	"github.com/analitika-tech/mylab/internal/master/auth"
	"github.com/analitika-tech/mylab/internal/master/auth/authapi"
	"github.com/analitika-tech/mylab/internal/master/oidc"
	"github.com/analitika-tech/mylab/internal/master/ratelimit"
	"github.com/analitika-tech/mylab/internal/master/rbac"
	"github.com/analitika-tech/mylab/internal/platform/secret"
)

// The paths of the operations.
const (
	// SignInProvidersPath is the path of the providers that the sign-in page
	// offers.
	SignInProvidersPath = api.BasePath + "/auth/oidc/providers"
	// StartPath is the path that starts a sign-in through a provider.
	StartPath = api.BasePath + "/auth/oidc/{provider_id}/start"
	// CallbackPath is the path that finishes one.
	CallbackPath = api.BasePath + "/auth/oidc/{provider_id}/callback"
	// ProvidersPath is the path of the providers' settings.
	ProvidersPath = api.BasePath + "/settings/oidc-providers"
	// ProviderPath is the path of a provider's settings.
	ProviderPath = ProvidersPath + "/{provider_id}"
)

// The rate limits of the sign-ins, per client IP address (DESIGN §6.3).
var (
	// StartRateLimit limits the sign-ins that start.
	StartRateLimit = ratelimit.Limit{Count: 20, Per: time.Minute}
	// CallbackRateLimit limits those that finish.
	CallbackRateLimit = ratelimit.Limit{Count: 20, Per: time.Minute}
)

// SignInProvider is a provider, as the sign-in page needs it.
type SignInProvider struct {
	ID   string `json:"id" doc:"The provider's ID."`
	Name string `json:"name" doc:"What the sign-in page calls the provider." example:"Company SSO"`
}

// StartedOIDCSignIn is the answer to a sign-in that starts.
type StartedOIDCSignIn struct {
	AuthorizationURL string    `json:"authorization_url" doc:"The provider's page to send the browser to. It holds the state, the nonce and the PKCE challenge."`
	AttemptToken     string    `json:"attempt_token" doc:"The attempt's token, mla_ and 52 characters, which the callback takes: the client keeps it for the browser that started the sign-in, such as in an HttpOnly cookie, and never sends it to the provider. It proves that the browser that finishes the sign-in is the one that started it."`
	ExpiresAt        time.Time `json:"expires_at" doc:"When the attempt expires, 10 minutes after it started."`
}

// OIDCCallbackRequest is the body of POST
// /api/v1/auth/oidc/{provider_id}/callback. The fields have no schema
// limits, so that huma's validation errors never quote them.
type OIDCCallbackRequest struct {
	Code         string `json:"code" doc:"The callback URL's code."`
	State        string `json:"state" doc:"The callback URL's state."`
	AttemptToken string `json:"attempt_token" doc:"The attempt_token that starting the sign-in answered with."`
}

// OIDCProvider is a provider's settings as the API shows them: never with the
// client secret.
type OIDCProvider struct {
	ID              string    `json:"id" doc:"The provider's ID."`
	Name            string    `json:"name" doc:"What the sign-in page calls the provider, unique whatever its case." example:"Company SSO"`
	Issuer          string    `json:"issuer" doc:"The issuer's https URL, exactly as the provider's discovery document gives it." example:"https://id.example.com"`
	ClientID        string    `json:"client_id" doc:"The master's client at the provider." example:"mylab"`
	Scopes          []string  `json:"scopes" nullable:"false" doc:"The scopes that a sign-in asks for." example:"[\"openid\",\"email\"]"`
	EnforcedDomains []string  `json:"enforced_domains" nullable:"false" doc:"The email domains whose users get no sign-in link while the provider is enabled, sorted." example:"[\"example.com\"]"`
	Enabled         bool      `json:"enabled" doc:"Whether users can sign in through the provider."`
	RedirectURI     string    `json:"redirect_uri" doc:"The redirect URI to register at the provider, the same for every one." example:"https://mylab.example.com/sign-in/oidc/callback"`
	CreatedAt       time.Time `json:"created_at" doc:"When the provider was created."`
	CreatedBy       string    `json:"created_by" doc:"The ID of the user who created it."`
	UpdatedAt       time.Time `json:"updated_at" doc:"When it last changed."`
	UpdatedBy       string    `json:"updated_by" doc:"The ID of the user who last changed it."`
}

// CreateOIDCProviderRequest is the body of POST /api/v1/settings/oidc-providers.
type CreateOIDCProviderRequest struct {
	Name     string `json:"name" doc:"What the sign-in page calls the provider: 1 to 100 characters, unique whatever its case." example:"Company SSO"`
	Issuer   string `json:"issuer" doc:"The issuer's https URL, exactly as the provider's discovery document gives it, a trailing slash included." example:"https://id.example.com"`
	ClientID string `json:"client_id" doc:"The ID of the client that you registered at the provider, a confidential one." example:"mylab"`
	// ClientSecret is decoded into memory that the API wipes when the
	// request ends.
	ClientSecret    api.Secret `json:"client_secret" doc:"The client's secret. The master stores it encrypted, and never returns it."`
	Scopes          []string   `json:"scopes,omitempty" required:"false" doc:"The scopes that a sign-in asks for: openid, and what the provider needs to put a verified email address into the ID token. openid and email by default."`
	EnforcedDomains []string   `json:"enforced_domains,omitempty" required:"false" doc:"The email domains whose users must sign in through the provider: while it's enabled, a request for a sign-in link sends them an email that says so in place of a link, and no other provider signs them in. A password still works, such as the first admin's."`
	Enabled         *bool      `json:"enabled,omitempty" required:"false" doc:"Whether users can sign in through the provider: true by default."`
}

// UpdateOIDCProviderRequest is the body of PATCH
// /api/v1/settings/oidc-providers/{provider_id}: the fields that it holds
// change, and the others stay as they are.
type UpdateOIDCProviderRequest struct {
	Name     *string `json:"name,omitempty" required:"false" doc:"The new name, as on create."`
	Issuer   *string `json:"issuer,omitempty" required:"false" doc:"The new issuer, as on create. It needs client_secret again, and unlinks every user from the provider: a subject is someone else at another issuer."`
	ClientID *string `json:"client_id,omitempty" required:"false" doc:"The new client's ID."`
	// ClientSecret is decoded into memory that the API wipes when the
	// request ends.
	ClientSecret    api.Secret `json:"client_secret,omitempty" required:"false" doc:"The new client secret. Without it, the provider keeps its stored one."`
	Scopes          *[]string  `json:"scopes,omitempty" required:"false" doc:"The new scopes, which replace all of them."`
	EnforcedDomains *[]string  `json:"enforced_domains,omitempty" required:"false" doc:"The new enforced email domains, which replace all of them: [] for none."`
	Enabled         *bool      `json:"enabled,omitempty" required:"false" doc:"false disables the provider: no one signs in through it, and it enforces no domain. The sessions that it started end."`
}

type providersOutput struct {
	Body api.Page[SignInProvider]
}

type startInput struct {
	ProviderID string `path:"provider_id" doc:"The provider's ID."`
}

type startOutput struct {
	Body StartedOIDCSignIn
}

type callbackInput struct {
	ProviderID string `path:"provider_id" doc:"The ID of the provider that the sign-in started at."`
	Body       OIDCCallbackRequest
}

type signInOutput struct {
	Body authapi.SignInResponse
}

type listInput struct {
	api.ListParams
}

type listOutput struct {
	Body api.Page[OIDCProvider]
}

type createInput struct {
	Body CreateOIDCProviderRequest
}

type providerInput struct {
	ProviderID string `path:"provider_id" doc:"The provider's ID."`
}

type updateInput struct {
	ProviderID string `path:"provider_id" doc:"The provider's ID."`
	Body       UpdateOIDCProviderRequest
}

type providerOutput struct {
	Body OIDCProvider
}

// providerOf returns p, whose service is s, as the API shows it.
func providerOf(s *oidc.Service, p oidc.Provider) OIDCProvider {
	return OIDCProvider{
		ID: p.ID, Name: p.Name, Issuer: p.Issuer, ClientID: p.ClientID, Scopes: p.Scopes,
		EnforcedDomains: p.EnforcedDomains, Enabled: p.Enabled, RedirectURI: s.RedirectURL(),
		CreatedAt: p.CreatedAt.UTC(), CreatedBy: p.CreatedBy, UpdatedAt: p.UpdatedAt.UTC(), UpdatedBy: p.UpdatedBy,
	}
}

// RegisterSignIns registers on a the operations of the sign-ins through
// providers, which s serves. s is nil when a serves no requests, as for the
// OpenAPI document.
func RegisterSignIns(a *api.API, s *oidc.Service) {
	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "list-sign-in-providers",
			Method:      http.MethodGet,
			Path:        SignInProvidersPath,
			Summary:     "List the providers to sign in with",
			Description: "Lists the enabled OpenID Connect providers, by name, for the sign-in page: only their IDs " +
				"and names.",
			Tags: []string{"Auth"},
		},
		Permission: api.Public,
	}, func(ctx context.Context, _ *struct{}) (*providersOutput, error) {
		list, err := s.ListEnabled(ctx)
		if err != nil {
			return nil, err
		}
		items := make([]SignInProvider, len(list))
		for i, p := range list {
			items[i] = signInProviderOf(p)
		}
		return &providersOutput{Body: api.NewPage(items, len(items), func(p SignInProvider) string { return p.ID })}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "start-oidc-sign-in",
			Method:      http.MethodPost,
			Path:        StartPath,
			Summary:     "Start a sign-in through a provider",
			Description: "Starts a sign-in with the authorization code flow, PKCE, a state and a nonce, and returns " +
				"the provider's page to send the browser to. The provider sends the browser back to " +
				"MYLAB_FRONTEND_URL/sign-in/oidc/callback with a code and the state, which finish the sign-in, once, " +
				"within 10 minutes, together with attempt_token.\n\n" +
				"A provider that doesn't exist or is disabled is a 404 oidc_provider_not_found, and one that doesn't " +
				"answer a 503 oidc_provider_unavailable. Each client IP address can start 20 sign-ins a minute.",
			Tags:   []string{"Auth"},
			Errors: []int{http.StatusNotFound, http.StatusServiceUnavailable},
		},
		Permission: api.Public,
		RateLimits: []api.RateLimit{{Limit: StartRateLimit, By: api.PerClientIP}},
	}, func(ctx context.Context, in *startInput) (*startOutput, error) {
		st, err := s.Start(ctx, in.ProviderID)
		if err != nil {
			return nil, err
		}
		defer st.AttemptToken.Wipe()
		return &startOutput{Body: StartedOIDCSignIn{
			AuthorizationURL: st.AuthorizationURL, AttemptToken: string(st.AttemptToken.Reveal()), ExpiresAt: st.ExpiresAt.UTC(),
		}}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "finish-oidc-sign-in",
			Method:      http.MethodPost,
			Path:        CallbackPath,
			Summary:     "Finish a sign-in through a provider",
			Description: "Finishes a sign-in with the code and the state that the provider sent the browser back with, " +
				"and creates a session with the method oidc, as a password sign-in does. The provider's ID token must " +
				"be signed by its keys, for this master and this attempt, and hold a verified email address. It never " +
				"answers mfa_required: a second factor is the provider's to ask for.\n\n" +
				"The first sign-in links the provider's account to the active user who has its email address, and " +
				"later ones follow the link. No user is created: without one, it's a 403 sso_user_not_found, also for " +
				"a disabled user. A user linked to another account at the provider is a 403 sso_identity_mismatch, and " +
				"one whose email domain another provider enforces a 403 sso_other_provider_required.\n\n" +
				"A state that's unknown, used, expired, another provider's or another browser's is a 401 " +
				"invalid_or_expired_oidc_attempt, and an answer of the provider that proves nothing a 401 " +
				"oidc_sign_in_failed: the audit log says why. Each client IP address can make 20 attempts a minute.",
			Tags: []string{"Auth"},
			Errors: []int{
				http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound, http.StatusServiceUnavailable,
			},
		},
		Permission: api.Public,
		RateLimits: []api.RateLimit{{Limit: CallbackRateLimit, By: api.PerClientIP}},
	}, func(ctx context.Context, in *callbackInput) (*signInOutput, error) {
		tok := secret.FromString(in.Body.AttemptToken)
		defer tok.Wipe()
		si, err := s.Callback(ctx, oidc.CallbackRequest{
			ProviderID: in.ProviderID, Code: in.Body.Code, State: in.Body.State, AttemptToken: tok,
		})
		if err != nil {
			return nil, err
		}
		defer si.Wipe()
		return &signInOutput{Body: authapi.SignInResponseOf(si)}, nil
	})
}

// discoveryDoc says what saving a provider checks.
const discoveryDoc = "The master fetches the issuer's discovery document, over HTTPS and from no loopback, link-local or " +
	"metadata address: a problem with it is a 422 oidc_discovery_failed, which says what it is. "

// RegisterProviders registers on a the operations of the providers'
// settings, which s serves. s is nil when a serves no requests, as for the
// OpenAPI document.
func RegisterProviders(a *api.API, s *oidc.Service) {
	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "list-oidc-providers",
			Method:      http.MethodGet,
			Path:        ProvidersPath,
			Summary:     "List the OpenID Connect providers",
			Description: "Lists the OpenID Connect providers, disabled ones included, in the order of their creation. " +
				"No answer holds a client secret.",
			Tags: []string{"Settings"},
		},
		Permission: string(rbac.SettingsRead),
	}, func(ctx context.Context, in *listInput) (*listOutput, error) {
		after, err := in.After()
		if err != nil {
			return nil, err
		}
		list, err := s.List(ctx, after, in.Limit+1)
		if err != nil {
			return nil, err
		}
		items := make([]OIDCProvider, len(list))
		for i, p := range list {
			items[i] = providerOf(s, p)
		}
		return &listOutput{Body: api.NewPage(items, in.Limit, func(p OIDCProvider) string { return p.ID })}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "create-oidc-provider",
			Method:      http.MethodPost,
			Path:        ProvidersPath,
			Summary:     "Create an OpenID Connect provider",
			Description: "Adds a provider that users can sign in through. Register a confidential client at the " +
				"provider first, with the redirect URI MYLAB_FRONTEND_URL/sign-in/oidc/callback. " + discoveryDoc +
				"The platform has up to 20 providers. Only admins may: settings.manage is restricted to the built-in " +
				"admin role, as a provider decides who signs in as whom.",
			Tags:          []string{"Settings"},
			Errors:        []int{http.StatusConflict},
			DefaultStatus: http.StatusCreated,
		},
		Permission: string(rbac.SettingsManage),
	}, func(ctx context.Context, in *createInput) (*providerOutput, error) {
		b := in.Body
		p, err := s.Create(ctx, oidc.NewProvider{
			Name: b.Name, Issuer: b.Issuer, ClientID: b.ClientID, ClientSecret: b.ClientSecret.Value, Scopes: b.Scopes,
			EnforcedDomains: b.EnforcedDomains, Enabled: b.Enabled == nil || *b.Enabled,
		})
		if err != nil {
			return nil, err
		}
		return &providerOutput{Body: providerOf(s, p)}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "get-oidc-provider",
			Method:      http.MethodGet,
			Path:        ProviderPath,
			Summary:     "Get an OpenID Connect provider",
			Description: "Returns the provider, without its client secret.",
			Tags:        []string{"Settings"},
			Errors:      []int{http.StatusNotFound},
		},
		Permission: string(rbac.SettingsRead),
	}, func(ctx context.Context, in *providerInput) (*providerOutput, error) {
		p, err := s.Get(ctx, in.ProviderID)
		if err != nil {
			return nil, err
		}
		return &providerOutput{Body: providerOf(s, p)}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "update-oidc-provider",
			Method:      http.MethodPatch,
			Path:        ProviderPath,
			Summary:     "Update an OpenID Connect provider",
			Description: "Changes the fields that the request holds. " + discoveryDoc + "It isn't fetched to rename a " +
				"provider, to change its enforced domains or to disable it, which work while the provider is down. " +
				"The sign-ins under way end when the issuer or the client changes. Disabling the provider, or " +
				"changing its issuer, ends the sessions that it started, yours included, but not those of the device " +
				"logins that they approved, nor personal access tokens. An update that changes nothing " +
				"writes nothing.",
			Tags:   []string{"Settings"},
			Errors: []int{http.StatusNotFound, http.StatusConflict},
		},
		Permission: string(rbac.SettingsManage),
	}, func(ctx context.Context, in *updateInput) (*providerOutput, error) {
		b := in.Body
		p, err := s.Update(ctx, in.ProviderID, oidc.Update{
			Name: b.Name, Issuer: b.Issuer, ClientID: b.ClientID, ClientSecret: b.ClientSecret.Value, Scopes: b.Scopes,
			EnforcedDomains: b.EnforcedDomains, Enabled: b.Enabled,
		})
		if err != nil {
			return nil, err
		}
		return &providerOutput{Body: providerOf(s, p)}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "delete-oidc-provider",
			Method:      http.MethodDelete,
			Path:        ProviderPath,
			Summary:     "Delete an OpenID Connect provider",
			Description: "Deletes the provider, with its client secret, and unlinks every user from it. No one signs in " +
				"through it any more, and the users of its enforced domains get sign-in links again. The sessions " +
				"that it started end, yours included. Sessions of other sign-ins, those of the device logins that they " +
				"approved and personal access tokens go on.",
			Tags:   []string{"Settings"},
			Errors: []int{http.StatusNotFound},
		},
		Permission: string(rbac.SettingsManage),
	}, func(ctx context.Context, in *providerInput) (*struct{}, error) {
		if err := s.Delete(ctx, in.ProviderID); err != nil {
			return nil, err
		}
		return &struct{}{}, nil
	})
}

// OIDCLink is an identity at a provider that signs a user in.
type OIDCLink struct {
	ID           string         `json:"id" doc:"The link's ID."`
	Provider     SignInProvider `json:"provider" doc:"The provider."`
	Subject      string         `json:"subject" doc:"The provider's ID of the account." example:"248289761001"`
	Email        string         `json:"email" doc:"The verified email address with which the account was linked." example:"ada@example.com"`
	CreatedAt    time.Time      `json:"created_at" doc:"When the account was linked, at its first sign-in."`
	LastSignInAt time.Time      `json:"last_sign_in_at" doc:"When it last signed in."`
}

// LinkOf returns l as the API shows it.
func LinkOf(l oidc.Link) OIDCLink {
	return OIDCLink{
		ID: l.ID, Provider: signInProviderOf(l.Provider), Subject: l.Subject, Email: l.Email,
		CreatedAt: l.CreatedAt.UTC(), LastSignInAt: l.LastSignInAt.UTC(),
	}
}

func signInProviderOf(p auth.Provider) SignInProvider { return SignInProvider{ID: p.ID, Name: p.Name} }
