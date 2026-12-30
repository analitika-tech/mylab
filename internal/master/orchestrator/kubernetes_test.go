package orchestrator_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/analitika-tech/mylab/internal/master/apperr"
	"github.com/analitika-tech/mylab/internal/master/orchestrator"
	"github.com/analitika-tech/mylab/internal/master/projects"
	"github.com/analitika-tech/mylab/internal/master/servers"
	"github.com/analitika-tech/mylab/protocol"
	"github.com/analitika-tech/mylab/protocol/mux"
)

// kubeWorker is a connected worker of a Kubernetes project that answers
// k8s.list_namespaces with its own name as the namespace's, or err.
func kubeWorker(t *testing.T, id, serverID string, err error) *fakeWorker {
	t.Helper()
	w := &fakeWorker{id: id, serverID: serverID, kube: protocol.KubernetesReady,
		serves: []string{protocol.CmdK8sListNamespaces, protocol.CmdK8sLogs},
		queries: map[string]func(context.Context, json.RawMessage) (any, error){
			protocol.CmdK8sListNamespaces: func(context.Context, json.RawMessage) (any, error) {
				if err != nil {
					return nil, err
				}
				return protocol.KubeNamespaceList{Items: []protocol.KubeNamespace{{Name: id}}}, nil
			},
		},
		logs: nil,
	}
	connect(t, w)
	return w
}

func kubeServers() fakeServers {
	return fakeServers{{ID: "s1", Name: "vm-5", ClusterRole: servers.ClusterRoleManager},
		{ID: "s2", Name: "vm-6", ClusterRole: servers.ClusterRoleWorker},
		{ID: "s3", Name: "vm-7", ClusterRole: servers.ClusterRoleManager},
		{ID: "s4", Name: "pg", ClusterRole: servers.ClusterRoleDatabase}}
}

func listNamespaces(t *testing.T, k *orchestrator.Kubernetes) (string, orchestrator.Target, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	l, target, err := orchestrator.KubernetesCall(ctx, k, "p1", protocol.K8sListNamespaces, protocol.Empty{})
	if err != nil {
		return "", target, err
	}
	return l.Items[0].Name, target, nil
}

// A k8s.* command goes to any connected worker that advertises it, by its
// server's name, whatever its server's cluster role, but a database
// server's, which is in no cluster (RES-09); the one that answered last
// keeps it; a worker that can't reach the cluster is skipped for the next
// one.
func TestKubernetesRouting(t *testing.T) {
	gw := &fakeGateway{}
	k := orchestrator.NewKubernetes(gw, kubeServers(), slog.New(slog.DiscardHandler))
	if _, _, err := listNamespaces(t, k); !errors.Is(err, orchestrator.ErrNoKubernetesWorker) {
		t.Errorf("a project without a worker = %v, want ErrNoKubernetesWorker", err)
	}
	if e, ok := errors.AsType[*apperr.Error](orchestrator.ErrNoKubernetesWorker); !ok || e.Code != "cluster_unavailable" {
		t.Errorf("ErrNoKubernetesWorker is %v", orchestrator.ErrNoKubernetesWorker)
	}

	agent := kubeWorker(t, "w-agent", "s2", nil)
	agent.kube = protocol.KubernetesAbsent
	gw.workers = []*fakeWorker{agent}
	if _, _, err := listNamespaces(t, k); !errors.Is(err, orchestrator.ErrNoKubernetesWorker) {
		t.Errorf("a project whose worker has no Kubernetes = %v", err)
	}

	// A database server's worker never serves the cluster, even with a
	// kubeconfig of its own.
	gw.workers = []*fakeWorker{agent, kubeWorker(t, "w-pg", "s4", nil)}
	if _, _, err := listNamespaces(t, k); !errors.Is(err, orchestrator.ErrNoKubernetesWorker) {
		t.Errorf("a project whose ready worker is a database server's = %v", err)
	}

	w7 := kubeWorker(t, "w7", "s3", nil)
	w5 := kubeWorker(t, "w5", "s1", protocol.Errorf(protocol.CodeClusterUnavailable, "the API server doesn't answer"))
	gw.workers = []*fakeWorker{agent, w7, w5}
	got, target, err := listNamespaces(t, k)
	if err != nil || got != "w7" || target.ServerName != "vm-7" {
		t.Fatalf("the read went to %q (%+v), %v; want vm-5's worker skipped for vm-7's", got, target, err)
	}
	// vm-7's answered last: it keeps the reads, though vm-5's is first by
	// name, and now answers.
	gw.workers[2] = kubeWorker(t, "w5", "s1", nil)
	if got, _, err := listNamespaces(t, k); err != nil || got != "w7" {
		t.Errorf("the next read went to %q, %v; want vm-7's, which answered last", got, err)
	}
}

// The workers' errors map to the API's.
func TestKubernetesErrors(t *testing.T) {
	for _, tt := range []struct {
		err  error
		code string
	}{
		{protocol.Errorf(protocol.CodeClusterForbidden, "re-run k3s-cluster"), "cluster_forbidden"},
		{protocol.Errorf(protocol.CodeNotFound, "the cluster has no pod web/x"), "not_found"},
		{protocol.Errorf(protocol.CodeBadRequest, "bad name"), "validation_failed"},
		{protocol.Errorf(protocol.CodeClusterUnavailable, "still loading"), "cluster_unavailable"},
	} {
		gw := &fakeGateway{workers: []*fakeWorker{kubeWorker(t, "w5", "s1", tt.err)}}
		k := orchestrator.NewKubernetes(gw, kubeServers(), slog.New(slog.DiscardHandler))
		_, _, err := listNamespaces(t, k)
		if e, ok := errors.AsType[*apperr.Error](err); !ok || e.Code != tt.code {
			t.Errorf("%v = %v, want %s", tt.err, err, tt.code)
		}
	}
}

// A stream opens on a worker that advertises it.
func TestKubernetesOpen(t *testing.T) {
	w := &fakeWorker{id: "w5", serverID: "s1", kube: protocol.KubernetesReady, serves: []string{protocol.CmdK8sLogs},
		extra: func(m *mux.Mux) {
			mux.HandleStream(m, protocol.K8sLogs, func(_ context.Context, req protocol.KubeLogsRequest,
				items mux.Items[protocol.LogBatch]) (protocol.LogsEnd, error) {
				err := items.Send(protocol.LogBatch{Lines: []protocol.LogLine{{Text: req.Pod, Stream: protocol.StreamCombined}}})
				return protocol.LogsEnd{Lines: 1}, err
			})
		}}
	connect(t, w)
	gw := &fakeGateway{workers: []*fakeWorker{w}}
	k := orchestrator.NewKubernetes(gw, kubeServers(), slog.New(slog.DiscardHandler))
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	st, target, err := orchestrator.KubernetesOpen(ctx, k, "p1", protocol.K8sLogs, protocol.KubeLogsRequest{Namespace: "web", Pod: "db-0"})
	if err != nil || target.ServerName != "vm-5" {
		t.Fatalf("KubernetesOpen = %+v, %v", target, err)
	}
	defer st.Close()
	if b, err := st.Recv(); err != nil || b.Lines[0].Text != "db-0" {
		t.Errorf("the stream's item is %+v, %v", b, err)
	}
	if _, err := st.Recv(); !errors.Is(err, io.EOF) {
		t.Errorf("the stream's end = %v", err)
	}
}

// For finds the Kubernetes orchestrator once With adds it, and before,
// a Kubernetes project's cluster isn't supported.
func TestOrchestratorsFor(t *testing.T) {
	gw := &fakeGateway{}
	o := orchestrator.New(orchestrator.NewSwarm(gw, kubeServers(), slog.New(slog.DiscardHandler)))
	if _, err := o.For(projects.Kubernetes); !errors.Is(err, orchestrator.ErrKubernetesUnsupported) {
		t.Errorf("For(kubernetes) without it = %v", err)
	}
	k := orchestrator.NewKubernetes(gw, kubeServers(), slog.New(slog.DiscardHandler))
	got, err := o.With(projects.Kubernetes, k).For(projects.Kubernetes)
	if err != nil || got != orchestrator.Orchestrator(k) {
		t.Errorf("For(kubernetes) = %v, %v", got, err)
	}
	if _, err := got.Nodes(t.Context(), "p1"); !errors.Is(err, orchestrator.ErrKubernetesUnsupported) {
		t.Errorf("a Swarm view of a Kubernetes project = %v", err)
	}
	// A type without a cluster (P44) has no orchestrator, which is the
	// caller's mistake, not the master's.
	for _, ct := range []projects.ClusterType{projects.BareMetal, projects.Database} {
		_, err := o.For(ct)
		if e, ok := errors.AsType[*apperr.Error](err); !ok || e.Kind != apperr.Validation || e.Code != "cluster_type_mismatch" {
			t.Errorf("For(%s) = %v, want cluster_type_mismatch", ct, err)
		}
	}
}

// A pod's container: the one named, an init container too, native
// sidecars included, as kubectl exec -c finds them (#221), whatever its
// state, which the caller checks; or its only app container, never an init
// one; a name that the pod hasn't is container_not_found, and no name, of a
// pod of several app containers, container_required, naming them.
func TestPodContainer(t *testing.T) {
	pod := protocol.KubePodDetail{
		InitContainers: []protocol.KubeContainer{{Name: "setup", State: "terminated"}, {Name: "proxy", State: "running"}},
		Containers:     []protocol.KubeContainer{{Name: "web", State: "waiting"}},
	}
	for _, tt := range []struct{ name, want, code string }{
		{"web", "web waiting", ""},
		{"proxy", "proxy running", ""},
		{"setup", "setup terminated", ""},
		{"", "web waiting", ""},
		{"nope", "", "container_not_found"},
	} {
		c, err := orchestrator.PodContainer(pod, tt.name)
		if got := c.Name + " " + c.State; tt.code == "" && (err != nil || got != tt.want) {
			t.Errorf("PodContainer(%q) = %q, %v, want %q", tt.name, got, err, tt.want)
		}
		if e, ok := errors.AsType[*apperr.Error](err); tt.code != "" && (!ok || e.Code != tt.code) {
			t.Errorf("PodContainer(%q) = %v, want %s", tt.name, err, tt.code)
		}
	}
	pod.Containers = append(pod.Containers, protocol.KubeContainer{Name: "side", State: "running"})
	_, err := orchestrator.PodContainer(pod, "")
	e, ok := errors.AsType[*apperr.Error](err)
	if !ok || e.Code != "container_required" || len(e.Details) != 2 || e.Details[0].Message != "web" ||
		e.Details[1].Message != "side" {
		t.Errorf("PodContainer of two app containers, without a name = %v, want container_required naming web and side", err)
	}
}
