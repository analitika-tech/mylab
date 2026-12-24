// Package registriesapi is the HTTP API of the container registries of the
// projects (DESIGN §5, §6.1, §6.4): their operations, which package
// registries serves. No operation returns a password.
package registriesapi

import (
	"context"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/analitika-tech/myLab/internal/master/api"
	"github.com/analitika-tech/myLab/internal/master/ratelimit"
	"github.com/analitika-tech/myLab/internal/master/rbac"
	"github.com/analitika-tech/myLab/internal/master/registries"
)

// The paths of the operations.
const (
	// RegistriesPath is the path of a project's registries.
	RegistriesPath = api.ProjectPath + "/registries"
	// TestPath is the path of the test of credentials that aren't saved.
	TestPath = RegistriesPath + "/test"
	// RegistryPath is the path of a registry of a project.
	RegistryPath = RegistriesPath + "/{registry_id}"
	// TestRegistryPath is the path of the test of a registry's saved
	// credentials.
	TestRegistryPath = RegistryPath + "/test"
)

// TestRateLimit limits the tests of credentials, saved or not, together,
// per user: each takes the master up to 10 seconds, and sends credentials
// to a host.
var TestRateLimit = ratelimit.Limit{Count: 10, Per: time.Minute}

// testsLimit is the name of the rate limit that the tests share.
const testsLimit = "registry_tests"

// Registry is a registry as the API shows it: never with its password.
type Registry struct {
	ID          string    `json:"id" doc:"The registry's ID."`
	Name        string    `json:"name" doc:"The registry's name, 1 to 100 characters, unique in the project."`
	Description string    `json:"description" doc:"What the registry is for, in markdown, up to 10,000 characters: empty for none."`
	URL         string    `json:"url" doc:"The registry's URL: https://, or http:// when it was given so, then its host and its port, in lower case, and its path, if any, without a trailing slash. The path is for people, such as an organization's namespace on a registry that hosts many: the master signs in at /v2/ at the root of the host, as Docker does." example:"https://ghcr.io/example-org"`
	Host        string    `json:"host" doc:"The URL's host, with its port if it has one, in lower case, unique in the project: what deploys match the registries of images with. docker.io, index.docker.io and registry-1.docker.io are all Docker Hub, whose host is docker.io." example:"ghcr.io"`
	Username    string    `json:"username" doc:"The user that the master signs in to the registry as." example:"deploy-bot"`
	HasPassword bool      `json:"has_password" doc:"Whether the registry has a password: always true, since every registry is saved with one. The master stores it encrypted, and never returns it."`
	Insecure    bool      `json:"insecure" doc:"Whether the URL is http://, over which the credentials go in the clear: fit only for a registry on a network that the master trusts."`
	CreatedAt   time.Time `json:"created_at" doc:"When the registry was created."`
	CreatedBy   string    `json:"created_by" doc:"The ID of the user who created the registry."`
	UpdatedAt   time.Time `json:"updated_at" doc:"When the registry last changed, its password included."`
	UpdatedBy   string    `json:"updated_by" doc:"The ID of the user who last changed it."`
}

// RegistryOf returns r as the API shows it.
func RegistryOf(r registries.Registry) Registry {
	return Registry{
		ID:          r.ID,
		Name:        r.Name,
		Description: r.Description,
		URL:         r.URL,
		Host:        r.Host,
		Username:    r.Username,
		HasPassword: true,
		Insecure:    r.Insecure(),
		CreatedAt:   r.CreatedAt.UTC(),
		CreatedBy:   r.CreatedBy,
		UpdatedAt:   r.UpdatedAt.UTC(),
		UpdatedBy:   r.UpdatedBy,
	}
}

// RegistryTestResult is how a test of a registry's credentials went.
type RegistryTestResult struct {
	OK       bool   `json:"ok" doc:"Whether the registry accepted the credentials."`
	Code     string `json:"code" enum:"ok,auth_failed,unreachable,tls_error,timeout,address_not_allowed,unexpected_response" doc:"How the test went: ok, the registry accepted the credentials; auth_failed, the registry, or its token service, refused them; unreachable, the host doesn't resolve, refuses the connection, or can't be reached; tls_error, the TLS handshake failed, such as with a certificate that the master doesn't trust, or with a server that serves http:// only; timeout, the test didn't finish within 10 s; address_not_allowed, the registry, or its token service, is at an address that tests don't connect to; unexpected_response, the registry, or its token service, answered as a registry doesn't, such as /v2/ with a status other than 200 or 401, or redirected the master more than 3 times, or from https:// to http://."`
	Message  string `json:"message" doc:"How the test went, for people. It may name the host of the registry's URL, but it never quotes what the registry sent, nor names the token service that the registry named." example:"the registry at ghcr.io accepted the credentials"`
	Insecure bool   `json:"insecure" doc:"Whether the URL is http://, over which the credentials went in the clear."`
}

// RegistryTestResultOf returns r as the API shows it.
func RegistryTestResultOf(r registries.Result) RegistryTestResult {
	return RegistryTestResult{OK: r.OK(), Code: r.Code, Message: r.Message, Insecure: r.Insecure}
}

// CreateRegistryRequest is the body of POST
// /api/v1/projects/{project_id}/registries.
type CreateRegistryRequest struct {
	Name        string `json:"name" doc:"The registry's name: 1 to 100 characters, trimmed of whitespace, unique in the project." example:"GitHub"`
	Description string `json:"description,omitempty" required:"false" doc:"What the registry is for, in markdown, up to 10,000 characters."`
	URL         string `json:"url" doc:"The registry's URL: host[:port][/path], after https:// or http://, or without a scheme for https://, of up to 1024 bytes. The host is a DNS name, an IPv4 address, or an IPv6 address in brackets; the path, which is for people, is segments of letters, digits, '.', '_', '~' and '-'. http:// sends the credentials in the clear, and only when it's given: the registry then shows insecure: true. A URL with a user, a query or a fragment is a 422 validation_failed. A host that another registry of the project has is a 409 registry_host_taken." example:"ghcr.io/example-org"`
	Username    string `json:"username" doc:"The user that the master signs in to the registry as: 1 to 256 characters, without control characters, a colon, which basic authentication can't send in a username, or whitespace first or last." example:"deploy-bot"`
	// Password is decoded into memory that the API wipes when the request
	// ends.
	Password api.Secret `json:"password" doc:"The password, or an access token, that the master signs in to the registry with: 1 to 4096 bytes of text. The master stores it encrypted, and never returns it."`
}

// UpdateRegistryRequest is the body of PATCH
// /api/v1/projects/{project_id}/registries/{registry_id}: the fields that
// it holds change, and the others stay as they are.
type UpdateRegistryRequest struct {
	Name        *string `json:"name,omitempty" required:"false" doc:"The new name: 1 to 100 characters, trimmed of whitespace, unique in the project." example:"GitHub"`
	Description *string `json:"description,omitempty" required:"false" doc:"The new description, in markdown, up to 10,000 characters: empty for none."`
	URL         *string `json:"url,omitempty" required:"false" doc:"The new URL, as on create. A change of the URL's host, its port included, or of its scheme to http://, needs the password too, so that the stored password goes only where, and how, it was given for." example:"ghcr.io/example-org"`
	Username    *string `json:"username,omitempty" required:"false" doc:"The new username, as on create." example:"deploy-bot"`
	// Password is decoded into memory that the API wipes when the request
	// ends.
	Password api.Secret `json:"password,omitempty" required:"false" doc:"The new password, as on create. Without it, the registry keeps its stored one."`
}

// TestRegistryCredentialsRequest is the body of POST
// /api/v1/projects/{project_id}/registries/test: credentials to test, as
// a registry would have them.
type TestRegistryCredentialsRequest struct {
	URL      string `json:"url" doc:"The registry's URL, as on create: host[:port][/path], after https:// or http://, or without a scheme for https://, of up to 1024 bytes. http:// sends the credentials in the clear, and only when it's given." example:"ghcr.io"`
	Username string `json:"username" doc:"The user to sign in as, as on create: 1 to 256 characters, without control characters, a colon, or whitespace first or last." example:"deploy-bot"`
	// Password is decoded into memory that the API wipes when the request
	// ends.
	Password api.Secret `json:"password" doc:"The password, or an access token, to sign in with, as on create: 1 to 4096 bytes of text. The master doesn't keep it."`
}

type listRegistriesInput struct {
	ProjectID string `path:"project_id" doc:"The project's ID."`
	api.ListParams
}

type listRegistriesOutput struct {
	Body api.Page[Registry]
}

type createRegistryInput struct {
	ProjectID string `path:"project_id" doc:"The project's ID."`
	Body      CreateRegistryRequest
}

type testInput struct {
	ProjectID string `path:"project_id" doc:"The project's ID."`
	Body      TestRegistryCredentialsRequest
}

type registryInput struct {
	ProjectID  string `path:"project_id" doc:"The project's ID."`
	RegistryID string `path:"registry_id" doc:"The registry's ID."`
}

type updateRegistryInput struct {
	ProjectID  string `path:"project_id" doc:"The project's ID."`
	RegistryID string `path:"registry_id" doc:"The registry's ID."`
	Body       UpdateRegistryRequest
}

type registryOutput struct {
	Body Registry
}

// RegistryWithNotes is a registry as its get shows it: with the notes that reference it (NOTE-03).
type RegistryWithNotes struct {
	Registry
	api.Notes
}

type registryWithNotesOutput struct {
	Body RegistryWithNotes
}

type testOutput struct {
	Body RegistryTestResult
}

// testDoc describes the tests.
const testDoc = "A test asks the registry for /v2/, the root of its API, at the root of the URL's host, with basic " +
	"authentication, as Docker does: docker.io's at registry-1.docker.io. When the registry asks for a bearer " +
	"token instead, the test asks the token service that the registry names for one, with the same credentials: " +
	"its URL must be https://, unless the registry's is http://. A test that fails is still a 200, whose code " +
	"says why. A test takes up to 10 s, and follows up to 3 redirects, none from https:// to http://. It " +
	"connects to no loopback, link-local, multicast or unspecified address, nor to one of 0.0.0.0/8, nor to a " +
	"cloud's metadata service, such as 169.254.169.254, all of which the master's own host and network have: it " +
	"checks the address that it connects to, after the DNS lookup, and the code of a test that it refuses is " +
	"address_not_allowed. Private addresses are allowed. Each user can test 10 times a minute, saved registries " +
	"and others together."

// RegisterRegistries registers on a the operations of the registries of
// the projects, which s serves. s is nil when a serves no requests, as for
// the OpenAPI document.
func RegisterRegistries(a *api.API, s *registries.Service) {
	testLimits := []api.RateLimit{{Limit: TestRateLimit, By: api.PerPrincipal, Shared: testsLimit}}

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "list-registries",
			Method:      http.MethodGet,
			Path:        RegistriesPath,
			Summary:     "List a project's registries",
			Description: "Lists the project's container registries, in the order of their IDs, without their " +
				"passwords.",
			Tags:   []string{"Registries"},
			Errors: []int{http.StatusNotFound},
		},
		Permission: string(rbac.RegistriesRead),
	}, func(ctx context.Context, in *listRegistriesInput) (*listRegistriesOutput, error) {
		after, err := in.After()
		if err != nil {
			return nil, err
		}
		list, err := s.List(ctx, in.ProjectID, after, in.Limit+1)
		if err != nil {
			return nil, err
		}
		items := make([]Registry, len(list))
		for i, r := range list {
			items[i] = RegistryOf(r)
		}
		return &listRegistriesOutput{Body: api.NewPage(items, in.Limit, func(r Registry) string { return r.ID })}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "create-registry",
			Method:      http.MethodPost,
			Path:        RegistriesPath,
			Summary:     "Create a registry",
			Description: "Saves the credentials with which the project's deploys pull images from a container " +
				"registry: a project has one registry for each host. The master stores the password encrypted, and " +
				"never returns it. It doesn't test the credentials: test them first with POST .../registries/test. " +
				"A name that another registry of the project has is a 409 registry_name_taken, and a host a 409 " +
				"registry_host_taken.",
			Tags:          []string{"Registries"},
			Errors:        []int{http.StatusNotFound, http.StatusConflict},
			DefaultStatus: http.StatusCreated,
		},
		Permission: string(rbac.RegistriesCreate),
	}, func(ctx context.Context, in *createRegistryInput) (*registryOutput, error) {
		// The service reads the password, which the API wipes when the
		// request ends, and doesn't keep it.
		r, err := s.Create(ctx, in.ProjectID, registries.NewRegistry{
			Name:        in.Body.Name,
			Description: in.Body.Description,
			URL:         in.Body.URL,
			Username:    in.Body.Username,
			Password:    in.Body.Password.Value,
		})
		if err != nil {
			return nil, err
		}
		return &registryOutput{Body: RegistryOf(r)}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "test-registry-credentials",
			Method:      http.MethodPost,
			Path:        TestPath,
			Summary:     "Test a registry's credentials",
			Description: "Signs in to the registry at the url with the username and the password, as a test of a " +
				"saved registry does, and returns how it went. It saves nothing. It needs registries.create, as " +
				"the master sends the credentials where the request says. " + testDoc,
			Tags:   []string{"Registries"},
			Errors: []int{http.StatusNotFound},
		},
		Permission: string(rbac.RegistriesCreate),
		RateLimits: testLimits,
	}, func(ctx context.Context, in *testInput) (*testOutput, error) {
		r, err := s.Test(ctx, in.ProjectID, registries.Credentials{
			URL:      in.Body.URL,
			Username: in.Body.Username,
			Password: in.Body.Password.Value,
		})
		if err != nil {
			return nil, err
		}
		return &testOutput{Body: RegistryTestResultOf(r)}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "get-registry",
			Method:      http.MethodGet,
			Path:        RegistryPath,
			Summary:     "Get a registry",
			Description: "Returns the registry, without its password, with the notes that reference it. A registry " +
				"of another project is a 404 registry_not_found, as is one that doesn't exist.",
			Tags:   []string{"Registries"},
			Errors: []int{http.StatusNotFound},
		},
		Permission: string(rbac.RegistriesRead),
	}, func(ctx context.Context, in *registryInput) (*registryWithNotesOutput, error) {
		r, err := s.Get(ctx, in.ProjectID, in.RegistryID)
		if err != nil {
			return nil, err
		}
		linked, err := a.LinkedNotes(ctx, in.ProjectID, registries.TargetType, r.ID)
		if err != nil {
			return nil, err
		}
		return &registryWithNotesOutput{Body: RegistryWithNotes{Registry: RegistryOf(r), Notes: linked}}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "update-registry",
			Method:      http.MethodPatch,
			Path:        RegistryPath,
			Summary:     "Update a registry",
			Description: "Changes the fields that the request holds. Without a password, the registry keeps its " +
				"stored one, unless the URL's host changes, its port included, or its scheme to http://: such a " +
				"change is a 422 validation_failed, whose error is about body.password, without one, so that the " +
				"stored password goes only where, and how, it was given for. A name that another registry of the " +
				"project has is a 409 registry_name_taken, and a host a 409 registry_host_taken.",
			Tags:   []string{"Registries"},
			Errors: []int{http.StatusNotFound, http.StatusConflict},
		},
		Permission: string(rbac.RegistriesUpdate),
	}, func(ctx context.Context, in *updateRegistryInput) (*registryOutput, error) {
		// The service reads the password, which the API wipes when the
		// request ends, and doesn't keep it.
		r, err := s.Update(ctx, in.ProjectID, in.RegistryID, registries.Update{
			Name:        in.Body.Name,
			Description: in.Body.Description,
			URL:         in.Body.URL,
			Username:    in.Body.Username,
			Password:    in.Body.Password.Value,
		})
		if err != nil {
			return nil, err
		}
		return &registryOutput{Body: RegistryOf(r)}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "delete-registry",
			Method:      http.MethodDelete,
			Path:        RegistryPath,
			Summary:     "Delete a registry",
			Description: "Deletes the registry, with its encrypted password. Nothing stops it: deploys look the " +
				"credentials up when they start, and the services that already run keep the credentials that " +
				"Docker Swarm stored with them.",
			Tags:   []string{"Registries"},
			Errors: []int{http.StatusNotFound},
		},
		Permission: string(rbac.RegistriesDelete),
	}, func(ctx context.Context, in *registryInput) (*struct{}, error) {
		if err := s.Delete(ctx, in.ProjectID, in.RegistryID); err != nil {
			return nil, err
		}
		return &struct{}{}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "test-registry",
			Method:      http.MethodPost,
			Path:        TestRegistryPath,
			Summary:     "Test a registry",
			Description: "Signs in to the registry with its saved credentials, and returns how it went. " + testDoc,
			Tags:        []string{"Registries"},
			Errors:      []int{http.StatusNotFound},
		},
		Permission: string(rbac.RegistriesRead),
		RateLimits: testLimits,
	}, func(ctx context.Context, in *registryInput) (*testOutput, error) {
		r, err := s.TestSaved(ctx, in.ProjectID, in.RegistryID)
		if err != nil {
			return nil, err
		}
		return &testOutput{Body: RegistryTestResultOf(r)}, nil
	})
}
