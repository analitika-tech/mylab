package servicelogsapi_test

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/analitika-tech/mylab/internal/master/api"
	"github.com/analitika-tech/mylab/internal/master/auth"
	"github.com/analitika-tech/mylab/internal/master/orchestrator"
	"github.com/analitika-tech/mylab/internal/master/password"
	"github.com/analitika-tech/mylab/internal/master/projects"
	"github.com/analitika-tech/mylab/internal/master/registries"
	"github.com/analitika-tech/mylab/internal/master/servicelogs"
	"github.com/analitika-tech/mylab/internal/master/servicelogs/servicelogsapi"
	"github.com/analitika-tech/mylab/internal/master/sshkeys"
	"github.com/analitika-tech/mylab/internal/master/store/queries"
	"github.com/analitika-tech/mylab/internal/master/streams"
	"github.com/analitika-tech/mylab/internal/master/testworld"
	"github.com/analitika-tech/mylab/internal/master/token"
	"github.com/analitika-tech/mylab/internal/master/variables"
	"github.com/analitika-tech/mylab/internal/platform/redact"
	"github.com/analitika-tech/mylab/protocol"
)

// fakeKube is a Kubernetes cluster of one pod, web-1 in shop, whose
// containers are containers, and whose logs are lines, each with its pod
// and container; it records the requests.
type fakeKube struct {
	mu         sync.Mutex
	containers []string
	lines      []orchestrator.LogLine
	pods       []protocol.KubeLogsRequest
	workloads  []protocol.KubeWorkloadLogsRequest
}

// lastPod and lastWorkload are the latest requests.
func (f *fakeKube) lastPod() protocol.KubeLogsRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.pods[len(f.pods)-1]
}

func (f *fakeKube) lastWorkload() protocol.KubeWorkloadLogsRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.workloads[len(f.workloads)-1]
}

func (f *fakeKube) setContainers(cs ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.containers = cs
}

func (f *fakeKube) KubePod(_ context.Context, _, namespace, name string) (protocol.KubePodDetail, orchestrator.Target, error) {
	if namespace != "shop" || name != "web-1" {
		return protocol.KubePodDetail{}, orchestrator.Target{}, orchestrator.ErrContainerNotFound
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	p := protocol.KubePodDetail{Namespace: namespace}
	for _, c := range f.containers {
		p.Containers = append(p.Containers, protocol.KubeContainer{Name: c})
	}
	return p, orchestrator.Target{}, nil
}

func (f *fakeKube) PodLogs(_ context.Context, _ string, req protocol.KubeLogsRequest, _ *redact.Set, started func(),
	each func([]orchestrator.LogLine) error) (orchestrator.LogTotals, error) {
	f.mu.Lock()
	f.pods = append(f.pods, req)
	f.mu.Unlock()
	started()
	var out []orchestrator.LogLine
	for _, l := range f.lines {
		if l.Pod == req.Pod && l.Container == req.Container {
			out = append(out, l)
		}
	}
	return orchestrator.LogTotals{}, each(out)
}

func (f *fakeKube) WorkloadLogs(_ context.Context, _ string, req protocol.KubeWorkloadLogsRequest, _ *redact.Set,
	started func(), each func([]orchestrator.LogLine) error) (orchestrator.LogTotals, error) {
	f.mu.Lock()
	f.workloads = append(f.workloads, req)
	f.mu.Unlock()
	started()
	return orchestrator.LogTotals{}, each(f.lines)
}

// newKubeEnv is a master with a Kubernetes project, whose cluster is kube,
// and a Swarm one; its URL is the Kubernetes project's cluster's
// namespaces.
func newKubeEnv(t *testing.T, kube *fakeKube) (e *env, swarmURL string) {
	t.Helper()
	w := testworld.New(t)
	log := slog.New(slog.DiscardHandler)
	sessions := auth.New(w.DB, w.Users, w.Audit, password.NewHasher(), log, auth.Config{IdleTimeout: time.Hour, MaxAge: 24 * time.Hour})
	prj := projects.New(w.DB, w.RBAC, w.Keyring, w.Audit)
	keys := sshkeys.New(w.DB, w.RBAC, w.Keyring, w.Audit)
	regs := registries.New(w.DB, w.RBAC, w.Keyring, w.Audit)
	vars := variables.New(w.DB, w.RBAC, w.Keyring, w.Audit, prj, regs, keys)
	svc := servicelogs.New(servicelogs.Deps{
		RBAC: w.RBAC, Projects: prj, Orchestrators: orchestrator.New(&fakeCluster{serve: lines()}), MaskSets: vars,
		Streams: streams.New(sessions, w.RBAC, nil, log), DownloadMaxBytes: 1 << 20, Kubernetes: kube, Log: log,
	})
	a := api.New(api.Config{Authenticators: map[string]api.Authenticator{string(token.Session): sessions}}, log)
	servicelogsapi.RegisterKubernetesLogs(a, svc)
	server := httptest.NewServer(a)
	t.Cleanup(func() {
		server.CloseClientConnections()
		server.Close()
	})
	owner := w.User(t)
	e = &env{project: w.ProjectOf(t, owner, "kubernetes")}
	err := w.DB.WriteTx(t.Context(), func(ctx context.Context, q *queries.Queries) error {
		v, _, err := sessions.CreateSession(ctx, q, owner.ID, auth.MethodPassword)
		e.token = string(v.Reveal())
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	e.url = server.URL + "/api/v1/projects/" + e.project + "/cluster/namespaces/"
	return e, server.URL + "/api/v1/projects/" + w.Project(t, owner) + "/cluster/namespaces/"
}

func kubeLine(pod, container, text string) orchestrator.LogLine {
	return orchestrator.LogLine{TS: t0, Stream: protocol.StreamCombined, Pod: pod, Container: container, Text: text}
}

// A pod's logs: its only container's when none is named, each line with
// its pod and container, its time always asked for; a pod of several
// without one is container_required, naming them; ?format=text and the
// download are text, with the times only with ?timestamps=true.
func TestPodLogs(t *testing.T) {
	kube := &fakeKube{containers: []string{"web"}, lines: []orchestrator.LogLine{kubeLine("web-1", "web", "ready"),
		kubeLine("web-1", "side", "up")}}
	e, swarmURL := newKubeEnv(t, kube)
	ctx := t.Context()

	resp := e.get(ctx, t, "shop/pods/web-1/logs", url.Values{"follow": {"false"}, "previous": {"true"}})
	evs := events(t, resp.Body)
	if len(evs) != 2 || evs[0].name != "lines" || evs[1].name != "end" {
		t.Fatalf("the events are %v", evs)
	}
	l := evs[0].data["lines"].([]any)[0].(map[string]any)
	if l["pod"] != "web-1" || l["container"] != "web" || l["text"] != "ready" || evs[0].id != t0.Format(time.RFC3339Nano) {
		t.Errorf("the line is %v, with the ID %q", l, evs[0].id)
	}
	if r := kube.lastPod(); r.Container != "web" || !r.Timestamps || !r.Previous || r.Follow || r.Namespace != "shop" {
		t.Errorf("the worker's request is %+v", r)
	}

	kube.setContainers("web", "side")
	resp = e.get(ctx, t, "shop/pods/web-1/logs", url.Values{"follow": {"false"}})
	if got := problemCode(t, resp); got != "422 container_required [{query.container web} {query.container side}]" {
		t.Errorf("a pod of two containers without one: %s", got)
	}

	resp = e.get(ctx, t, "shop/pods/web-1/logs", url.Values{"container": {"side"}, "format": {"text"}})
	if b, _ := io.ReadAll(resp.Body); string(b) != "web-1/side up\n" || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/plain") {
		t.Errorf("?format=text is %q, %s", b, resp.Header.Get("Content-Type"))
	}
	if r := kube.lastPod(); r.Follow {
		t.Errorf("?format=text followed: %+v", r)
	}
	resp = e.get(ctx, t, "shop/pods/web-1/logs/download", url.Values{"container": {"web"}, "timestamps": {"true"}})
	if b, _ := io.ReadAll(resp.Body); string(b) != t0.Format(time.RFC3339Nano)+" web-1/web ready\n" ||
		!strings.HasPrefix(resp.Header.Get("Content-Disposition"), `attachment; filename="web-1-web-`) {
		t.Errorf("the download is %q, %s", b, resp.Header.Get("Content-Disposition"))
	}

	// A Swarm project has no pods.
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, swarmURL+"shop/pods/web-1/logs?container=web", nil)
	req.Header.Set("Authorization", "Bearer "+e.token)
	r, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = r.Body.Close() }()
	if got := problemCode(t, response{StatusCode: r.StatusCode, Header: r.Header, Body: r.Body}); !strings.HasPrefix(got, "422 cluster_type_mismatch") {
		t.Errorf("a Swarm project's pod: %s", got)
	}
}

// A workload's logs: its kind and name reach the worker, and its lines
// come with their pods and containers.
func TestWorkloadLogs(t *testing.T) {
	kube := &fakeKube{lines: []orchestrator.LogLine{kubeLine("web-1", "web", "a"), kubeLine("web-2", "web", "b")}}
	e, _ := newKubeEnv(t, kube)
	resp := e.get(t.Context(), t, "shop/workloads/deployment/web/logs", url.Values{"format": {"text"}, "container": {"web"}})
	if b, _ := io.ReadAll(resp.Body); string(b) != "web-1/web a\nweb-2/web b\n" {
		t.Errorf("a workload's text is %q", b)
	}
	if r := kube.lastWorkload(); r.Kind != "deployment" || r.Name != "web" || r.Container != "web" || !r.Timestamps || r.Follow {
		t.Errorf("the worker's request is %+v", r)
	}
	resp = e.get(t.Context(), t, "shop/workloads/pod/web-1/logs", nil)
	if got := problemCode(t, resp); !strings.HasPrefix(got, "422 ") {
		t.Errorf("a pod as a workload: %s", got)
	}
}
