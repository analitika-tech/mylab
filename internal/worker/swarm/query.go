package swarm

import (
	"cmp"
	"context"
	"encoding/json"
	"regexp"
	"slices"
	"strings"
	"time"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/api/types/swarm"
	"github.com/moby/moby/api/types/system"
	"github.com/moby/moby/client"

	"github.com/analitika-tech/myLab/internal/platform/imageref"
	"github.com/analitika-tech/myLab/internal/worker/driver"
	"github.com/analitika-tech/myLab/protocol"
	"github.com/analitika-tech/myLab/protocol/mux"
)

var (
	// serviceID is Swarm's ID format: a request names a service by its
	// ID, never by its name, or a prefix of its ID.
	serviceID = regexp.MustCompile(`^[a-z0-9]{25}$`)
	// stackLabel is a stack's name, as its namespace's label has it: of
	// my-lab's stacks, and of those deployed outside it.
	stackLabel = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,62}$`)
)

// listMargin is how much room a list leaves in its answer's frame, below
// the protocol's largest message, for the envelope.
const listMargin = 4 << 10

// queryCommands are the read-only commands about the swarm (MON-01): each
// checks that the node is a manager with control available, and then
// reads the Docker API, which it never caches.
func (d *Driver) queryCommands() []driver.Command {
	return []driver.Command{
		query(d, protocol.GetClusterHealth, d.clusterHealth),
		query(d, protocol.ListNodes, d.listNodes),
		query(d, protocol.ListStacks, d.listStacks),
		query(d, protocol.ListServices, func(ctx context.Context, _ protocol.Empty, _ system.Info) (protocol.ServiceList, error) {
			return d.listServices(ctx, "")
		}),
		query(d, protocol.ListStackServices, func(ctx context.Context, req protocol.StackRequest, _ system.Info) (protocol.ServiceList, error) {
			if !stackLabel.MatchString(req.Stack) {
				return protocol.ServiceList{}, protocol.Errorf(protocol.CodeBadRequest,
					"the stack %q isn't 1 to 63 letters, digits, and _ . -, starting with a letter or a digit", req.Stack)
			}
			return d.listServices(ctx, req.Stack)
		}),
		query(d, protocol.GetService, d.getService),
		query(d, protocol.ListServiceTasks, d.listServiceTasks),
	}
}

// query is the command c, whose handler h runs once the node is a manager
// with control available; it logs the command's name and duration, never
// its result.
func query[Req, Resp any](d *Driver, c protocol.Unary[Req, Resp], h func(context.Context, Req, system.Info) (Resp, error)) driver.Command {
	return driver.Command{Name: c.Name, Register: func(m *mux.Mux) {
		mux.Handle(m, c, func(ctx context.Context, req Req) (Resp, error) {
			start := time.Now()
			defer func() { d.opts.Log.Debug("served a query", "cmd", c.Name, "duration", time.Since(start).String()) }()
			info, err := d.managerInfo(ctx)
			if err != nil {
				var zero Resp
				return zero, err
			}
			return h(ctx, req, info)
		})
	}}
}

// managerInfo returns the engine's information, unless the node isn't an
// active manager with control available: not_manager, which may be retried
// on another manager. An engine that doesn't answer is docker_unavailable.
func (d *Driver) managerInfo(ctx context.Context) (system.Info, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	res, err := d.docker.Info(ctx, client.InfoOptions{})
	if err != nil {
		return system.Info{}, protocol.Errorf(protocol.CodeDockerUnavailable, "the Docker engine doesn't answer: %v", err)
	}
	if res.Info.Swarm.LocalNodeState != swarm.LocalNodeStateActive || !res.Info.Swarm.ControlAvailable {
		e := protocol.Errorf(protocol.CodeNotManager, "this node isn't an active manager of the swarm with control available")
		e.Retryable = true
		return system.Info{}, e
	}
	return res.Info, nil
}

// dockerError returns the error of a Docker call: docker_unavailable when
// the engine doesn't answer, else docker_error, with Docker's message.
func dockerError(err error) error {
	if client.IsErrConnectionFailed(err) {
		return protocol.Errorf(protocol.CodeDockerUnavailable, "the Docker engine doesn't answer: %v", err)
	}
	return protocol.Errorf(protocol.CodeDockerError, "%s", dockerMessage(err))
}

// dockerMessage is Docker's message of an error, without the client's
// prefix.
func dockerMessage(err error) string {
	return strings.TrimPrefix(err.Error(), "Error response from daemon: ")
}

// utc returns the time in UTC, or nil for the zero time.
func utc(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return new(t.UTC())
}

// clusterHealth counts the nodes and managers by state, from the node
// list, which is also how it finds the leader. Without a leader, Docker
// can't list the nodes: the answer then has the counts of the engine's
// information, as unknown, no quorum, and Docker's message.
func (d *Driver) clusterHealth(ctx context.Context, _ protocol.Empty, info system.Info) (protocol.ClusterHealth, error) {
	var h protocol.ClusterHealth
	if c := info.Swarm.Cluster; c != nil {
		h.ClusterID, h.CreatedAt = c.ID, utc(c.CreatedAt)
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	nodes, err := d.docker.NodeList(ctx, client.NodeListOptions{})
	if err != nil {
		if client.IsErrConnectionFailed(err) {
			return h, dockerError(err)
		}
		msg := dockerMessage(err)
		h.Nodes = protocol.NodeCounts{Total: info.Swarm.Nodes, Unknown: info.Swarm.Nodes}
		h.Managers = protocol.Managers{Total: info.Swarm.Managers}
		h.Error = &msg
		return h, nil
	}
	for _, n := range nodes.Items {
		h.Nodes.Total++
		switch n.Status.State {
		case swarm.NodeStateReady:
			h.Nodes.Ready++
		case swarm.NodeStateDown:
			h.Nodes.Down++
		case swarm.NodeStateDisconnected:
			h.Nodes.Disconnected++
		default:
			h.Nodes.Unknown++
		}
		if n.ManagerStatus == nil {
			continue
		}
		h.Managers.Total++
		if n.ManagerStatus.Reachability == swarm.ReachabilityReachable {
			h.Managers.Reachable++
		} else {
			h.Managers.Unreachable++
		}
		if n.ManagerStatus.Leader {
			h.Leader = &protocol.Leader{NodeID: n.ID, Hostname: n.Description.Hostname}
		}
	}
	h.Quorum = h.Managers.Reachable > h.Managers.Total/2
	return h, nil
}

// listNodes lists the nodes, by host name.
func (d *Driver) listNodes(ctx context.Context, _ protocol.Empty, _ system.Info) (protocol.NodeList, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	nodes, err := d.docker.NodeList(ctx, client.NodeListOptions{})
	if err != nil {
		return protocol.NodeList{}, dockerError(err)
	}
	items := make([]protocol.Node, len(nodes.Items))
	for i, n := range nodes.Items {
		items[i] = protocol.Node{
			ID: n.ID, Hostname: n.Description.Hostname, Role: string(n.Spec.Role),
			Availability: string(n.Spec.Availability), State: string(n.Status.State), Message: n.Status.Message,
			Address: n.Status.Addr, EngineVersion: n.Description.Engine.EngineVersion,
			Platform:  protocol.Platform{OS: n.Description.Platform.OS, Arch: goArch(n.Description.Platform.Architecture)},
			Resources: protocol.Resources{NanoCPUs: n.Description.Resources.NanoCPUs, MemoryBytes: n.Description.Resources.MemoryBytes},
			Labels:    orEmpty(n.Spec.Labels), CreatedAt: n.CreatedAt.UTC(), UpdatedAt: n.UpdatedAt.UTC(),
		}
		if ms := n.ManagerStatus; ms != nil {
			items[i].Leader, items[i].Reachability = ms.Leader, new(string(ms.Reachability))
		}
	}
	slices.SortFunc(items, func(a, b protocol.Node) int { return strings.Compare(a.Hostname, b.Hostname) })
	var out protocol.NodeList
	out.Items, out.Truncated = fit(items, d.opts.MaxMessageBytes)
	return out, nil
}

// listStacks finds the stacks through their namespace's label, on the
// services, networks, configs and secrets: a stack whose services are
// gone, but whose networks or secrets remain, is listed too.
func (d *Driver) listStacks(ctx context.Context, _ protocol.Empty, _ system.Info) (protocol.StackList, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	filters := client.Filters{}.Add("label", labelNamespace)
	stacks := map[string]*protocol.Stack{}
	stack := func(labels map[string]string) *protocol.Stack {
		name := labels[labelNamespace]
		if name == "" {
			return nil
		}
		if stacks[name] == nil {
			stacks[name] = &protocol.Stack{Name: name}
		}
		return stacks[name]
	}
	services, err := d.docker.ServiceList(ctx, client.ServiceListOptions{Filters: filters, Status: true})
	if err != nil {
		return protocol.StackList{}, dockerError(err)
	}
	running, err := d.runningTasks(ctx, filters)
	if err != nil {
		return protocol.StackList{}, err
	}
	for _, s := range services.Items {
		if st := stack(s.Spec.Labels); st != nil {
			st.Services++
			st.Replicas.Running += runningOf(s, running)
			if s.ServiceStatus != nil {
				st.Replicas.Desired += s.ServiceStatus.DesiredTasks
			}
		}
	}
	networks, err := d.docker.NetworkList(ctx, client.NetworkListOptions{Filters: filters})
	if err != nil {
		return protocol.StackList{}, dockerError(err)
	}
	for _, n := range networks.Items {
		if st := stack(n.Labels); st != nil {
			st.Networks++
		}
	}
	configs, err := d.docker.ConfigList(ctx, client.ConfigListOptions{Filters: filters})
	if err != nil {
		return protocol.StackList{}, dockerError(err)
	}
	for _, c := range configs.Items {
		if st := stack(c.Spec.Labels); st != nil {
			st.Configs++
		}
	}
	secrets, err := d.docker.SecretList(ctx, client.SecretListOptions{Filters: filters})
	if err != nil {
		return protocol.StackList{}, dockerError(err)
	}
	for _, s := range secrets.Items {
		if st := stack(s.Spec.Labels); st != nil {
			st.Secrets++
		}
	}
	items := make([]protocol.Stack, 0, len(stacks))
	for _, st := range stacks {
		items = append(items, *st)
	}
	slices.SortFunc(items, func(a, b protocol.Stack) int { return strings.Compare(a.Name, b.Name) })
	var out protocol.StackList
	out.Items, out.Truncated = fit(items, d.opts.MaxMessageBytes)
	return out, nil
}

// listServices lists the services, by name: every one, or those labelled
// with the stack, when it's set.
func (d *Driver) listServices(ctx context.Context, stack string) (protocol.ServiceList, error) {
	sctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	opts := client.ServiceListOptions{Status: true}
	if stack != "" {
		opts.Filters = client.Filters{}.Add("label", labelNamespace+"="+stack)
	}
	services, err := d.docker.ServiceList(sctx, opts)
	if err != nil {
		return protocol.ServiceList{}, dockerError(err)
	}
	// The tasks and the networks, each with a timeout of its own: a long
	// list of services may take most of theirs.
	tasks := client.Filters{}
	if stack != "" {
		tasks = tasks.Add("label", labelNamespace+"="+stack)
	}
	running, err := d.runningTasks(ctx, tasks)
	if err != nil {
		return protocol.ServiceList{}, err
	}
	networks, err := d.networkNames(ctx)
	if err != nil {
		return protocol.ServiceList{}, err
	}
	items := make([]protocol.Service, 0, len(services.Items))
	for _, s := range services.Items {
		if stack != "" && s.Spec.Labels[labelNamespace] != stack {
			continue
		}
		items = append(items, serviceOf(s, networks, running))
	}
	slices.SortFunc(items, func(a, b protocol.Service) int { return strings.Compare(a.Name, b.Name) })
	var out protocol.ServiceList
	out.Items, out.Truncated = fit(items, d.opts.MaxMessageBytes)
	return out, nil
}

// runningTasks counts each service's tasks that run, and that Swarm means
// to run (#245): those whose state and desired state are both running, by
// the service's ID, from one list of the tasks whose desired state is
// running, narrowed by the filters, as to a stack's or a service's, never
// one list per service. Docker's ServiceStatus.RunningTasks counts every
// task whose state is running, whatever its desired state: a task that an
// update stops counts until it has exited, which may take the service's
// stop_grace_period, while its replacement may never run.
func (d *Driver) runningTasks(ctx context.Context, filters client.Filters) (map[string]uint64, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	tasks, err := d.docker.TaskList(ctx, client.TaskListOptions{
		Filters: filters.Clone().Add("desired-state", string(swarm.TaskStateRunning))})
	if err != nil {
		return nil, dockerError(err)
	}
	running := map[string]uint64{}
	for _, t := range tasks.Items {
		if t.DesiredState == swarm.TaskStateRunning && t.Status.State == swarm.TaskStateRunning {
			running[t.ServiceID]++
		}
	}
	return running, nil
}

// runningOf returns how many of the service's tasks run, of running, the
// counts by service ID; a job's are Docker's count of its current
// iteration, since Swarm means a job's tasks to complete, never to run.
func runningOf(s swarm.Service, running map[string]uint64) uint64 {
	if s.Spec.Mode.ReplicatedJob != nil || s.Spec.Mode.GlobalJob != nil {
		if s.ServiceStatus == nil {
			return 0
		}
		return s.ServiceStatus.RunningTasks
	}
	return running[s.ID]
}

// networkNames returns the networks' names, by ID.
func (d *Driver) networkNames(ctx context.Context) (map[string]string, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	networks, err := d.docker.NetworkList(ctx, client.NetworkListOptions{})
	if err != nil {
		return nil, dockerError(err)
	}
	names := make(map[string]string, len(networks.Items))
	for _, n := range networks.Items {
		names[n.ID] = n.Name
	}
	return names, nil
}

// serviceOf returns a service as the lists show it, with the names of its
// networks, or the ID of one that networks, the names by ID, doesn't have,
// and its running tasks, of running, the counts by service ID.
func serviceOf(s swarm.Service, networks map[string]string, running map[string]uint64) protocol.Service {
	// Lists are empty, never null.
	out := protocol.Service{
		ID: s.ID, Name: s.Spec.Name, Mode: modeOf(s.Spec.Mode), CreatedAt: s.CreatedAt.UTC(), UpdatedAt: s.UpdatedAt.UTC(),
		Ports: []protocol.Port{}, Networks: []string{},
	}
	for _, p := range s.Endpoint.Ports {
		out.Ports = append(out.Ports, protocol.Port{Protocol: string(p.Protocol), TargetPort: p.TargetPort,
			PublishedPort: p.PublishedPort, PublishMode: string(p.PublishMode)})
	}
	for _, n := range s.Spec.TaskTemplate.Networks {
		out.Networks = append(out.Networks, cmp.Or(networks[n.Target], n.Target))
	}
	if ns := s.Spec.Labels[labelNamespace]; ns != "" {
		out.Stack = &ns
	}
	if cs := s.Spec.TaskTemplate.ContainerSpec; cs != nil {
		// The digest that docker stack deploy pins, apart.
		out.Image, out.ImageDigest = splitImage(cs.Image)
	}
	if st := s.ServiceStatus; st != nil {
		out.Replicas = protocol.ServiceReplicas{Desired: st.DesiredTasks, Completed: st.CompletedTasks}
	}
	out.Replicas.Running = runningOf(s, running)
	if u := s.UpdateStatus; u != nil {
		out.Update = &protocol.UpdateStatus{State: string(u.State), Message: u.Message}
		if u.StartedAt != nil {
			out.Update.StartedAt = utc(*u.StartedAt)
		}
		if u.CompletedAt != nil {
			out.Update.CompletedAt = utc(*u.CompletedAt)
		}
	}
	return out
}

// splitImage returns an image reference without its digest, and the
// digest, or nil when it isn't pinned (imageref.Split).
func splitImage(ref string) (string, *string) {
	image, _ := imageref.Split(ref)
	return image, imageref.Digest(ref)
}

// modeOf returns a service's mode's name.
func modeOf(m swarm.ServiceMode) string {
	switch {
	case m.Global != nil:
		return "global"
	case m.ReplicatedJob != nil:
		return "replicated-job"
	case m.GlobalJob != nil:
		return "global-job"
	default:
		return "replicated"
	}
}

// inspectService returns the service whose ID is id: an ID that isn't
// Swarm's is bad_request, and a service whose ID isn't id is not_found,
// since Docker's inspect takes names and prefixes of IDs too.
func (d *Driver) inspectService(ctx context.Context, id string) (swarm.Service, error) {
	if !serviceID.MatchString(id) {
		return swarm.Service{}, protocol.Errorf(protocol.CodeBadRequest,
			"the service ID %q isn't 25 lower-case letters and digits", id)
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	res, err := d.docker.ServiceInspect(ctx, id, client.ServiceInspectOptions{})
	if cerrdefs.IsNotFound(err) || err == nil && res.Service.ID != id {
		return swarm.Service{}, protocol.Errorf(protocol.CodeNotFound, "no service has the ID %s", id)
	}
	if err != nil {
		return swarm.Service{}, dockerError(err)
	}
	return res.Service, nil
}

// getService returns the service with the ID, in detail: its environment
// variables' names, never their values.
func (d *Driver) getService(ctx context.Context, req protocol.ServiceRequest, _ system.Info) (protocol.ServiceDetail, error) {
	s, err := d.inspectService(ctx, req.ServiceID)
	if err != nil {
		return protocol.ServiceDetail{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	// The list has the desired and completed tasks' counts, which the
	// inspect doesn't, and the tasks the running ones, as the lists count
	// them.
	list, err := d.docker.ServiceList(ctx, client.ServiceListOptions{Filters: client.Filters{}.Add("id", s.ID), Status: true})
	if err != nil {
		return protocol.ServiceDetail{}, dockerError(err)
	}
	for _, l := range list.Items {
		if l.ID == s.ID {
			s.ServiceStatus = l.ServiceStatus
		}
	}
	running, err := d.runningTasks(ctx, client.Filters{}.Add("service", s.ID))
	if err != nil {
		return protocol.ServiceDetail{}, err
	}
	networks, err := d.networkNames(ctx)
	if err != nil {
		return protocol.ServiceDetail{}, err
	}
	// Lists and labels are empty, never null.
	out := protocol.ServiceDetail{
		Service: serviceOf(s, networks, running), Labels: orEmpty(s.Spec.Labels), Version: s.Version.Index,
		Mounts: []protocol.Mount{}, Configs: []protocol.FileRef{}, Secrets: []protocol.FileRef{},
		EnvNames: []string{}, Command: []string{}, Args: []string{}, Constraints: []string{},
	}
	tt := s.Spec.TaskTemplate
	if cs := tt.ContainerSpec; cs != nil {
		for _, m := range cs.Mounts {
			out.Mounts = append(out.Mounts, protocol.Mount{Type: string(m.Type), Source: m.Source, Target: m.Target,
				ReadOnly: m.ReadOnly})
		}
		for _, c := range cs.Configs {
			ref := protocol.FileRef{Name: c.ConfigName}
			if c.File != nil {
				ref.Target = c.File.Name
			}
			out.Configs = append(out.Configs, ref)
		}
		for _, sec := range cs.Secrets {
			ref := protocol.FileRef{Name: sec.SecretName}
			if sec.File != nil {
				ref.Target = sec.File.Name
			}
			out.Secrets = append(out.Secrets, ref)
		}
		for _, kv := range cs.Env {
			name, _, _ := strings.Cut(kv, "=")
			out.EnvNames = append(out.EnvNames, name)
		}
		slices.Sort(out.EnvNames)
		out.Command = append(out.Command, cs.Command...)
		out.Args = append(out.Args, cs.Args...)
	}
	if p := tt.Placement; p != nil {
		out.Constraints = append(out.Constraints, p.Constraints...)
	}
	if r := tt.Resources; r != nil {
		if l := r.Limits; l != nil {
			out.Resources.Limits = &protocol.Resources{NanoCPUs: l.NanoCPUs, MemoryBytes: l.MemoryBytes}
		}
		if rv := r.Reservations; rv != nil {
			out.Resources.Reservations = &protocol.Resources{NanoCPUs: rv.NanoCPUs, MemoryBytes: rv.MemoryBytes}
		}
	}
	if rp := tt.RestartPolicy; rp != nil {
		out.RestartPolicy = &protocol.RestartPolicy{Condition: string(rp.Condition), MaxAttempts: rp.MaxAttempts,
			Delay: durationOf(rp.Delay), Window: durationOf(rp.Window)}
	}
	if uc := s.Spec.UpdateConfig; uc != nil {
		out.UpdateConfig = &protocol.UpdateConfig{Parallelism: uc.Parallelism, Delay: uc.Delay.String(),
			FailureAction: string(uc.FailureAction), Monitor: uc.Monitor.String(), MaxFailureRatio: uc.MaxFailureRatio,
			Order: string(uc.Order)}
	}
	// What docker service rollback would return to.
	if ps := s.PreviousSpec; ps != nil && ps.TaskTemplate.ContainerSpec != nil {
		image, digest := splitImage(ps.TaskTemplate.ContainerSpec.Image)
		out.PreviousImage, out.PreviousImageDigest = &image, digest
	}
	return out, nil
}

// orEmpty returns the labels, or an empty map for none: never null.
func orEmpty(m map[string]string) map[string]string {
	if m == nil {
		return map[string]string{}
	}
	return m
}

// durationOf returns a duration as Go writes it, or nil.
func durationOf(d *time.Duration) *string {
	if d == nil {
		return nil
	}
	return new(d.String())
}

// listServiceTasks lists the service's tasks: its working set, without
// the tasks whose desired state is shutdown, unless the history is wanted
// too. They're ordered by slot, then newest first, wherever each ran
// (#257); a global service's, which have no slots, by node, by its host
// name, then newest first.
func (d *Driver) listServiceTasks(ctx context.Context, req protocol.ServiceTasksRequest, _ system.Info) (protocol.TaskList, error) {
	s, err := d.inspectService(ctx, req.ServiceID)
	if err != nil {
		return protocol.TaskList{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	tasks, err := d.docker.TaskList(ctx, client.TaskListOptions{Filters: client.Filters{}.Add("service", s.ID)})
	if err != nil {
		return protocol.TaskList{}, dockerError(err)
	}
	nodes, err := d.docker.NodeList(ctx, client.NodeListOptions{})
	if err != nil {
		return protocol.TaskList{}, dockerError(err)
	}
	hostnames := map[string]string{}
	for _, n := range nodes.Items {
		hostnames[n.ID] = n.Description.Hostname
	}
	items := []protocol.Task{}
	for _, t := range tasks.Items {
		if t.ServiceID != s.ID || !req.IncludeHistory && t.DesiredState == swarm.TaskStateShutdown {
			continue
		}
		task := protocol.Task{
			ID: t.ID, Slot: t.Slot, NodeID: t.NodeID, NodeHostname: hostnames[t.NodeID],
			DesiredState: string(t.DesiredState), State: string(t.Status.State), Message: t.Status.Message,
			Error: t.Status.Err, CreatedAt: t.CreatedAt.UTC(), UpdatedAt: t.UpdatedAt.UTC(),
		}
		if cs := t.Status.ContainerStatus; cs != nil {
			task.ContainerID, task.ExitCode = cs.ContainerID, new(cs.ExitCode)
		}
		// The task's own spec: what its container was created from.
		if cs := t.Spec.ContainerSpec; cs != nil {
			task.ImageDigest = imageref.Digest(cs.Image)
		}
		items = append(items, task)
	}
	slices.SortFunc(items, func(a, b protocol.Task) int {
		if c := cmp.Compare(a.Slot, b.Slot); c != 0 || a.Slot > 0 {
			return cmp.Or(c, b.CreatedAt.Compare(a.CreatedAt), strings.Compare(a.ID, b.ID))
		}
		return cmp.Or(strings.Compare(a.NodeHostname, b.NodeHostname), strings.Compare(a.NodeID, b.NodeID),
			b.CreatedAt.Compare(a.CreatedAt), strings.Compare(a.ID, b.ID))
	})
	var out protocol.TaskList
	out.Items, out.Truncated = fit(items, d.opts.MaxMessageBytes)
	return out, nil
}

// fit returns as many of the items as an answer of at most limit bytes,
// encoded, less listMargin for the envelope, holds, and whether it left
// some out.
func fit[T any](items []T, limit int) ([]T, bool) {
	budget := limit - listMargin
	size := len(`{"items":[],"truncated":false}`)
	for i, item := range items {
		b, err := json.Marshal(item)
		if err != nil {
			return items[:i], true
		}
		size += len(b) + 1
		if size > budget {
			return items[:i], true
		}
	}
	return items, false
}
