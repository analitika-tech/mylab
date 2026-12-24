package builtinsapi_test

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/analitika-tech/mylab/internal/master/api"
	"github.com/analitika-tech/mylab/internal/master/builtins"
	"github.com/analitika-tech/mylab/internal/master/builtins/builtinsapi"
	"github.com/analitika-tech/mylab/internal/master/request"
	"github.com/analitika-tech/mylab/internal/master/token"
	"github.com/analitika-tech/mylab/internal/platform/secret"
)

// user authenticates every mls_ token as one user.
type user struct{}

func (user) Authenticate(context.Context, secret.Value) (request.Principal, error) {
	return request.Principal{Kind: request.User, ID: "019ae182-3c00-7a1b-8c2d-3e4f5a6b7c8d", Method: request.MethodSession}, nil
}

// get serves a GET of the path as a signed-in user, and returns the status
// and the body.
func get(t *testing.T, a http.Handler, path string) (int, string) {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil)
	req.Header.Set("Authorization", "Bearer mls_anything")
	rec := httptest.NewRecorder()
	a.ServeHTTP(rec, req)
	return rec.Code, rec.Body.String()
}

// The built-ins are listed without their content, and each is read with it.
func TestBuiltins(t *testing.T) {
	a := api.New(api.Config{Authenticators: map[string]api.Authenticator{string(token.Session): user{}}}, slog.New(slog.DiscardHandler))
	builtinsapi.RegisterBuiltins(a, builtins.Default())

	status, body := get(t, a, builtinsapi.BuiltinsPath)
	var page api.Page[builtinsapi.BuiltinPlaybook]
	if status != http.StatusOK || json.Unmarshal([]byte(body), &page) != nil || page.NextCursor != nil ||
		len(page.Items) == 0 || strings.Contains(body, `"content"`) {
		t.Fatalf("GET %s = %d %s", builtinsapi.BuiltinsPath, status, body)
	}
	var keys []string
	var sc builtinsapi.BuiltinPlaybook
	for _, b := range page.Items {
		keys = append(keys, b.Key)
		if b.Key == "swarm-cluster" {
			sc = b
		}
	}
	if !slices.IsSorted(keys) || !slices.Contains(keys, "k3s-cluster") {
		t.Errorf("the built-ins are %q, want them sorted by key, k3s-cluster among them", keys)
	}
	if sc.Key != "swarm-cluster" || sc.ClusterType == nil || *sc.ClusterType != "swarm" || len(sc.Parameters) != 2 ||
		!reflect.DeepEqual(sc.Parameters[0], builtinsapi.BuiltinParameter{Name: "install_docker", Type: "bool", Default: true,
			Description: sc.Parameters[0].Description}) ||
		!reflect.DeepEqual(sc.Parameters[1], builtinsapi.BuiltinParameter{Name: "reset_failed_joins", Type: "bool", Default: false,
			Description: sc.Parameters[1].Description}) || len(sc.ExtraPermissions) != 0 {
		t.Errorf("swarm-cluster is listed as %+v", sc)
	}

	// A typed parameter shows its type, its fields and items, and its
	// constraints, recursively (RUN-11).
	status, body = get(t, a, builtinsapi.BuiltinsPath+"/postgres-server")
	var pg builtinsapi.BuiltinPlaybookDetail
	if status != http.StatusOK || json.Unmarshal([]byte(body), &pg) != nil {
		t.Fatalf("GET postgres-server = %d, %.200s", status, body)
	}
	i := slices.IndexFunc(pg.Parameters, func(p builtinsapi.BuiltinParameter) bool { return p.Name == "databases" })
	if i < 0 || pg.Parameters[i].Type != "list" || !pg.Parameters[i].Required || pg.Parameters[i].Items == nil ||
		pg.Parameters[i].Items.Type != "object" || len(pg.Parameters[i].Items.Fields) != 3 ||
		pg.Parameters[i].Items.Fields[1].Type != "secret" || pg.Parameters[i].Items.Fields[2].Default != float64(10) {
		t.Errorf("postgres-server's databases are %+v", pg.Parameters)
	}
	for _, want := range []string{`"type":"enum","default":null,"required":true`, `"values":["s3","posix","none"]`,
		`"when":{"field":"repo","values":["posix"]}`, `"format":"ipv4_cidr"`, `"min_length":20`} {
		if !strings.Contains(body, want) {
			t.Errorf("GET postgres-server lacks %s", want)
		}
	}

	status, body = get(t, a, builtinsapi.BuiltinsPath+"/swarm-cluster")
	var detail builtinsapi.BuiltinPlaybookDetail
	if status != http.StatusOK || json.Unmarshal([]byte(body), &detail) != nil ||
		!strings.Contains(detail.Content, "docker swarm") && !strings.Contains(detail.Content, "'swarm', 'init'") ||
		detail.ContentHash != sc.ContentHash {
		t.Errorf("GET swarm-cluster = %d, %.200s", status, body)
	}
	status, body = get(t, a, builtinsapi.BuiltinsPath+"/nope")
	if status != http.StatusNotFound || !strings.Contains(body, `"code":"builtin_playbook_not_found"`) {
		t.Errorf("GET nope = %d %s, want a 404 builtin_playbook_not_found", status, body)
	}
}
