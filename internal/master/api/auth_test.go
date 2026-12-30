package api_test

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2"

	"github.com/analitika-tech/mylab/internal/master/api"
	"github.com/analitika-tech/mylab/internal/master/request"
	"github.com/analitika-tech/mylab/internal/platform/secret"
)

func TestPrincipalKinds(t *testing.T) {
	ta := newAPI(t, api.Config{})
	pathOf := func(permission string) string {
		return "/api/v1/whoami/" + strings.ReplaceAll(permission, ".", "-")
	}
	permissions := []string{api.Public, api.Authenticated, api.Worker, api.JoinToken, api.JoinTokenOrAuthenticated, "users.read"}
	for _, p := range permissions {
		registerWhoami(ta, pathOf(p), p)
	}
	principals := []struct {
		token string
		want  request.Principal
	}{
		{"", request.Principal{}},
		{userToken, testUser},
		{workerToken, testWorker},
		{joinToken, testJoinToken},
	}
	// The status of each principal's request, by permission, in the order
	// of principals.
	want := map[string][4]int{
		api.Public:                   {200, 200, 200, 200},
		api.Authenticated:            {401, 200, 403, 403},
		api.Worker:                   {401, 403, 200, 403},
		api.JoinToken:                {401, 403, 403, 200},
		api.JoinTokenOrAuthenticated: {401, 200, 403, 200},
		// A catalog permission admits users, and the service checks
		// that the user has it.
		"users.read": {401, 200, 403, 403},
	}
	for _, permission := range permissions {
		for i, p := range principals {
			t.Run(permission+"/"+p.want.Kind.String(), func(t *testing.T) {
				rec := ta.get(t, pathOf(permission), p.token)
				switch status := want[permission][i]; status {
				case http.StatusOK:
					checkStatus(t, rec, status)
					got := decode[whoami](t, rec)
					if got.Kind != p.want.Kind.String() || got.ID != p.want.ID || got.Email != p.want.Email {
						t.Errorf("the handler saw %+v, want the principal %+v", got, p.want)
					}
				case http.StatusUnauthorized:
					checkProblem(t, rec, status, "unauthenticated")
					if got := rec.Header().Get("WWW-Authenticate"); got != "Bearer" {
						t.Errorf("WWW-Authenticate = %q, want Bearer", got)
					}
				default:
					checkProblem(t, rec, status, "forbidden")
				}
			})
		}
	}
}

func TestBearerTokens(t *testing.T) {
	ta := newAPI(t, api.Config{})
	// Even a public operation refuses an invalid token, so that the client
	// learns that its token doesn't work.
	registerWhoami(ta, "/api/v1/whoami", api.Public)
	tests := []struct {
		name          string
		authorization []string
		status        int
		code          string
	}{
		{"unknown prefix", []string{"Bearer bogus_x"}, 401, "unauthenticated"},
		{"no prefix", []string{"Bearer token"}, 401, "unauthenticated"},
		{"prefix in uppercase", []string{"Bearer MLS_user-token-value"}, 401, "unauthenticated"},
		{"invalid token", []string{"Bearer mls_nope"}, 401, "unauthenticated"},
		{"the authenticator's code", []string{"Bearer mls_expired"}, 401, "session_expired"},
		{"another scheme", []string{"Basic dXNlcjpwYXNz"}, 401, "unauthenticated"},
		{"no token", []string{"Bearer"}, 401, "unauthenticated"},
		{"two tokens", []string{"Bearer " + userToken + " " + userToken}, 401, "unauthenticated"},
		{"two headers", []string{"Bearer " + userToken, "Bearer " + userToken}, 401, "unauthenticated"},
		{"empty header", []string{""}, 401, "unauthenticated"},
		{"scheme in lowercase", []string{"bearer " + userToken}, 200, ""},
		{"extra spaces", []string{"Bearer   " + userToken + " "}, 200, ""},
		{"failing authenticator", []string{"Bearer mls_locked"}, 500, "internal_error"},
		{"unavailable authenticator", []string{"Bearer mls_unavailable"}, 503, "database_unavailable"},
		{"anonymous from an authenticator", []string{"Bearer mls_anonymous"}, 500, "internal_error"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := newRequest(t, http.MethodGet, "/api/v1/whoami", "")
			for _, v := range tt.authorization {
				req.Header.Add("Authorization", v)
			}
			rec := ta.serve(req)
			if tt.status == http.StatusOK {
				checkStatus(t, rec, tt.status)
				if got := decode[whoami](t, rec); got.ID != testUser.ID {
					t.Errorf("the handler saw %+v, want the user", got)
				}
				return
			}
			checkProblem(t, rec, tt.status, tt.code)
			wantAuth := ""
			if tt.status == http.StatusUnauthorized {
				wantAuth = "Bearer"
			}
			if got := rec.Header().Get("WWW-Authenticate"); got != wantAuth {
				t.Errorf("WWW-Authenticate = %q, want %q", got, wantAuth)
			}
		})
	}

	logs := ta.logs.String()
	if !strings.Contains(logs, "database is locked") {
		t.Errorf("the log doesn't have the failing authenticator's error:\n%s", logs)
	}
	if !strings.Contains(logs, "the authenticator of mls_ tokens returned an invalid principal") {
		t.Errorf("the log doesn't have the anonymous principal of an authenticator:\n%s", logs)
	}
	if strings.Contains(logs, "user-token-value") {
		t.Errorf("the log has a token:\n%s", logs)
	}
}

func TestAuthenticatorGetsTheToken(t *testing.T) {
	var got string
	ta := newAPI(t, api.Config{Authenticators: map[string]api.Authenticator{
		"mlb_": api.AuthenticatorFunc(func(_ context.Context, token secret.Value) (request.Principal, error) {
			got = string(token.Reveal())
			return testUser, nil
		}),
	}})
	registerWhoami(ta, "/api/v1/whoami", api.Authenticated)
	checkStatus(t, ta.get(t, "/api/v1/whoami", "mlb_bootstrap-token"), http.StatusOK)
	if got != "mlb_bootstrap-token" {
		t.Errorf("the authenticator got %q, want the whole token, prefix included", got)
	}
	// The other prefixes have no authenticator.
	checkProblem(t, ta.get(t, "/api/v1/whoami", userToken), http.StatusUnauthorized, "unauthenticated")
}

func TestInvalidTokenPrefix(t *testing.T) {
	for _, prefix := range []string{"", "mls", "MLS_", "ml-_", "_", "mls__"} {
		t.Run(prefix, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Errorf("New accepted the prefix %q", prefix)
				}
			}()
			newAPI(t, api.Config{Authenticators: map[string]api.Authenticator{prefix: testAuthenticators["mls_"]}})
		})
	}
}

// An operation that bypassed Register has no conventions applied, so the
// API refuses to serve it.
func TestUnregisteredOperation(t *testing.T) {
	ta := newAPI(t, api.Config{})
	huma.Register(ta.Huma(), huma.Operation{
		OperationID: "raw",
		Method:      http.MethodGet,
		Path:        "/api/v1/raw",
		Extensions:  map[string]any{"x-permission": api.Public},
	}, whoamiHandler)
	checkProblem(t, ta.get(t, "/api/v1/raw", ""), http.StatusInternalServerError, "internal_error")
	if logged := ta.logs.records(t, "an API operation wasn't registered with api.Register"); len(logged) != 1 {
		t.Errorf("log = %v, want the operation", logged)
	}
}

// A session-only operation refuses a user who authenticated with a
// personal access token, with a 403 session_required, before its handler
// runs, and says so in the OpenAPI document; it admits sessions as any
// other operation does (LATER-01).
func TestSessionOnly(t *testing.T) {
	ta := newAPI(t, api.Config{})
	var calls int
	for _, op := range []struct {
		path        string
		sessionOnly bool
	}{
		{"/api/v1/session-only", true},
		{"/api/v1/any-credential", false},
	} {
		api.Register(ta.API, api.Operation{
			Operation: huma.Operation{
				OperationID: "whoami" + strings.ReplaceAll(op.path, "/", "-"), Method: http.MethodGet, Path: op.path,
			},
			Permission:  api.Authenticated,
			SessionOnly: op.sessionOnly,
		}, func(ctx context.Context, in *struct{}) (*whoamiOutput, error) {
			calls++
			return whoamiHandler(ctx, in)
		})
	}

	checkStatus(t, ta.get(t, "/api/v1/session-only", userToken), http.StatusOK)
	checkStatus(t, ta.get(t, "/api/v1/any-credential", patToken), http.StatusOK)
	before := calls
	checkProblem(t, ta.get(t, "/api/v1/session-only", patToken), http.StatusForbidden, api.CodeSessionRequired)
	if calls != before {
		t.Error("the handler ran for a token")
	}
	// The access log names the token by its ID, beside its user.
	logged := ta.logs.records(t, "api request")
	if last := logged[len(logged)-1]; last["principal_id"] != testUser.ID || last["pat_id"] != testPATUser.Token.ID {
		t.Errorf("the access log of a token's request = %v, want its user and the token's ID", last)
	}
	checkProblem(t, ta.get(t, "/api/v1/session-only", ""), http.StatusUnauthorized, "unauthenticated")
	checkProblem(t, ta.get(t, "/api/v1/session-only", workerToken), http.StatusForbidden, "forbidden")

	doc := ta.OpenAPI()
	if !api.SessionOnly(doc.Paths["/api/v1/session-only"].Get) || api.SessionOnly(doc.Paths["/api/v1/any-credential"].Get) {
		t.Error("x-session-only isn't on the session-only operation alone")
	}
	defer func() {
		if recover() == nil {
			t.Error("a public session-only operation registered")
		}
	}()
	api.Register(ta.API, api.Operation{
		Operation:   huma.Operation{OperationID: "public-session", Method: http.MethodGet, Path: "/api/v1/public-session"},
		Permission:  api.Public,
		SessionOnly: true,
	}, whoamiHandler)
}

// With MFA required, a user without MFA gets a 403 mfa_enrollment_required
// from every operation for users but those that are BeforeMFAEnrollment,
// before the handler runs; a user with MFA, one whose credential leaves MFA
// to a provider, a public operation and a worker
// aren't affected; and without MFA required nothing is (LATER-05).
func TestMFAEnrollmentRequired(t *testing.T) {
	withMFA := testUser
	withMFA.MFAEnabled = true
	delegated := testUser
	delegated.MFADelegated = true
	authenticators := map[string]api.Authenticator{
		"mls_": api.AuthenticatorFunc(func(_ context.Context, token secret.Value) (request.Principal, error) {
			switch string(token.Reveal()) {
			case "mls_with-mfa":
				return withMFA, nil
			case "mls_delegated":
				return delegated, nil
			}
			return testUser, nil
		}),
		"mlw_": testAuthenticators["mlw_"],
	}
	for _, required := range []bool{true, false} {
		ta := newAPI(t, api.Config{MFARequired: required, Authenticators: authenticators})
		var calls int
		for _, op := range []struct {
			path, permission string
			before           bool
		}{
			{"/api/v1/enroll", api.Authenticated, true},
			{"/api/v1/projects-of-mine", api.Authenticated, false},
			{"/api/v1/users-read", "users.read", false},
			{"/api/v1/open", api.Public, false},
			{"/api/v1/for-workers", api.Worker, false},
		} {
			api.Register(ta.API, api.Operation{
				Operation: huma.Operation{
					OperationID: "whoami" + strings.ReplaceAll(op.path, "/", "-"), Method: http.MethodGet, Path: op.path,
				},
				Permission:          op.permission,
				BeforeMFAEnrollment: op.before,
			}, func(ctx context.Context, in *struct{}) (*whoamiOutput, error) {
				calls++
				return whoamiHandler(ctx, in)
			})
		}
		checkStatus(t, ta.get(t, "/api/v1/enroll", "mls_without"), http.StatusOK)
		checkStatus(t, ta.get(t, "/api/v1/open", "mls_without"), http.StatusOK)
		checkStatus(t, ta.get(t, "/api/v1/for-workers", workerToken), http.StatusOK)
		for _, path := range []string{"/api/v1/projects-of-mine", "/api/v1/users-read"} {
			checkStatus(t, ta.get(t, path, "mls_with-mfa"), http.StatusOK)
			checkStatus(t, ta.get(t, path, "mls_delegated"), http.StatusOK)
			before := calls
			res := ta.get(t, path, "mls_without")
			if required {
				checkProblem(t, res, http.StatusForbidden, api.CodeMFAEnrollmentRequired)
				if calls != before {
					t.Errorf("%s: the handler ran for a user who must enroll", path)
				}
			} else {
				checkStatus(t, res, http.StatusOK)
			}
		}
		doc := ta.OpenAPI()
		if !api.BeforeMFAEnrollment(doc.Paths["/api/v1/enroll"].Get) || api.BeforeMFAEnrollment(doc.Paths["/api/v1/projects-of-mine"].Get) {
			t.Error("x-before-mfa-enrollment isn't on the enrollment's operation alone")
		}
	}
}
