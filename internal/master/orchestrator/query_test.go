package orchestrator_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/analitika-tech/myLab/internal/master/apperr"
	"github.com/analitika-tech/myLab/internal/master/orchestrator"
	"github.com/analitika-tech/myLab/protocol"
)

// querying is a worker that serves the queries with the services list,
// or the error.
func querying(id, serverID string, err error) *fakeWorker {
	w := worker(id, serverID, succeed)
	w.serves = append(w.serves, protocol.CmdSwarmListServices, protocol.CmdSwarmGetService)
	w.queries = map[string]func(context.Context, json.RawMessage) (any, error){
		protocol.CmdSwarmListServices: func(context.Context, json.RawMessage) (any, error) {
			if err != nil {
				return nil, err
			}
			return protocol.ServiceList{Items: []protocol.Service{{ID: "9uw3nzucftmtiknwwdcfa4f44", Name: "hello_web " + id}}}, nil
		},
		protocol.CmdSwarmGetService: func(context.Context, json.RawMessage) (any, error) {
			return nil, protocol.Errorf(protocol.CodeNotFound, "no service has the ID")
		},
	}
	return w
}

func apperrCode(err error) string {
	if ae, ok := errors.AsType[*apperr.Error](err); ok {
		return ae.Code
	}
	if err != nil {
		return "internal: " + err.Error()
	}
	return ""
}

// A query goes to the first manager, by name, that serves it, without a
// check first; a worker node is never asked.
func TestQueryRouting(t *testing.T) {
	w1, w2, w3 := querying("w1", "s1", nil), querying("w2", "s2", nil), querying("w3", "s3", nil)
	w1.serves = w1.serves[:1] // vm-1's worker doesn't serve the queries.
	s, _ := cluster(t, w1, w2, w3)
	l, err := s.Services(t.Context(), "p", "")
	if err != nil || len(l.Items) != 1 || l.Items[0].Name != "hello_web w2" || l.Source.ServerName != "vm-2" || l.At.IsZero() {
		t.Errorf("the query = %+v, %v", l, err)
	}
	if w3.qcalls != 0 || w1.qcalls != 0 {
		t.Errorf("vm-1 got %d queries, and the worker node %d", w1.qcalls, w3.qcalls)
	}
}

// One not_manager is retried on the next candidate; a second is a 503.
// docker_error is a 503 with Docker's message; not_found a 404; another
// error an internal one.
func TestQueryErrors(t *testing.T) {
	notManager := protocol.Errorf(protocol.CodeNotManager, "not a manager")
	s, _ := cluster(t, querying("w1", "s1", notManager), querying("w2", "s2", nil))
	if l, err := s.Services(t.Context(), "p", ""); err != nil || l.Source.ServerName != "vm-2" {
		t.Errorf("after one not_manager, the query = %+v, %v", l, err)
	}
	for name, tt := range map[string]struct {
		err  error
		code string
	}{
		"two not_manager": {notManager, "cluster_unavailable"},
		"docker_error":    {protocol.Errorf(protocol.CodeDockerError, "The swarm does not have a leader."), "cluster_unavailable"},
		"bad_request":     {protocol.Errorf(protocol.CodeBadRequest, "bad"), "internal: "},
		"a disconnection": {protocol.Errorf(protocol.CodeWorkerDisconnected, "gone"), "cluster_unavailable"},
	} {
		t.Run(name, func(t *testing.T) {
			s, _ := cluster(t, querying("w1", "s1", tt.err), querying("w2", "s2", tt.err))
			_, err := s.Services(t.Context(), "p", "")
			if got := apperrCode(err); got != tt.code && (tt.code != "internal: " || !strings.HasPrefix(got, "internal: ")) {
				t.Errorf("the query = %v, want %s", err, tt.code)
			}
			if name == "docker_error" {
				if ae, _ := errors.AsType[*apperr.Error](err); ae == nil || ae.Message != "the cluster can't answer: The swarm does not have a leader." {
					t.Errorf("the 503's detail is %+v", ae)
				}
			}
		})
	}
	s, _ = cluster(t, querying("w1", "s1", nil))
	if _, err := s.Service(t.Context(), "p", "9uw3nzucftmtiknwwdcfa4f44"); apperrCode(err) != "service_not_found" {
		t.Errorf("a service that the cluster doesn't have = %v", err)
	}
	if _, err := s.Service(t.Context(), "p", "hello_web"); apperrCode(err) != "service_not_found" {
		t.Errorf("a service's name = %v", err)
	}
	if _, err := s.Tasks(t.Context(), "p", "9uw3nzucftmt", false); apperrCode(err) != "service_not_found" {
		t.Errorf("a prefix of an ID = %v", err)
	}
}

// A manager that never answers is a 504 worker_timeout when the query's
// timeout passes; it isn't retried.
func TestQueryTimeout(t *testing.T) {
	hang := querying("w1", "s1", nil)
	hang.queries[protocol.CmdSwarmListServices] = func(ctx context.Context, _ json.RawMessage) (any, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	other := querying("w2", "s2", nil)
	s, _ := cluster(t, hang, other)
	orchestrator.SetQueryTimeout(s, 300*time.Millisecond)
	if _, err := s.Services(t.Context(), "p", ""); apperrCode(err) != "worker_timeout" {
		t.Errorf("a query that nobody answers = %v", err)
	}
	if other.qcalls != 0 {
		t.Errorf("the timeout was retried on vm-2")
	}
}

// Identical concurrent queries of a project share one call, whose answer
// serves for 2 s; another project's don't share it, and failures aren't
// reused.
func TestQuerySharing(t *testing.T) {
	slow := querying("w1", "s1", nil)
	inner := slow.queries[protocol.CmdSwarmListServices]
	slow.queries[protocol.CmdSwarmListServices] = func(ctx context.Context, p json.RawMessage) (any, error) {
		time.Sleep(100 * time.Millisecond)
		return inner(ctx, p)
	}
	s, _ := cluster(t, slow)
	var mu sync.Mutex
	now := time.Now()
	orchestrator.SetNow(s, func() time.Time { mu.Lock(); defer mu.Unlock(); return now })
	var wg sync.WaitGroup
	for range 10 {
		wg.Go(func() {
			if _, err := s.Services(t.Context(), "p", ""); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if slow.qcalls != 1 {
		t.Errorf("ten concurrent queries made %d calls", slow.qcalls)
	}
	if _, err := s.Services(t.Context(), "p", ""); err != nil || slow.qcalls != 1 {
		t.Errorf("a query within 2 s made %d calls, %v", slow.qcalls, err)
	}
	mu.Lock()
	now = now.Add(3 * time.Second)
	mu.Unlock()
	if _, err := s.Services(t.Context(), "p", ""); err != nil || slow.qcalls != 2 {
		t.Errorf("a query 3 s later made %d calls in all, %v", slow.qcalls, err)
	}
	// Another project, whose cluster is the same fake, has its own call.
	if _, err := s.Services(t.Context(), "q", ""); err != nil || slow.qcalls != 3 {
		t.Errorf("another project's query made %d calls in all, %v", slow.qcalls, err)
	}

	failing := querying("w1", "s1", protocol.Errorf(protocol.CodeDockerError, "no"))
	s, _ = cluster(t, failing)
	for range 2 {
		_, _ = s.Services(t.Context(), "p", "")
	}
	if failing.qcalls != 2 {
		t.Errorf("two failing queries made %d calls", failing.qcalls)
	}
}

// The lists' ports and networks pass through, none as an empty list; an
// older worker's lists, without them, give nil, and its detail has both.
func TestQueryPortsAndNetworks(t *testing.T) {
	const id = "9uw3nzucftmtiknwwdcfa4f44"
	answering := func(name string, list, detail any) *fakeWorker {
		w := worker(name, "s1", succeed)
		w.serves = append(w.serves, protocol.CmdSwarmListServices, protocol.CmdSwarmListStackServices, protocol.CmdSwarmGetService)
		w.queries = map[string]func(context.Context, json.RawMessage) (any, error){
			protocol.CmdSwarmListServices:      func(context.Context, json.RawMessage) (any, error) { return list, nil },
			protocol.CmdSwarmListStackServices: func(context.Context, json.RawMessage) (any, error) { return list, nil },
			protocol.CmdSwarmGetService:        func(context.Context, json.RawMessage) (any, error) { return detail, nil },
		}
		return w
	}
	web := protocol.Service{ID: id, Name: "hello_web", Networks: []string{"hello_default"},
		Ports: []protocol.Port{{Protocol: "tcp", TargetPort: 80, PublishedPort: 8000, PublishMode: "ingress"}}}
	plain := protocol.Service{ID: "i78f5aql10k3nyqh0wjhbjsmz", Name: "plain", Ports: []protocol.Port{}, Networks: []string{}}
	want := []orchestrator.Port{{Protocol: "tcp", TargetPort: 80, PublishedPort: 8000, PublishMode: "ingress"}}
	s, _ := cluster(t, answering("w1", protocol.ServiceList{Items: []protocol.Service{web, plain}}, protocol.ServiceDetail{Service: web}))
	for _, stack := range []string{"", "hello"} {
		l, err := s.Services(t.Context(), "p", stack)
		if err != nil || len(l.Items) != 2 || !slices.Equal(l.Items[0].Ports, want) ||
			!slices.Equal(l.Items[0].Networks, []string{"hello_default"}) || l.Items[1].Ports == nil ||
			len(l.Items[1].Ports) != 0 || l.Items[1].Networks == nil || len(l.Items[1].Networks) != 0 {
			t.Errorf("the services of %q = %+v, %v", stack, l, err)
		}
	}
	if d, err := s.Service(t.Context(), "p", id); err != nil || !slices.Equal(d.Ports, want) ||
		!slices.Equal(d.Networks, []string{"hello_default"}) {
		t.Errorf("the service = %+v, %v", d, err)
	}

	// The older worker's payloads, as the protocol's tests keep them.
	read := func(name string) json.RawMessage {
		b, err := os.ReadFile(filepath.Join("..", "..", "..", "protocol", "testdata", name)) //nolint:gosec // G304: a file that the test names.
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	s, _ = cluster(t, answering("w2", read("older_worker_swarm_list_services_no_ports_response.json"),
		read("older_worker_swarm_get_service_response.json")))
	if l, err := s.Services(t.Context(), "p", ""); err != nil || len(l.Items) != 1 || l.Items[0].Ports != nil || l.Items[0].Networks != nil {
		t.Errorf("an older worker's services = %+v, %v", l, err)
	}
	if d, err := s.Service(t.Context(), "p", id); err != nil || len(d.Ports) != 1 || d.Ports[0].PublishedPort != 8001 ||
		!slices.Equal(d.Networks, []string{"rec_default"}) {
		t.Errorf("an older worker's service = %+v, %v", d, err)
	}
}

// The image digests pass through: a worker's service, detail and tasks
// have them, and an older worker's payloads, without them, give nil.
func TestQueryImageDigests(t *testing.T) {
	const (
		id     = "9uw3nzucftmtiknwwdcfa4f44"
		digest = "sha256:fb8458a97e9695115b0367e5ecf2a1a72de48b306acccccd01455b46334d2300"
		old    = "sha256:1111111111111111111111111111111111111111111111111111111111111111"
	)
	answering := func(name string, service, detail, tasks any) *fakeWorker {
		w := worker(name, "s1", succeed)
		w.serves = append(w.serves, protocol.CmdSwarmListServices, protocol.CmdSwarmGetService,
			protocol.CmdSwarmListServiceTasks)
		w.queries = map[string]func(context.Context, json.RawMessage) (any, error){
			protocol.CmdSwarmListServices:     func(context.Context, json.RawMessage) (any, error) { return service, nil },
			protocol.CmdSwarmGetService:       func(context.Context, json.RawMessage) (any, error) { return detail, nil },
			protocol.CmdSwarmListServiceTasks: func(context.Context, json.RawMessage) (any, error) { return tasks, nil },
		}
		return w
	}
	svc := protocol.Service{ID: id, Name: "hello_web", Image: "registry:5000/whoami:v1.12.0", ImageDigest: new(digest)}
	s, _ := cluster(t, answering("w1", protocol.ServiceList{Items: []protocol.Service{svc}},
		protocol.ServiceDetail{Service: svc, PreviousImage: new("registry:5000/whoami:v1.12.0"), PreviousImageDigest: new(old)},
		protocol.TaskList{Items: []protocol.Task{{ID: "t1", ImageDigest: new(digest)}, {ID: "t2", ImageDigest: new(old)}}}))
	l, err := s.Services(t.Context(), "p", "")
	if err != nil || len(l.Items) != 1 || l.Items[0].ImageDigest == nil || *l.Items[0].ImageDigest != digest {
		t.Errorf("the services = %+v, %v", l, err)
	}
	d, err := s.Service(t.Context(), "p", id)
	if err != nil || d.ImageDigest == nil || *d.ImageDigest != digest || d.PreviousImage == nil ||
		*d.PreviousImage != "registry:5000/whoami:v1.12.0" || d.PreviousImageDigest == nil || *d.PreviousImageDigest != old {
		t.Errorf("the service = %+v, %v", d, err)
	}
	tl, err := s.Tasks(t.Context(), "p", id, false)
	if err != nil || len(tl.Items) != 2 || tl.Items[0].ImageDigest == nil || *tl.Items[0].ImageDigest != digest ||
		tl.Items[1].ImageDigest == nil || *tl.Items[1].ImageDigest != old {
		t.Errorf("the tasks = %+v, %v", tl, err)
	}

	// A worker older than MON-04 sends no digests.
	s, _ = cluster(t, answering("w2",
		json.RawMessage(`{"items":[{"id":"`+id+`","name":"hello_web","stack":null,"image":"registry:5000/whoami:v1.12.0","mode":"replicated","replicas":{"running":1,"desired":1,"completed":0},"update":null,"created_at":"2026-12-08T16:00:55Z","updated_at":"2026-12-08T16:00:55Z"}],"truncated":false}`),
		json.RawMessage(`{"id":"`+id+`","name":"hello_web","stack":null,"image":"registry:5000/whoami:v1.12.0","mode":"replicated","replicas":{"running":1,"desired":1,"completed":0},"update":null,"created_at":"2026-12-08T16:00:55Z","updated_at":"2026-12-08T16:00:55Z","ports":[],"networks":[],"mounts":[],"configs":[],"secrets":[],"env_names":[],"command":[],"args":[],"labels":{},"constraints":[],"resources":{"limits":null,"reservations":null},"restart_policy":null,"update_config":null,"version":3}`),
		json.RawMessage(`{"items":[{"id":"t1","slot":1,"node_id":"n1","node_hostname":"vm-1","container_id":"","desired_state":"running","state":"running","message":"","error":"","exit_code":null,"created_at":"2026-12-08T16:00:55Z","updated_at":"2026-12-08T16:00:55Z"}],"truncated":false}`)))
	if l, err := s.Services(t.Context(), "p", ""); err != nil || len(l.Items) != 1 || l.Items[0].ImageDigest != nil {
		t.Errorf("an older worker's services = %+v, %v", l, err)
	}
	if d, err := s.Service(t.Context(), "p", id); err != nil || d.Name != "hello_web" || d.ImageDigest != nil ||
		d.PreviousImage != nil || d.PreviousImageDigest != nil {
		t.Errorf("an older worker's service = %+v, %v", d, err)
	}
	if tl, err := s.Tasks(t.Context(), "p", id, false); err != nil || len(tl.Items) != 1 || tl.Items[0].ImageDigest != nil {
		t.Errorf("an older worker's tasks = %+v, %v", tl, err)
	}
}
