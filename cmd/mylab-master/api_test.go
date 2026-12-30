package main

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2"

	"github.com/analitika-tech/mylab/internal/master/api"
	"github.com/analitika-tech/mylab/internal/master/notes"
	"github.com/analitika-tech/mylab/internal/platform/buildinfo"
)

// Every operation of the API declares its permission (DESIGN §5).
func TestAPIPermissions(t *testing.T) {
	a := newAPI(api.Config{}, slog.New(slog.DiscardHandler), services{})
	if err := api.CheckPermissions(a.OpenAPI()); err != nil {
		t.Error(err)
	}
}

// A personal access token can't manage its user's account (LATER-01): every
// operation under /api/v1/me but GET /api/v1/me and GET /api/v1/me/permissions
// is session-only, and so are the sign-out and the decisions on device
// logins, which a token mustn't turn into a session. The other operations
// aren't: a token works wherever a session does, otherwise.
func TestSessionOnlyOperations(t *testing.T) {
	a := newAPI(api.Config{}, slog.New(slog.DiscardHandler), services{})
	readable := []string{"GET /api/v1/me", "GET /api/v1/me/permissions"}
	others := []string{
		"POST /api/v1/auth/sign-out",
		"POST /api/v1/auth/device-logins/preview",
		"POST /api/v1/auth/device-logins/approve",
		"POST /api/v1/auth/device-logins/deny",
	}
	seen := 0
	for path, item := range a.OpenAPI().Paths {
		for method, op := range map[string]*huma.Operation{
			"GET": item.Get, "PUT": item.Put, "POST": item.Post, "PATCH": item.Patch, "DELETE": item.Delete,
		} {
			if op == nil {
				continue
			}
			key := method + " " + path
			under := path == "/api/v1/me" || strings.HasPrefix(path, "/api/v1/me/")
			want := under && !slices.Contains(readable, key) || slices.Contains(others, key)
			if want {
				seen++
			}
			if got := api.SessionOnly(op); got != want {
				t.Errorf("%s: x-session-only is %v, want %v", key, got, want)
			}
		}
	}
	if seen < 20 {
		t.Errorf("only %d session-only operations: the paths moved?", seen)
	}
}

// TestBeforeMFAEnrollmentOperations pins the operations that a user without
// MFA may call while MFA is required (LATER-05): reading their account,
// enrolling, and signing out. Every other one is a 403
// mfa_enrollment_required for them.
func TestBeforeMFAEnrollmentOperations(t *testing.T) {
	a := newAPI(api.Config{}, slog.New(slog.DiscardHandler), services{})
	want := []string{
		"GET /api/v1/me",
		"POST /api/v1/auth/sign-out",
		"POST /api/v1/me/mfa/totp",
		"POST /api/v1/me/mfa/totp/confirm",
	}
	var got []string
	for path, item := range a.OpenAPI().Paths {
		for method, op := range map[string]*huma.Operation{
			"GET": item.Get, "PUT": item.Put, "POST": item.Post, "PATCH": item.Patch, "DELETE": item.Delete,
		} {
			if op != nil && api.BeforeMFAEnrollment(op) {
				got = append(got, method+" "+path)
			}
		}
	}
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Errorf("the operations before MFA enrollment are %q, want %q", got, want)
	}
}

// No GET operation takes a token (DESIGN §6.3): GET requests end up in logs
// and browser histories, and links in emails are fetched by mail scanners.
// Tokens travel in the bodies of POST requests, and in the Authorization
// header. A parameter whose name ends in "token" takes one, while one such
// as {join_token_id} names a token by its ID.
func TestAPIGetTakesNoToken(t *testing.T) {
	a := newAPI(api.Config{}, slog.New(slog.DiscardHandler), services{})
	gets := 0
	for path, item := range a.OpenAPI().Paths {
		op := item.Get
		if op == nil {
			continue
		}
		gets++
		for _, p := range op.Parameters {
			if name := strings.ToLower(strings.ReplaceAll(p.Name, "-", "_")); strings.HasSuffix(name, "token") {
				t.Errorf("GET %s takes the %s parameter %s", path, p.In, p.Name)
			}
		}
		if op.RequestBody != nil {
			t.Errorf("GET %s takes a body", path)
		}
	}
	if gets == 0 {
		t.Fatal("the API has no GET operation")
	}
}

// The descriptions of the operations that make, change or show platform
// variables have the notes that say what that does to the projects, word for
// word (DESIGN §10, RES-07): the web UI's pages have them too.
func TestPlatformVariableNotes(t *testing.T) {
	const change = "Changing or deleting a platform variable affects every project that uses it. Running services keep " +
		"the old value until each stack is redeployed, and after a deletion, runs and deploys that need the variable " +
		"are refused."
	const override = "If a project has its own variable with the same name, the project's value wins."
	doc, err := newAPI(api.Config{Version: buildinfo.DevVersion}, slog.New(slog.DiscardHandler), services{}).Document()
	if err != nil {
		t.Fatal(err)
	}
	var parsed struct {
		Paths map[string]map[string]struct {
			Description string `json:"description"`
		} `json:"paths"`
	}
	if err := json.Unmarshal(doc, &parsed); err != nil {
		t.Fatal(err)
	}
	const platform, project = "/api/v1/platform-variables", "/api/v1/projects/{project_id}"
	for _, tc := range []struct {
		method, path string
		notes        []string
	}{
		{"get", platform, []string{change, override}},
		{"post", platform, []string{change, override}},
		{"get", platform + "/{name}", []string{change, override}},
		{"patch", platform + "/{name}", []string{change, override}},
		{"delete", platform + "/{name}", []string{change, override}},
		{"get", project + "/platform-variables", []string{change, override}},
		{"post", project + "/variables", []string{override}},
		{"delete", project + "/variables/{name}", []string{override, "Once its own is deleted, the project gets the platform's value"}},
	} {
		got := parsed.Paths[tc.path][tc.method].Description
		for _, note := range tc.notes {
			if !strings.Contains(got, note) {
				t.Errorf("the description of %s %s is %q, which lacks the note %q", tc.method, tc.path, got, note)
			}
		}
	}
}

func TestOpenAPICommand(t *testing.T) {
	want, err := newAPI(api.Config{Version: buildinfo.DevVersion}, slog.New(slog.DiscardHandler), services{}).Document()
	if err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(t.TempDir(), "openapi.json")
	// An existing file is replaced.
	if err := os.WriteFile(out, []byte("stale"), 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	env := environment{stdout: &stdout, stderr: &stderr, lookup: func(string) (string, bool) { return "", false }}
	if code := run(t.Context(), []string{"openapi", "--out", out}, env); code != exitOK {
		t.Fatalf("openapi --out = %d; stderr: %s", code, stderr.String())
	}
	got, err := os.ReadFile(out) //nolint:gosec // G304: the test's own temporary file.
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("openapi --out wrote:\n%s\nwant the API's document:\n%s", got, want)
	}
	if stdout.Len() != 0 {
		t.Errorf("openapi --out printed %q", stdout.String())
	}

	stdout.Reset()
	if code := run(t.Context(), []string{"openapi"}, env); code != exitOK {
		t.Fatalf("openapi = %d; stderr: %s", code, stderr.String())
	}
	if !bytes.Equal(stdout.Bytes(), want) {
		t.Error("openapi printed something else than the API's document")
	}

	env.stdout = io.Discard
	if code := run(t.Context(), []string{"openapi", "--out", filepath.Join(t.TempDir(), "missing", "openapi.json")}, env); code != exitError {
		t.Errorf("openapi --out into a missing directory = %d, want %d", code, exitError)
	}
}

// The project operations that belong to one cluster type declare it in
// x-cluster-type (K8S-01): those under P/stacks, P/services, P/tasks and
// P/cluster/stacks are Swarm's, and those under P/resources Kubernetes'. A
// new operation there without one fails here.
func TestClusterTypes(t *testing.T) {
	a := newAPI(api.Config{}, slog.New(slog.DiscardHandler), services{})
	typed := map[string]string{
		"/stacks": api.ClusterSwarm, "/services": api.ClusterSwarm, "/tasks": api.ClusterSwarm,
		"/cluster/stacks": api.ClusterSwarm, "/resources": api.ClusterKubernetes,
		"/ci-jobs": api.ClusterBareMetal,
	}
	checked := 0
	for path, item := range a.OpenAPI().Paths {
		rest, ok := strings.CutPrefix(path, api.ProjectPath)
		if !ok {
			continue
		}
		for _, op := range []*huma.Operation{item.Get, item.Post, item.Put, item.Patch, item.Delete} {
			if op == nil {
				continue
			}
			got, _ := op.Extensions["x-cluster-type"].(string)
			for prefix, want := range typed {
				if rest == prefix || strings.HasPrefix(rest, prefix+"/") {
					checked++
					if got != want {
						t.Errorf("%s %s: x-cluster-type is %q, want %q", op.Method, path, got, want)
					}
				}
			}
		}
	}
	if checked == 0 {
		t.Error("no operation under the typed paths")
	}
}

// The get of each type of resource that notes reference shows the notes that
// reference it (NOTE-03). A type that notes reference, without its gets
// here, fails, as does a get whose answer has no notes.
func TestGetsShowNotes(t *testing.T) {
	gets := map[string][]string{
		notes.RefVariable: {"get-variable"}, notes.RefRegistry: {"get-registry"}, notes.RefSSHKey: {"get-ssh-key"},
		notes.RefServer: {"get-server"}, notes.RefStack: {"get-stack"}, notes.RefResource: {"get-resource"},
		notes.RefNamespace: {"get-namespace"}, notes.RefPlaybook: {"get-playbook"},
		notes.RefWebhook:    {"get-service-webhook", "get-workload-webhook"},
		notes.RefDeployment: {"get-deployment"}, notes.RefWorker: {"get-worker"},
		// A join token has no get: the notes' list finds its notes.
		notes.RefJoinToken:        nil,
		notes.RefPlatformVariable: {"get-platform-variable"}, notes.RefPlatformPlaybook: {"get-platform-playbook"},
		notes.RefUser: {"get-user"}, notes.RefProject: {"get-project"},
	}
	doc := newAPI(api.Config{}, slog.New(slog.DiscardHandler), services{}).OpenAPI()
	ops := map[string]*huma.Operation{}
	for _, item := range doc.Paths {
		for _, op := range []*huma.Operation{item.Get, item.Post, item.Put, item.Patch, item.Delete} {
			if op != nil {
				ops[op.OperationID] = op
			}
		}
	}
	for _, typ := range notes.RefTypes() {
		ids, ok := gets[typ]
		if !ok {
			t.Errorf("notes reference the type %s, whose gets aren't listed here", typ)
		}
		for _, id := range ids {
			op := ops[id]
			if op == nil {
				t.Errorf("%s: no such operation", id)
				continue
			}
			schema := op.Responses["200"].Content["application/json"].Schema
			if schema.Ref != "" {
				schema = doc.Components.Schemas.SchemaFromRef(schema.Ref)
			}
			if !slices.Contains(schema.Required, "notes") {
				t.Errorf("%s answers without notes", id)
			}
		}
	}
}
