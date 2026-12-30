package api_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/analitika-tech/mylab/internal/master/api"
	"github.com/analitika-tech/mylab/internal/master/ratelimit"
)

func TestRegisterChecksConventions(t *testing.T) {
	op := func(path, permission string) api.Operation {
		return api.Operation{
			Operation:  huma.Operation{OperationID: "op", Method: http.MethodPost, Path: path},
			Permission: permission,
		}
	}
	tests := []struct {
		name string
		op   api.Operation
		want string // in the panic's message
	}{
		{"no permission", op("/api/v1/servers", ""), "no permission"},
		{"unknown special permission", op("/api/v1/servers", "admin"), `unknown permission "admin"`},
		{"permission in uppercase", op("/api/v1/servers", "Servers.Read"), `invalid permission "Servers.Read"`},
		// Three parts are a form of the catalog's, as alerts.checks.manage
		// (ALR-04); four aren't.
		{"permission with three dots", op("/api/v1/servers", "servers.read.all.now"), "invalid permission"},
		{"permission of three parts outside the catalog", op("/api/v1/servers", "servers.read.all"),
			`unknown permission "servers.read.all": the catalog doesn't have it`},
		{"permission without an action", op("/api/v1/servers", "servers."), "invalid permission"},
		{"permission outside the catalog", op("/api/v1/projects/{project_id}/servers", "servers.reboot"),
			`unknown permission "servers.reboot": the catalog doesn't have it`},
		{"project permission outside a project", op("/api/v1/servers", "servers.read"),
			"servers.read is a project permission, which only the operations under /api/v1/projects/{project_id} declare"},
		{"platform permission in a project", op("/api/v1/projects/{project_id}/users", "users.read"),
			"users.read is a platform permission, but the operations under /api/v1/projects/{project_id} declare a project permission"},
		{"platform permission on a project", op("/api/v1/projects/{project_id}", "projects.create"), "is a platform permission"},
		{"special value in a project", op("/api/v1/projects/{project_id}/servers", api.Authenticated),
			"authenticated isn't a project permission"},
		{"path outside the API", op("/v1/servers", api.Authenticated), "isn't under /api/v1/"},
		{"the API's root", op("/api/v1", api.Authenticated), "isn't under /api/v1/"},
		{"path parameter in camelCase", op("/api/v1/projects/{projectId}", api.Authenticated), "{projectId} isn't snake_case"},
		{"path parameter in kebab-case", op("/api/v1/projects/{project-id}", api.Authenticated), "isn't snake_case"},
		{"bare id", op("/api/v1/projects/{id}", api.Authenticated), "{id} doesn't name its resource"},
		{"unclosed path parameter", op("/api/v1/projects/{project_id", api.Authenticated), "no closing }"},
		{"negative body limit", func() api.Operation {
			o := op("/api/v1/servers", api.Authenticated)
			o.MaxBodyBytes = -1
			return o
		}(), "MaxBodyBytes is negative"},
		{"an unknown cluster type", func() api.Operation {
			o := op("/api/v1/projects/{project_id}/stacks", "stacks.read")
			o.ClusterType = "nomad"
			return o
		}(), `the cluster type "nomad" isn't swarm, kubernetes or bare-metal`},
		{"a cluster type outside a project", func() api.Operation {
			o := op("/api/v1/servers", api.Authenticated)
			o.ClusterType = api.ClusterSwarm
			return o
		}(), "only the operations under /api/v1/projects/{project_id} declare a cluster type"},
		{"public and idempotent", func() api.Operation {
			o := op("/api/v1/servers", api.Public)
			o.Idempotent = true
			return o
		}(), "a public operation can't be idempotent"},
		{"invalid rate limit", func() api.Operation {
			o := op("/api/v1/servers", api.Public)
			o.RateLimits = []api.RateLimit{{Limit: ratelimit.Limit{Count: 0, Per: time.Minute}}}
			return o
		}(), "invalid limit"},
		{"rest of the path without a parameter at its end", func() api.Operation {
			o := op("/api/v1/docs/{version}/pages", api.Public)
			o.RestOfPath = true
			return o
		}(), "RestOfPath needs a path that ends with a parameter"},
		{"invalid rate limit key", func() api.Operation {
			o := op("/api/v1/servers", api.Public)
			o.RateLimits = []api.RateLimit{{Limit: ratelimit.Limit{Count: 1, Per: time.Minute}, By: 7}}
			return o
		}(), "invalid rate limit key"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ta := newAPI(t, api.Config{})
			defer func() {
				v := recover()
				if v == nil {
					t.Fatal("Register accepted the operation")
				}
				if msg := fmt.Sprint(v); !strings.Contains(msg, tt.want) || !strings.HasPrefix(msg, "api: POST "+tt.op.Path+": ") {
					t.Errorf("Register panicked with %q, want %q in it, after the method and the path", msg, tt.want)
				}
			}()
			api.Register(ta.API, tt.op, func(context.Context, *struct{}) (*errorOutput, error) {
				return nil, nil
			})
		})
	}
}

func TestRegisterChecksSharedRateLimits(t *testing.T) {
	shared := api.RateLimit{Limit: ratelimit.Limit{Count: 10, Per: time.Minute}, By: api.PerPrincipal, Shared: "tests"}
	register := func(ta *testAPI, path string, rl api.RateLimit) {
		api.Register(ta.API, api.Operation{
			Operation:  huma.Operation{OperationID: path, Method: http.MethodPost, Path: path},
			Permission: api.Authenticated,
			RateLimits: []api.RateLimit{rl},
		}, func(context.Context, *struct{}) (*errorOutput, error) {
			return nil, nil
		})
	}
	other := shared
	other.Count = 20
	byIP := shared
	byIP.By = api.PerClientIP
	tests := []struct {
		name          string
		first, second api.RateLimit
		want          string
	}{
		{"count", shared, other, `the shared rate limit "tests" is 10 per 1m0s for each principal elsewhere`},
		{"key", byIP, shared, `the shared rate limit "tests" is 10 per 1m0s for each client IP address elsewhere`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ta := newAPI(t, api.Config{})
			register(ta, "/api/v1/one", tt.first)
			defer func() {
				if msg, want := fmt.Sprint(recover()), "api: POST /api/v1/two: "+tt.want; msg != want {
					t.Errorf("Register panicked with %q, want %q", msg, want)
				}
			}()
			register(ta, "/api/v1/two", tt.second)
		})
	}

	// A limit of another name may differ, and each API has its own.
	ta := newAPI(t, api.Config{})
	register(ta, "/api/v1/one", shared)
	register(ta, "/api/v1/two", shared)
	elsewhere := other
	elsewhere.Shared = "probes"
	register(ta, "/api/v1/three", elsewhere)
	register(newAPI(t, api.Config{}), "/api/v1/one", other)
}

func TestRegisterAcceptsConventions(t *testing.T) {
	ta := newAPI(t, api.Config{})
	for i, op := range []struct{ path, permission string }{
		{"/api/v1/projects/{project_id}/servers/{server_id}", "servers.read"},
		{"/api/v1/projects/{project_id}", "project.read"},
		{"/api/v1/projects", "projects.create"},
		{"/api/v1/projects-archive/{project_id}", "users.read"},
		{"/api/v1/worker/downloads/{os}/{arch}", api.JoinTokenOrAuthenticated},
		{"/api/v1/builtin-playbooks/{key}", api.Authenticated},
		{"/api/v1/pipelines/{v2}", api.Public},
	} {
		api.Register(ta.API, api.Operation{
			Operation:  huma.Operation{OperationID: fmt.Sprintf("op-%d", i), Method: http.MethodGet, Path: op.path},
			Permission: op.permission,
		}, whoamiHandler)
	}
	if err := api.CheckPermissions(ta.OpenAPI()); err != nil {
		t.Error(err)
	}
}

func TestCheckPermissions(t *testing.T) {
	const project = "/api/v1/projects/{project_id}/raw"
	tests := []struct {
		name       string
		path       string
		extensions map[string]any
		want       string
	}{
		{"no x-permission", "/api/v1/raw", nil, "GET /api/v1/raw: no x-permission"},
		{"unknown special value", "/api/v1/raw", map[string]any{"x-permission": "everyone"}, `GET /api/v1/raw: unknown permission "everyone"`},
		{"invalid permission", "/api/v1/raw", map[string]any{"x-permission": "servers"}, "GET /api/v1/raw: unknown permission"},
		{"not a string", "/api/v1/raw", map[string]any{"x-permission": true}, "GET /api/v1/raw: x-permission is a bool"},
		{"permission outside the catalog", project, map[string]any{"x-permission": "playbooks.run"},
			`GET ` + project + `: unknown permission "playbooks.run": the catalog doesn't have it`},
		{"project permission outside a project", "/api/v1/raw", map[string]any{"x-permission": "stacks.read"},
			"GET /api/v1/raw: stacks.read is a project permission"},
		{"platform permission in a project", project, map[string]any{"x-permission": "roles.manage"},
			"GET " + project + ": roles.manage is a platform permission"},
		{"special value in a project", project, map[string]any{"x-permission": api.Authenticated},
			"GET " + project + ": authenticated isn't a project permission"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ta := newAPI(t, api.Config{})
			huma.Register(ta.Huma(), huma.Operation{
				OperationID: "raw",
				Method:      http.MethodGet,
				Path:        tt.path,
				Extensions:  tt.extensions,
			}, whoamiHandler)
			err := api.CheckPermissions(ta.OpenAPI())
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("CheckPermissions = %v, want an error with %q", err, tt.want)
			}
		})
	}
}

// documented is what the document says about an operation.
type documented struct {
	Permission string                `json:"x-permission"`
	Security   []map[string][]string `json:"security"`
	Parameters []struct {
		Name string `json:"name"`
		In   string `json:"in"`
	} `json:"parameters"`
	Responses map[string]struct {
		Content map[string]any `json:"content"`
	} `json:"responses"`
}

func documentedOp(t *testing.T, ta *testAPI, method, path string) documented {
	t.Helper()
	raw, err := ta.Document()
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Paths map[string]map[string]documented `json:"paths"`
	}
	decodeJSON(t, raw, &doc)
	op, ok := doc.Paths[path][strings.ToLower(method)]
	if !ok {
		t.Fatalf("the document has no %s %s", method, path)
	}
	return op
}

func (d documented) statuses() []string {
	var s []string
	for status := range d.Responses {
		s = append(s, status)
	}
	slices.Sort(s)
	return s
}

func TestDocumentedOperations(t *testing.T) {
	ta := newAPI(t, api.Config{})
	api.Register(ta.API, api.Operation{
		Operation: huma.Operation{
			OperationID: "start-run", Method: http.MethodPost, Path: "/api/v1/projects/{project_id}/runs",
			DefaultStatus: http.StatusAccepted, Errors: []int{http.StatusNotFound, http.StatusConflict},
		},
		Permission: "playbook_runs.execute",
		Idempotent: true,
		RateLimits: []api.RateLimit{{Limit: ratelimit.Limit{Count: 10, Per: time.Minute}}},
	}, func(context.Context, *startRunInput) (*startRunOutput, error) { return nil, nil })

	ping := documentedOp(t, ta, http.MethodGet, "/api/v1/ping")
	if ping.Permission != api.Public || ping.Security != nil {
		t.Errorf("ping has the permission %q and the security %v, want public and none", ping.Permission, ping.Security)
	}
	if got, want := ping.statuses(), []string{"200", "500"}; !slices.Equal(got, want) {
		t.Errorf("ping's responses are %v, want %v", got, want)
	}

	run := documentedOp(t, ta, http.MethodPost, "/api/v1/projects/{project_id}/runs")
	if run.Permission != "playbook_runs.execute" {
		t.Errorf("x-permission = %q, want playbook_runs.execute", run.Permission)
	}
	if len(run.Security) != 1 || run.Security[0]["bearerAuth"] == nil {
		t.Errorf("security = %v, want bearerAuth", run.Security)
	}
	if got, want := run.statuses(), []string{"202", "401", "403", "404", "409", "422", "429", "500"}; !slices.Equal(got, want) {
		t.Errorf("responses = %v, want %v", got, want)
	}
	for status, resp := range run.Responses {
		if _, ok := resp.Content["application/problem+json"]; !ok && status != "202" {
			t.Errorf("the response %s isn't a problem: %v", status, resp.Content)
		}
	}
	var params []string
	for _, p := range run.Parameters {
		params = append(params, p.In+" "+p.Name)
	}
	slices.Sort(params)
	if want := []string{"header Idempotency-Key", "path project_id"}; !slices.Equal(params, want) {
		t.Errorf("parameters = %v, want %v", params, want)
	}
}

func decodeJSON(t *testing.T, data []byte, v any) {
	t.Helper()
	if err := json.Unmarshal(data, v); err != nil {
		t.Fatal(err)
	}
}

// An operation with RestOfPath gets the rest of the path in its last
// parameter, with its slashes as they are or escaped, and the OpenAPI
// document shows the parameter as any other, and names it in
// x-rest-of-path.
func TestRestOfPath(t *testing.T) {
	ta := newAPI(t, api.Config{})
	type input struct {
		Version string `path:"version"`
		Path    string `path:"path"`
	}
	type output struct {
		Body struct {
			Version string `json:"version"`
			Path    string `json:"path"`
		}
	}
	api.Register(ta.API, api.Operation{
		Operation:  huma.Operation{OperationID: "get-page", Method: http.MethodGet, Path: "/api/v1/docs/{version}/pages/{path}"},
		Permission: api.Public,
		RestOfPath: true,
	}, func(_ context.Context, in *input) (*output, error) {
		out := &output{}
		out.Body.Version, out.Body.Path = in.Version, in.Path
		return out, nil
	})
	for target, want := range map[string]string{
		"/api/v1/docs/current/pages/index":                 "index",
		"/api/v1/docs/current/pages/guides/deploy-a-stack": "guides/deploy-a-stack",
		"/api/v1/docs/current/pages/guides%2Fdeploy":       "guides/deploy",
	} {
		rec := ta.get(t, target, "")
		var got struct{ Version, Path string }
		_ = json.Unmarshal(rec.Body.Bytes(), &got)
		if rec.Code != http.StatusOK || got.Version != "current" || got.Path != want {
			t.Errorf("%s = %d %s", target, rec.Code, rec.Body)
		}
	}
	item, ok := ta.OpenAPI().Paths["/api/v1/docs/{version}/pages/{path}"]
	if !ok {
		t.Fatal("the document lacks the path")
	}
	if got := item.Get.Extensions["x-rest-of-path"]; got != "path" {
		t.Errorf("x-rest-of-path = %v, want path", got)
	}
}
