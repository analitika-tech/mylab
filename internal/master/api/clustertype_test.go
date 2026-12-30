package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/danielgtaylor/huma/v2"

	"github.com/analitika-tech/mylab/internal/master/api"
	"github.com/analitika-tech/mylab/internal/master/request"
)

// clusterTypes is a fake of the projects' cluster types: the project p1 is a
// Swarm project, p2 a Kubernetes one, and the user sees p1 and p2, not p3. p4 has
// no cluster (P44).
type clusterTypes struct {
	calls int
}

func (c *clusterTypes) ProjectClusterType(ctx context.Context, projectID string) (string, bool, error) {
	c.calls++
	if request.FromContext(ctx).Principal.ID != testUser.ID {
		return "", false, nil
	}
	switch projectID {
	case "p1":
		return api.ClusterSwarm, true, nil
	case "p2":
		return api.ClusterKubernetes, true, nil
	case "p4":
		return "bare-metal", true, nil
	case "p3":
		return api.ClusterKubernetes, false, nil
	}
	return "", false, nil
}

// An operation of one cluster type answers 422 cluster_type_mismatch in a
// project of the other, before its handler, and names both types; the
// document has its x-cluster-type. A project that the caller doesn't see
// reaches the handler, whose own check answers. An operation without a
// cluster type serves both.
func TestClusterTypeMismatch(t *testing.T) {
	ct := &clusterTypes{}
	ta := newAPI(t, api.Config{ClusterTypes: ct})
	type in struct {
		ProjectID string `path:"project_id"`
		Body      struct {
			Name string `json:"name" minLength:"3"`
		}
	}
	type out struct{ Body struct{ Ran string } }
	handled := 0
	register := func(id, path, clusterType string) {
		api.Register(ta.API, api.Operation{
			Operation:   huma.Operation{OperationID: id, Method: http.MethodPost, Path: path},
			Permission:  "stacks.create",
			ClusterType: clusterType,
		}, func(_ context.Context, i *in) (*out, error) {
			handled++
			o := &out{}
			o.Body.Ran = i.ProjectID
			return o, nil
		})
	}
	register("create-stack", "/api/v1/projects/{project_id}/stacks", api.ClusterSwarm)
	register("create-thing", "/api/v1/projects/{project_id}/things", "")

	post := func(path, body string) *httptest.ResponseRecorder {
		req := newRequest(t, http.MethodPost, path, body)
		req.Header.Set("Authorization", "Bearer "+userToken)
		rec := httptest.NewRecorder()
		ta.ServeHTTP(rec, req)
		return rec
	}
	// A body that the handler's validation would refuse: the cluster type
	// comes first.
	rec := post("/api/v1/projects/p2/stacks", `{"name": "x"}`)
	var p struct {
		Status int
		Code   string
		Detail string
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &p)
	if rec.Code != http.StatusUnprocessableEntity || p.Code != api.CodeClusterTypeMismatch ||
		p.Detail != "the project's type is kubernetes, and this endpoint is for swarm projects" || handled != 0 {
		t.Errorf("a Swarm endpoint in a Kubernetes project: %d %s, handled %d", rec.Code, rec.Body, handled)
	}
	if rec := post("/api/v1/projects/p4/stacks", `{"name": "x"}`); rec.Code != http.StatusUnprocessableEntity || handled != 0 {
		t.Errorf("a Swarm endpoint in a bare-metal project: %d %s, handled %d", rec.Code, rec.Body, handled)
	}
	if rec := post("/api/v1/projects/p1/stacks", `{"name": "web"}`); rec.Code != http.StatusOK || handled != 1 {
		t.Errorf("a Swarm endpoint in a Swarm project: %d %s", rec.Code, rec.Body)
	}
	if rec := post("/api/v1/projects/p3/stacks", `{"name": "web"}`); rec.Code != http.StatusOK || handled != 2 {
		t.Errorf("a project that the caller doesn't see reaches the handler: %d %s", rec.Code, rec.Body)
	}
	if rec := post("/api/v1/projects/p2/things", `{"name": "web"}`); rec.Code != http.StatusOK || handled != 3 {
		t.Errorf("an endpoint for both types in a Kubernetes project: %d %s", rec.Code, rec.Body)
	}

	doc, err := ta.Document()
	if err != nil {
		t.Fatal(err)
	}
	var d struct {
		Paths map[string]map[string]map[string]any
	}
	if err := json.Unmarshal(doc, &d); err != nil {
		t.Fatal(err)
	}
	if got := d.Paths["/api/v1/projects/{project_id}/stacks"]["post"]["x-cluster-type"]; got != "swarm" {
		t.Errorf("x-cluster-type of the Swarm endpoint = %v", got)
	}
	if got, ok := d.Paths["/api/v1/projects/{project_id}/things"]["post"]["x-cluster-type"]; ok {
		t.Errorf("x-cluster-type of an endpoint for both = %v, want none", got)
	}
}
