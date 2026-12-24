package swarm_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/analitika-tech/myLab/internal/worker/driver"
	"github.com/analitika-tech/myLab/internal/worker/swarm"
	"github.com/analitika-tech/myLab/internal/worker/swarm/swarmtest"
	"github.com/analitika-tech/myLab/protocol"
	"github.com/analitika-tech/myLab/protocol/mux"
	"github.com/analitika-tech/myLab/protocol/mux/muxtest"
)

// The recorded services of the dev lab (swarmtest/testdata/lab).
const (
	webID   = "9uw3nzucftmtiknwwdcfa4f44"
	agentID = "1l1xgvewft41kft0ke6uqefem"
	plainID = "i78f5aql10k3nyqh0wjhbjsmz"
	// envValue is the value of rec_web's API_TOKEN, which no answer may
	// hold.
	envValue = "recorded-env-value-7f3a"
)

// querier is a worker with the Swarm driver on an engine that replays the
// dev lab's recorded JSON, and the master's end of its connection.
type querier struct {
	t      *testing.T
	engine *swarmtest.Engine
	master *mux.Mux
}

// noRegistry is a transport that reaches no registry.
type noRegistry struct{}

func (noRegistry) RoundTrip(r *http.Request) (*http.Response, error) {
	return nil, errors.New("the tests reach no registry: " + r.URL.Host)
}

func newQuerier(t *testing.T) *querier {
	t.Helper()
	return newQuerierOn(t, swarmtest.Start(t))
}

// newQuerierOn is newQuerier on the engine.
func newQuerierOn(t *testing.T, e *swarmtest.Engine) *querier {
	t.Helper()
	return newQuerierWith(t, e, swarm.Options{})
}

// newQuerierWith is newQuerierOn with the driver's options, but its host
// and its CLI; a registry of its own, unless the options give one, is
// none: a test reaches nothing outside.
func newQuerierWith(t *testing.T, e *swarmtest.Engine, opts swarm.Options) *querier {
	t.Helper()
	if err := e.Replay("swarmtest/testdata/lab"); err != nil {
		t.Fatal(err)
	}
	opts.Host, opts.DockerCLI = e.Host(), "/nonexistent/docker"
	if opts.RegistryTransport == nil {
		opts.RegistryTransport = noRegistry{}
	}
	d, err := swarm.New(opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	a, b := muxtest.Pipe()
	worker, master := mux.New(a, mux.Options{}), mux.New(b, mux.Options{})
	driver.Register(worker, d.Commands())
	ctx, cancel := context.WithCancel(context.Background())
	go func() { _ = worker.Run(ctx) }()
	go func() { _ = master.Run(ctx) }()
	t.Cleanup(cancel)
	return &querier{t: t, engine: e, master: master}
}

// call calls the command, and fails the test when its encoded answer holds
// the environment's value.
func call[Req, Resp any](q *querier, c protocol.Unary[Req, Resp], req Req) (Resp, error) {
	q.t.Helper()
	resp, err := mux.Call(timeout(q.t), q.master, c, req)
	b, _ := json.Marshal(resp)
	if strings.Contains(string(b), envValue) {
		q.t.Errorf("the answer of %s holds an environment variable's value: %s", c.Name, b)
	}
	return resp, err
}

// get calls the command, as call does, and fails the test on an error.
func get[Req, Resp any](q *querier, c protocol.Unary[Req, Resp], req Req) Resp {
	q.t.Helper()
	resp, err := call(q, c, req)
	if err != nil {
		q.t.Fatalf("%s = %v", c.Name, err)
	}
	return resp
}

// Each command answers from the engine's state, as the dev lab recorded
// it.
func TestQueries(t *testing.T) {
	q := newQuerier(t)

	h := get(q, protocol.GetClusterHealth, protocol.Empty{})
	if h.ClusterID == "" || h.CreatedAt == nil || h.Nodes != (protocol.NodeCounts{Total: 3, Ready: 3}) ||
		h.Managers != (protocol.Managers{Total: 1, Reachable: 1}) || h.Leader == nil || h.Leader.Hostname != "vm-1" ||
		!h.Quorum || h.Error != nil {
		t.Errorf("the cluster's health is %+v", h)
	}

	nodes := get(q, protocol.ListNodes, protocol.Empty{})
	if len(nodes.Items) != 3 || nodes.Truncated || nodes.Items[0].Hostname != "vm-1" || !nodes.Items[0].Leader ||
		nodes.Items[0].Reachability == nil || *nodes.Items[0].Reachability != "reachable" || nodes.Items[0].Role != "manager" ||
		nodes.Items[1].Hostname != "vm-2" || nodes.Items[1].Reachability != nil || nodes.Items[1].Platform.Arch != "arm64" ||
		nodes.Items[2].Resources.MemoryBytes == 0 || nodes.Items[2].EngineVersion != "29.10.1" {
		t.Errorf("the nodes are %+v", nodes)
	}

	stacks := get(q, protocol.ListStacks, protocol.Empty{})
	want := []protocol.Stack{
		{Name: "left", Networks: 1},
		{Name: "rec", Services: 2, Networks: 1, Configs: 1, Secrets: 1, Replicas: protocol.Replicas{Running: 5, Desired: 5}},
	}
	if !slices.Equal(stacks.Items, want) {
		t.Errorf("the stacks are %+v, want %+v", stacks.Items, want)
	}

	services := get(q, protocol.ListServices, protocol.Empty{})
	var names []string
	for _, s := range services.Items {
		names = append(names, s.Name)
	}
	if !slices.Equal(names, []string{"plain", "rec_agent", "rec_web"}) || services.Items[0].Stack != nil ||
		services.Items[1].Mode != "global" || services.Items[1].Replicas.Running != 3 {
		t.Errorf("the services are %+v", services.Items)
	}
	web := services.Items[2]
	if web.ID != webID || web.Stack == nil || *web.Stack != "rec" || web.Mode != "replicated" ||
		web.Replicas != (protocol.ServiceReplicas{Running: 2, Desired: 2}) || web.Image != "registry:5000/whoami:v1.12.0" ||
		web.Update == nil || web.Update.State != "completed" || web.Update.CompletedAt == nil {
		t.Errorf("rec_web is %+v", web)
	}
	if !slices.Equal(web.Ports, []protocol.Port{{Protocol: "tcp", TargetPort: 80, PublishedPort: 8001, PublishMode: "ingress"}}) ||
		!slices.Equal(web.Networks, []string{"rec_default"}) {
		t.Errorf("rec_web publishes %+v, on the networks %v", web.Ports, web.Networks)
	}
	if plain := services.Items[0]; plain.Ports == nil || len(plain.Ports) != 0 || plain.Networks == nil || len(plain.Networks) != 0 {
		t.Errorf("plain publishes %#v, on the networks %#v; want none, not null", plain.Ports, plain.Networks)
	}
	if services.Items[0].Update != nil {
		t.Errorf("plain, which was never updated, has the update %+v", services.Items[0].Update)
	}

	rec := get(q, protocol.ListStackServices, protocol.StackRequest{Stack: "rec"})
	if len(rec.Items) != 2 || rec.Items[0].Name != "rec_agent" || rec.Items[1].Name != "rec_web" {
		t.Errorf("rec's services are %+v", rec.Items)
	}
	if left := get(q, protocol.ListStackServices, protocol.StackRequest{Stack: "left"}); len(left.Items) != 0 {
		t.Errorf("left's services are %+v", left.Items)
	}

	d := get(q, protocol.GetService, protocol.ServiceRequest{ServiceID: webID})
	if !reflect.DeepEqual(d.Service, web) {
		t.Errorf("the detail's service is %+v, not the list's %+v", d.Service, web)
	}
	if len(d.Ports) != 1 || d.Ports[0] != (protocol.Port{Protocol: "tcp", TargetPort: 80, PublishedPort: 8001, PublishMode: "ingress"}) ||
		!slices.Equal(d.Networks, []string{"rec_default"}) ||
		!slices.Equal(d.Mounts, []protocol.Mount{{Type: "volume", Source: "rec_data", Target: "/data"}}) ||
		!slices.Equal(d.Configs, []protocol.FileRef{{Name: "rec_app", Target: "/etc/app.conf"}}) ||
		!slices.Equal(d.Secrets, []protocol.FileRef{{Name: "rec_pw", Target: "db_password"}}) ||
		!slices.Equal(d.EnvNames, []string{"API_TOKEN", "EXTRA", "GREETING"}) ||
		!slices.Equal(d.Constraints, []string{"node.role==worker"}) || d.Labels["team"] != "lab" || d.Version == 0 {
		t.Errorf("rec_web's detail is %+v", d)
	}
	if l := d.Resources.Limits; l == nil || *l != (protocol.Resources{NanoCPUs: 500000000, MemoryBytes: 64 << 20}) ||
		d.Resources.Reservations == nil || d.Resources.Reservations.MemoryBytes != 16<<20 {
		t.Errorf("rec_web's resources are %+v", d.Resources)
	}
	if rp := d.RestartPolicy; rp == nil || rp.Condition != "on-failure" || rp.Delay == nil || *rp.Delay != "5s" ||
		rp.MaxAttempts == nil || *rp.MaxAttempts != 3 {
		t.Errorf("rec_web's restart policy is %+v", rp)
	}
	if uc := d.UpdateConfig; uc == nil || uc.Parallelism != 1 || uc.Delay != "2s" || uc.Order != "start-first" {
		t.Errorf("rec_web's update config is %+v", uc)
	}
	if a := get(q, protocol.GetService, protocol.ServiceRequest{ServiceID: agentID}); a.Mode != "global" ||
		!slices.Equal(a.Args, []string{"sleep", "86400"}) || len(a.Command) != 0 || a.Ports == nil || len(a.Ports) != 0 {
		t.Errorf("rec_agent's detail is %+v", a)
	}

	tasks := get(q, protocol.ListServiceTasks, protocol.ServiceTasksRequest{ServiceID: webID})
	all := get(q, protocol.ListServiceTasks, protocol.ServiceTasksRequest{ServiceID: webID, IncludeHistory: true})
	if len(tasks.Items) != 2 || len(all.Items) != 4 {
		t.Fatalf("rec_web has %d tasks, and %d with its history", len(tasks.Items), len(all.Items))
	}
	for _, task := range tasks.Items {
		if task.DesiredState == "shutdown" || task.State != "running" || task.NodeHostname == "" ||
			task.ContainerID == "" || task.ExitCode == nil {
			t.Errorf("a current task is %+v", task)
		}
	}
	for i := 1; i < len(all.Items); i++ {
		a, b := all.Items[i-1], all.Items[i]
		if a.Slot > b.Slot || a.Slot == b.Slot && a.CreatedAt.Before(b.CreatedAt) {
			t.Errorf("the tasks aren't by slot, then newest first: %+v, then %+v", a, b)
		}
	}
	if all.Items[0].DesiredState != "running" || all.Items[1].DesiredState != "shutdown" {
		t.Errorf("slot 1's tasks are %+v and %+v", all.Items[0], all.Items[1])
	}
	agent := get(q, protocol.ListServiceTasks, protocol.ServiceTasksRequest{ServiceID: agentID})
	var hosts []string
	for _, task := range agent.Items {
		hosts = append(hosts, task.NodeHostname)
	}
	if !slices.Equal(hosts, []string{"vm-1", "vm-2", "vm-3"}) {
		t.Errorf("rec_agent's tasks are on %v, want them by node", hosts)
	}
}

// commands calls each command, and returns their errors, by name.
func commands(q *querier) map[string]error {
	errs := map[string]error{}
	_, errs["get_cluster_health"] = call(q, protocol.GetClusterHealth, protocol.Empty{})
	_, errs["list_nodes"] = call(q, protocol.ListNodes, protocol.Empty{})
	_, errs["list_stacks"] = call(q, protocol.ListStacks, protocol.Empty{})
	_, errs["list_services"] = call(q, protocol.ListServices, protocol.Empty{})
	_, errs["list_stack_services"] = call(q, protocol.ListStackServices, protocol.StackRequest{Stack: "rec"})
	_, errs["get_service"] = call(q, protocol.GetService, protocol.ServiceRequest{ServiceID: webID})
	_, errs["list_service_tasks"] = call(q, protocol.ListServiceTasks, protocol.ServiceTasksRequest{ServiceID: webID})
	return errs
}

// A node that isn't a manager answers not_manager to every command, which
// may be retried, after only the engine's information.
func TestQueriesNotManager(t *testing.T) {
	q := newQuerier(t)
	q.engine.SetSwarm(swarmtest.Swarm{State: "active", NodeID: "n2"})
	for name, err := range commands(q) {
		pe, ok := errors.AsType[*protocol.Error](err)
		if !ok || pe.Code != protocol.CodeNotManager || !pe.Retryable {
			t.Errorf("%s on a worker node = %v", name, err)
		}
	}
	for _, path := range q.engine.Calls() {
		if path != "/info" && path != "/_ping" && path != "/version" {
			t.Errorf("a worker node's engine got %s", path)
		}
	}
}

// An engine that doesn't answer is docker_unavailable for every command.
func TestQueriesDockerDown(t *testing.T) {
	q := newQuerier(t)
	q.engine.SetDown(true)
	for name, err := range commands(q) {
		checkCode(t, name, err, protocol.CodeDockerUnavailable)
	}
}

// A service is named by its ID only: a name, a prefix of an ID, or a name
// of 25 letters and digits that isn't the service's ID, never selects one.
func TestServiceIDs(t *testing.T) {
	q := newQuerier(t)
	// A service whose name looks like an ID.
	var services []map[string]any
	for _, s := range []string{webID, agentID, plainID} {
		services = append(services, map[string]any{"ID": s, "Spec": map[string]any{"Name": "x" + s}})
	}
	services = append(services, map[string]any{"ID": "zzzzzzzzzzzzzzzzzzzzzzzzz",
		"Spec": map[string]any{"Name": "abcdefghijklmnopqrstuvwxy"}})
	q.engine.SetRecorded("services", services)
	for ref, code := range map[string]string{
		"rec_web":                   protocol.CodeBadRequest,
		webID[:12]:                  protocol.CodeBadRequest,
		"abcdefghijklmnopqrstuvwxy": protocol.CodeNotFound,
		"0000000000000000000000000": protocol.CodeNotFound,
	} {
		_, err := call(q, protocol.GetService, protocol.ServiceRequest{ServiceID: ref})
		checkCode(t, "get_service of "+ref, err, code)
		_, err = call(q, protocol.ListServiceTasks, protocol.ServiceTasksRequest{ServiceID: ref, IncludeHistory: true})
		checkCode(t, "list_service_tasks of "+ref, err, code)
	}
	_, err := call(q, protocol.ListStackServices, protocol.StackRequest{Stack: "../etc"})
	checkCode(t, "a stack name with a slash", err, protocol.CodeBadRequest)
}

// Without a leader, the cluster's health still answers, with Docker's
// message.
func TestNoLeader(t *testing.T) {
	q := newQuerier(t)
	const msg = "The swarm does not have a leader. It's possible that too few managers are online. " +
		"Make sure more than half of the managers are online."
	q.engine.FailPath("/nodes", http.StatusServiceUnavailable, msg)
	h := get(q, protocol.GetClusterHealth, protocol.Empty{})
	if h.Quorum || h.Leader != nil || h.Error == nil || *h.Error != msg || h.Nodes.Total != 3 || h.Nodes.Unknown != 3 {
		t.Errorf("the health without a leader is %+v", h)
	}
	_, err := call(q, protocol.ListNodes, protocol.Empty{})
	if pe, ok := errors.AsType[*protocol.Error](err); !ok || pe.Code != protocol.CodeDockerError || pe.Message != msg {
		t.Errorf("list_nodes without a leader = %v", err)
	}
}

// The lists have each service's ports, with one that Swarm chose itself,
// and its networks, by name, or by ID for one that the engine doesn't list.
// They list the networks once per answer, however many services there are.
func TestPortsAndNetworks(t *testing.T) {
	q := newQuerier(t)
	service := func(id, name string, ports []map[string]any, networks ...string) map[string]any {
		targets := []map[string]any{}
		for _, n := range networks {
			targets = append(targets, map[string]any{"Target": n})
		}
		return map[string]any{
			"ID": id, "Endpoint": map[string]any{"Ports": ports},
			"Spec": map[string]any{
				"Name": name, "Labels": map[string]any{"com.docker.stack.namespace": "s"},
				"TaskTemplate": map[string]any{"ContainerSpec": map[string]any{"Image": "whoami"}, "Networks": targets},
				// The spec leaves the published port to Swarm.
				"EndpointSpec": map[string]any{"Ports": []map[string]any{{"Protocol": "tcp", "TargetPort": 80}}},
			},
			"CreatedAt": "2026-12-08T16:00:55Z", "UpdatedAt": "2026-12-08T16:00:55Z",
		}
	}
	q.engine.SetRecorded("networks", []map[string]any{{"Id": "net1", "Name": "front"}, {"Id": "net2", "Name": "back"}})
	q.engine.SetRecorded("services", []map[string]any{
		service("aaaaaaaaaaaaaaaaaaaaaaaaa", "a", []map[string]any{
			{"Protocol": "tcp", "TargetPort": 80, "PublishedPort": 30001, "PublishMode": "ingress"},
			{"Protocol": "udp", "TargetPort": 53, "PublishedPort": 53, "PublishMode": "host"},
		}, "net1", "net2"),
		service("bbbbbbbbbbbbbbbbbbbbbbbbb", "b", nil, "gone"),
		service("ccccccccccccccccccccccccc", "c", nil),
	})
	count := func() (n int) {
		for _, path := range q.engine.Calls() {
			if path == "/networks" {
				n++
			}
		}
		return n
	}
	for name, list := range map[string]func() protocol.ServiceList{
		"list_services": func() protocol.ServiceList { return get(q, protocol.ListServices, protocol.Empty{}) },
		"list_stack_services": func() protocol.ServiceList {
			return get(q, protocol.ListStackServices, protocol.StackRequest{Stack: "s"})
		},
	} {
		before := count()
		items := list().Items
		if n := count() - before; n != 1 {
			t.Errorf("%s listed the networks %d times", name, n)
		}
		if len(items) != 3 {
			t.Fatalf("%s = %+v", name, items)
		}
		if !slices.Equal(items[0].Ports, []protocol.Port{
			{Protocol: "tcp", TargetPort: 80, PublishedPort: 30001, PublishMode: "ingress"},
			{Protocol: "udp", TargetPort: 53, PublishedPort: 53, PublishMode: "host"},
		}) || !slices.Equal(items[0].Networks, []string{"front", "back"}) {
			t.Errorf("%s: a publishes %+v, on the networks %v", name, items[0].Ports, items[0].Networks)
		}
		if !slices.Equal(items[1].Networks, []string{"gone"}) || items[1].Ports == nil || len(items[1].Ports) != 0 {
			t.Errorf("%s: b publishes %#v, on the networks %v", name, items[1].Ports, items[1].Networks)
		}
		if items[2].Networks == nil || len(items[2].Networks) != 0 {
			t.Errorf("%s: c is on the networks %#v; want none, not null", name, items[2].Networks)
		}
		for _, s := range items {
			if d := get(q, protocol.GetService, protocol.ServiceRequest{ServiceID: s.ID}); !reflect.DeepEqual(d.Service, s) {
				t.Errorf("%s: the detail's service is %+v, not the list's %+v", name, d.Service, s)
			}
		}
	}
}

// A list too large for a message is truncated, and fits, its items' image
// digests, ports and networks included.
func TestTruncated(t *testing.T) {
	q := newQuerier(t)
	// More than twice what a message holds.
	services := make([]map[string]any, 5000)
	for i := range services {
		services[i] = map[string]any{
			"ID": fmt.Sprintf("%025d", i),
			"Spec": map[string]any{
				"Name":   fmt.Sprintf("stack_service_%05d", i),
				"Labels": map[string]any{"com.docker.stack.namespace": "stack"},
				"Mode":   map[string]any{"Replicated": map[string]any{"Replicas": 1}},
				"TaskTemplate": map[string]any{
					"ContainerSpec": map[string]any{"Image": "registry:5000/whoami:v1.12.0@sha256:" +
						strings.Repeat("ab", 32)},
					"Networks": []map[string]any{{"Target": "network_of_the_stack_" + fmt.Sprintf("%05d", i)}},
				},
			},
			"Endpoint": map[string]any{"Ports": []map[string]any{
				{"Protocol": "tcp", "TargetPort": 80, "PublishedPort": 30000, "PublishMode": "ingress"}}},
			"ServiceStatus": map[string]any{"RunningTasks": 1, "DesiredTasks": 1},
			"CreatedAt":     "2026-12-08T16:00:55Z", "UpdatedAt": "2026-12-08T16:00:55Z",
		}
	}
	q.engine.SetRecorded("services", services)
	list := get(q, protocol.ListServices, protocol.Empty{})
	b, _ := json.Marshal(list)
	if !list.Truncated || len(list.Items) == 0 || len(list.Items) == len(services) ||
		len(b) > protocol.DefaultLimits.MaxMessageBytes-4<<10 || list.Items[0].ImageDigest == nil ||
		len(list.Items[0].Ports) != 1 || len(list.Items[0].Networks) != 1 {
		t.Errorf("the list has %d items, truncated %t, in %d bytes", len(list.Items), list.Truncated, len(b))
	}
}

// A service's spec, its previous spec and its tasks' specs say which image
// digests they're pinned to: a service created with --no-resolve-image
// isn't, nor is one whose @ isn't followed by a sha256: digest.
func TestImageDigests(t *testing.T) {
	q := newQuerier(t)
	const (
		labDigest = "sha256:fb8458a97e9695115b0367e5ecf2a1a72de48b306acccccd01455b46334d2300"
		newDigest = "sha256:1111111111111111111111111111111111111111111111111111111111111111"
	)
	// The lab's recorded rec_web, whose previous spec is the same image.
	web := get(q, protocol.GetService, protocol.ServiceRequest{ServiceID: webID})
	if web.Image != "registry:5000/whoami:v1.12.0" || web.ImageDigest == nil || *web.ImageDigest != labDigest ||
		web.PreviousImage == nil || *web.PreviousImage != web.Image || web.PreviousImageDigest == nil ||
		*web.PreviousImageDigest != labDigest {
		t.Errorf("rec_web's images are %q %v, and before %v %v", web.Image, web.ImageDigest, web.PreviousImage,
			web.PreviousImageDigest)
	}
	for _, task := range get(q, protocol.ListServiceTasks, protocol.ServiceTasksRequest{ServiceID: webID}).Items {
		if task.ImageDigest == nil || *task.ImageDigest != labDigest {
			t.Errorf("rec_web's task %s runs %v", task.ID, task.ImageDigest)
		}
	}
	if a := get(q, protocol.GetService, protocol.ServiceRequest{ServiceID: agentID}); a.PreviousImage != nil ||
		a.PreviousImageDigest != nil {
		t.Errorf("rec_agent, without a previous spec, had %v %v", a.PreviousImage, a.PreviousImageDigest)
	}

	service := func(id, name, image string, previous string) map[string]any {
		s := map[string]any{
			"ID": id, "Version": map[string]any{"Index": 7},
			"Spec": map[string]any{"Name": name, "TaskTemplate": map[string]any{
				"ContainerSpec": map[string]any{"Image": image}}},
			"CreatedAt": "2026-12-08T16:00:55Z", "UpdatedAt": "2026-12-08T16:00:55Z",
		}
		if previous != "" {
			s["PreviousSpec"] = map[string]any{"Name": name, "TaskTemplate": map[string]any{
				"ContainerSpec": map[string]any{"Image": previous}}}
		}
		return s
	}
	const (
		updatedID  = "aaaaaaaaaaaaaaaaaaaaaaaaa"
		unpinnedID = "bbbbbbbbbbbbbbbbbbbbbbbbb"
		oddID      = "ccccccccccccccccccccccccc"
	)
	q.engine.SetRecorded("services", []map[string]any{
		service(updatedID, "updated", "registry:5000/whoami:v1.12.0@"+newDigest, "registry:5000/whoami:v1.12.0@"+labDigest),
		service(unpinnedID, "unpinned", "registry:5000/whoami:v1.12.0", "registry:5000/whoami:v1.11.0"),
		service(oddID, "odd", "registry:5000/whoami:v1.12.0@sha256:ABC", ""),
	})
	task := func(id, serviceID string, slot int, image string) map[string]any {
		return map[string]any{
			"ID": id, "ServiceID": serviceID, "Slot": slot, "NodeID": "n1", "DesiredState": "running",
			"Spec":   map[string]any{"ContainerSpec": map[string]any{"Image": image}},
			"Status": map[string]any{"State": "running"}, "CreatedAt": "2026-12-08T16:00:55Z",
		}
	}
	// A rolling update, half way: a task of each digest.
	q.engine.SetRecorded("tasks", []map[string]any{
		task("t1", updatedID, 1, "registry:5000/whoami:v1.12.0@"+newDigest),
		task("t2", updatedID, 2, "registry:5000/whoami:v1.12.0@"+labDigest),
		task("t3", unpinnedID, 1, "registry:5000/whoami:v1.12.0"),
	})

	list := get(q, protocol.ListServices, protocol.Empty{})
	digests := map[string]*string{}
	for _, s := range list.Items {
		digests[s.Name] = s.ImageDigest
		if s.Image != "registry:5000/whoami:v1.12.0" {
			t.Errorf("%s's image is %q, with its digest", s.Name, s.Image)
		}
	}
	if d := digests["updated"]; d == nil || *d != newDigest || digests["unpinned"] != nil || digests["odd"] != nil {
		t.Errorf("the services' digests are %v %v %v", digests["updated"], digests["unpinned"], digests["odd"])
	}

	updated := get(q, protocol.GetService, protocol.ServiceRequest{ServiceID: updatedID})
	if updated.ImageDigest == nil || *updated.ImageDigest != newDigest || updated.PreviousImage == nil ||
		*updated.PreviousImage != "registry:5000/whoami:v1.12.0" || updated.PreviousImageDigest == nil ||
		*updated.PreviousImageDigest != labDigest {
		t.Errorf("the updated service is %+v", updated)
	}
	unpinned := get(q, protocol.GetService, protocol.ServiceRequest{ServiceID: unpinnedID})
	if unpinned.ImageDigest != nil || unpinned.PreviousImage == nil || *unpinned.PreviousImage != "registry:5000/whoami:v1.11.0" ||
		unpinned.PreviousImageDigest != nil {
		t.Errorf("the unpinned service is %+v", unpinned)
	}
	if odd := get(q, protocol.GetService, protocol.ServiceRequest{ServiceID: oddID}); odd.ImageDigest != nil ||
		odd.PreviousImage != nil || odd.PreviousImageDigest != nil {
		t.Errorf("the service with an odd digest is %+v", odd)
	}

	tasks := get(q, protocol.ListServiceTasks, protocol.ServiceTasksRequest{ServiceID: updatedID}).Items
	if len(tasks) != 2 || tasks[0].ImageDigest == nil || *tasks[0].ImageDigest != newDigest ||
		tasks[1].ImageDigest == nil || *tasks[1].ImageDigest != labDigest {
		t.Errorf("the updated service's tasks are %+v", tasks)
	}
	if tasks := get(q, protocol.ListServiceTasks, protocol.ServiceTasksRequest{ServiceID: unpinnedID}).Items; len(tasks) != 1 ||
		tasks[0].ImageDigest != nil {
		t.Errorf("the unpinned service's tasks are %+v", tasks)
	}
}

// A service's tasks are by slot, then newest first, wherever each ran; a
// global service's by node, by its host name, then newest first (#257).
func TestTaskOrder(t *testing.T) {
	q := newQuerier(t)
	const (
		appID    = "aaaaaaaaaaaaaaaaaaaaaaaaa"
		globalID = "bbbbbbbbbbbbbbbbbbbbbbbbb"
	)
	q.engine.SetRecorded("services", []map[string]any{
		{"ID": appID, "Spec": map[string]any{"Name": "demo_app", "Mode": map[string]any{"Replicated": map[string]any{"Replicas": 2}}}},
		{"ID": globalID, "Spec": map[string]any{"Name": "demo_agent", "Mode": map[string]any{"Global": map[string]any{}}}},
	})
	q.engine.SetRecorded("nodes", []map[string]any{
		{"ID": "n1", "Description": map[string]any{"Hostname": "vm-1"}},
		{"ID": "n2", "Description": map[string]any{"Hostname": "vm-2"}},
	})
	task := func(id, serviceID string, slot int, node, created string) map[string]any {
		return map[string]any{
			"ID": id, "ServiceID": serviceID, "Slot": slot, "NodeID": node, "DesiredState": "shutdown",
			"Status": map[string]any{"State": "shutdown"}, "CreatedAt": "2026-12-24T10:0" + created + ":00Z",
		}
	}
	q.engine.SetRecorded("tasks", []map[string]any{
		task("a1", appID, 1, "n1", "1"),
		task("a2", appID, 1, "n2", "2"),
		task("a3", appID, 1, "n1", "3"), // the newest of slot 1, on vm-1
		task("a4", appID, 2, "n2", "1"),
		task("a5", appID, 2, "n1", "4"),
		task("g1", globalID, 0, "n2", "1"),
		task("g2", globalID, 0, "n1", "2"),
		task("g3", globalID, 0, "n2", "3"),
		task("g4", globalID, 0, "n1", "1"),
	})
	for id, want := range map[string]string{appID: "a3 a2 a1 a5 a4", globalID: "g2 g4 g3 g1"} {
		var got []string
		for _, task := range get(q, protocol.ListServiceTasks, protocol.ServiceTasksRequest{ServiceID: id,
			IncludeHistory: true}).Items {
			got = append(got, task.ID)
		}
		if strings.Join(got, " ") != want {
			t.Errorf("the tasks of %s are %v, want %s", id, got, want)
		}
	}
}

// A service's running tasks are those whose state and desired state are
// both running (#245): the task that a failed update stops, which runs
// until it has exited, doesn't count, nor does its replacement, which
// Swarm rejected. The lists, the detail and the stacks' totals count them
// alike, from one task list per answer, whatever the number of services.
// A job's are Docker's count, since its tasks are meant to complete.
func TestRunningTasks(t *testing.T) {
	q := newQuerier(t)
	const (
		appID = "aaaaaaaaaaaaaaaaaaaaaaaaa"
		jobID = "bbbbbbbbbbbbbbbbbbbbbbbbb"
		oneID = "ccccccccccccccccccccccccc"
	)
	service := func(id, name string, mode map[string]any, status map[string]any, update map[string]any) map[string]any {
		s := map[string]any{
			"ID": id, "Version": map[string]any{"Index": 9},
			"Spec": map[string]any{"Name": name, "Labels": map[string]any{"com.docker.stack.namespace": "demo"},
				"Mode": mode, "TaskTemplate": map[string]any{"ContainerSpec": map[string]any{"Image": "whoami"}}},
			"ServiceStatus": status, "CreatedAt": "2026-12-23T10:00:00Z", "UpdatedAt": "2026-12-23T10:05:00Z",
		}
		if update != nil {
			s["UpdateStatus"] = update
		}
		return s
	}
	const message = "update paused due to failure or early termination of task y2m1"
	q.engine.SetRecorded("services", []map[string]any{
		// As Docker counts them, while the old task stops: 2 of 2.
		service(appID, "demo_app", map[string]any{"Replicated": map[string]any{"Replicas": 2}},
			map[string]any{"RunningTasks": 2, "DesiredTasks": 2},
			map[string]any{"State": "paused", "Message": message, "StartedAt": "2026-12-23T10:05:00Z"}),
		service(jobID, "demo_job", map[string]any{"ReplicatedJob": map[string]any{"MaxConcurrent": 2, "TotalCompletions": 4}},
			map[string]any{"RunningTasks": 1, "DesiredTasks": 2, "CompletedTasks": 3}, nil),
		service(oneID, "demo_one", map[string]any{"Replicated": map[string]any{"Replicas": 1}},
			map[string]any{"RunningTasks": 1, "DesiredTasks": 1}, nil),
	})
	task := func(id, serviceID string, slot int, desired, state string) map[string]any {
		return map[string]any{
			"ID": id, "ServiceID": serviceID, "Slot": slot, "NodeID": "n1", "DesiredState": desired,
			"Status": map[string]any{"State": state}, "CreatedAt": "2026-12-23T10:05:00Z",
		}
	}
	q.engine.SetRecorded("tasks", []map[string]any{
		task("t1", appID, 1, "shutdown", "running"), // the old task, stopping
		task("t2", appID, 1, "running", "rejected"), // its replacement: No such image
		task("t3", appID, 2, "running", "running"),
		task("t4", appID, 2, "shutdown", "shutdown"), // the history
		task("t5", jobID, 1, "complete", "running"),
		task("t6", jobID, 2, "complete", "complete"),
		task("t7", oneID, 1, "running", "running"),
	})
	tasks := func() (n int) {
		for _, path := range q.engine.Calls() {
			if path == "/tasks" {
				n++
			}
		}
		return n
	}
	want := map[string]protocol.ServiceReplicas{
		"demo_app": {Running: 1, Desired: 2},
		"demo_job": {Running: 1, Desired: 2, Completed: 3},
		"demo_one": {Running: 1, Desired: 1},
	}
	for name, list := range map[string]func() protocol.ServiceList{
		"list_services": func() protocol.ServiceList { return get(q, protocol.ListServices, protocol.Empty{}) },
		"list_stack_services": func() protocol.ServiceList {
			return get(q, protocol.ListStackServices, protocol.StackRequest{Stack: "demo"})
		},
	} {
		before := tasks()
		items := list().Items
		if n := tasks() - before; n != 1 {
			t.Errorf("%s listed the tasks %d times", name, n)
		}
		if len(items) != 3 {
			t.Fatalf("%s = %+v", name, items)
		}
		for _, s := range items {
			if s.Replicas != want[s.Name] {
				t.Errorf("%s: %s's replicas are %+v, want %+v", name, s.Name, s.Replicas, want[s.Name])
			}
			before := tasks()
			if d := get(q, protocol.GetService, protocol.ServiceRequest{ServiceID: s.ID}); !reflect.DeepEqual(d.Service, s) {
				t.Errorf("%s: the detail's service is %+v, not the list's %+v", name, d.Service, s)
			}
			if n := tasks() - before; n != 1 {
				t.Errorf("get_service of %s listed the tasks %d times", s.Name, n)
			}
		}
		if app := items[0]; app.Update == nil || app.Update.State != "paused" || app.Update.Message != message {
			t.Errorf("%s: demo_app's update is %+v", name, app.Update)
		}
	}
	before := tasks()
	stacks := get(q, protocol.ListStacks, protocol.Empty{})
	if n := tasks() - before; n != 1 {
		t.Errorf("list_stacks listed the tasks %d times", n)
	}
	i := slices.IndexFunc(stacks.Items, func(st protocol.Stack) bool { return st.Name == "demo" })
	if i < 0 || stacks.Items[i].Replicas != (protocol.Replicas{Running: 3, Desired: 5}) {
		t.Errorf("the stacks are %+v, want demo with 3 of 5 running", stacks.Items)
	}
}
