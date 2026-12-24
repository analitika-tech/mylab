package kubernetes

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/analitika-tech/myLab/protocol"
	"github.com/analitika-tech/myLab/protocol/mux"
)

// runRestart runs k8s.restart_workload, and returns its output and end.
func runRestart(t *testing.T, m *mux.Mux, req protocol.KubeRestartRequest) (string, protocol.KubeRestartEnd, error) {
	t.Helper()
	c, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	st, err := mux.Open(c, m, protocol.K8sRestartWorkload, req)
	if err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	for {
		item, err := st.Recv()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return out.String(), protocol.KubeRestartEnd{}, err
		}
		out.WriteString(item.Text)
	}
	end, err := st.End()
	return out.String(), end, err
}

// A restart applies the pod template's restartedAt annotation, and nothing
// else, as its own field manager, then waits for the rollout.
func TestRestartWorkload(t *testing.T) {
	f, m := deployDriver(t)
	if _, _, err := runApply(t, m, deployRequest(t, "deploy")); err != nil {
		t.Fatal(err)
	}
	out, end, err := runRestart(t, m, protocol.KubeRestartRequest{ProjectID: "p1", ResourceID: "r1", Namespace: "shop",
		Kind: "deployment", Name: "web"})
	if err != nil {
		t.Fatal(err)
	}
	if _, perr := time.Parse(time.RFC3339, end.RestartedAt); perr != nil {
		t.Errorf("the end is %+v", end)
	}
	want := "Deployment shop/web: restarting its pods: kubectl.kubernetes.io/restartedAt set to " + end.RestartedAt + "\n" +
		"Deployment shop/web: 1 of 1 updated, 1 available\nDeployment shop/web: restarted\n"
	if out != want {
		t.Errorf("the output is\n%s\nwant\n%s", out, want)
	}
	f.mu.Lock()
	applied := f.objects[clusterKey("deployments", "shop", "web")].DeepCopy()
	f.mu.Unlock()
	at, _, _ := unstructured.NestedString(applied.Object, "spec", "template", "metadata", "annotations",
		protocol.AnnotationRestartedAt)
	if _, hasContainers, _ := unstructured.NestedSlice(applied.Object, "spec", "template", "spec", "containers"); at != end.RestartedAt ||
		hasContainers {
		t.Errorf("the restart applied %v", applied.Object)
	}
}

// A restart takes a workload of the resource, of the kinds that it knows.
func TestRestartWorkloadRefuses(t *testing.T) {
	_, m := deployDriver(t)
	if _, _, err := runApply(t, m, deployRequest(t, "deploy")); err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		req  protocol.KubeRestartRequest
		code string
	}{
		"another resource's": {protocol.KubeRestartRequest{ResourceID: "r2", Namespace: "shop", Kind: "Deployment", Name: "web"},
			protocol.CodeNotFound},
		"one that isn't there": {protocol.KubeRestartRequest{ResourceID: "r1", Namespace: "shop", Kind: "Deployment", Name: "api"},
			protocol.CodeNotFound},
		"a Service": {protocol.KubeRestartRequest{ResourceID: "r1", Namespace: "shop", Kind: "Service", Name: "web"},
			protocol.CodeBadRequest},
		"no resource": {protocol.KubeRestartRequest{Namespace: "shop", Kind: "Deployment", Name: "web"},
			protocol.CodeBadRequest},
	} {
		_, _, err := runRestart(t, m, c.req)
		if pe, ok := errors.AsType[*protocol.Error](err); !ok || pe.Code != c.code {
			t.Errorf("%s: %v, want %s", name, err, c.code)
		}
	}
}
