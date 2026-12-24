package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sync"
	"time"

	"github.com/analitika-tech/mylab/internal/master/gateway"
	"github.com/analitika-tech/mylab/internal/master/servers"
	"github.com/analitika-tech/mylab/protocol"
)

// The queries' pace.
const (
	// QueryTimeout is how long a query waits for a manager's answer.
	QueryTimeout = 10 * time.Second
	// ShareFor is how long a query's answer serves identical queries of
	// the project after it arrives.
	ShareFor = 2 * time.Second
)

// serviceIDFormat is Swarm's ID format: a path's service ID that isn't is
// ErrServiceNotFound, without asking a worker.
var serviceIDFormat = regexp.MustCompile(`^[a-z0-9]{25}$`)

// ValidServiceID reports whether the ID is in Swarm's format.
func ValidServiceID(id string) bool {
	return serviceIDFormat.MatchString(id)
}

// sharing shares the queries of a project: identical ones in flight share
// one worker call, whose answer serves them for ShareFor after it arrives.
// It's the only cache, in memory, and failures aren't shared after they
// return.
type sharing struct {
	mu    sync.Mutex
	calls map[string]*sharedCall
}

type sharedCall struct {
	done chan struct{}
	raw  json.RawMessage
	src  Target
	at   time.Time
	err  error
}

// query asks the project's managers the command with the request, as
// identical queries share, and returns the answer, its source and when it
// came.
func (s *Swarm) query(ctx context.Context, projectID, cmd string, req any) (json.RawMessage, Observed, error) {
	payload, err := json.Marshal(req)
	if err != nil {
		return nil, Observed{}, err
	}
	key := projectID + "\x00" + cmd + "\x00" + string(payload)
	s.share.mu.Lock()
	if s.share.calls == nil {
		s.share.calls = map[string]*sharedCall{}
	}
	c := s.share.calls[key]
	if c != nil {
		select {
		case <-c.done:
			if c.err != nil || s.now().Sub(c.at) >= ShareFor {
				c = nil
			}
		default:
		}
	}
	if c == nil {
		c = &sharedCall{done: make(chan struct{})}
		s.share.calls[key] = c
		go s.run(key, c, projectID, cmd, payload) //nolint:gosec // G118: a shared call outlives each caller's request.
	}
	s.share.mu.Unlock()
	select {
	case <-c.done:
		return c.raw, Observed{At: c.at, Source: c.src}, c.err
	case <-ctx.Done():
		return nil, Observed{}, context.Cause(ctx)
	}
}

// run makes a shared call, which no caller's cancel ends, and forgets it
// once it has failed, or ShareFor after it arrived.
func (s *Swarm) run(key string, c *sharedCall, projectID, cmd string, payload json.RawMessage) {
	c.raw, c.src, c.err = s.ask(context.Background(), projectID, cmd, payload)
	c.at = s.now()
	close(c.done)
	forget := func() {
		s.share.mu.Lock()
		defer s.share.mu.Unlock()
		if s.share.calls[key] == c {
			delete(s.share.calls, key)
		}
	}
	if c.err != nil {
		forget()
		return
	}
	time.AfterFunc(ShareFor, forget)
}

// queryCandidates are the candidates that serve the command.
func (s *Swarm) queryCandidates(ctx context.Context, projectID, cmd string) ([]Target, error) {
	targets, err := s.servers.ProjectTargets(ctx, projectID)
	if err != nil {
		return nil, err
	}
	connected := map[string]gateway.Info{}
	for _, i := range s.gw.ProjectWhere(projectID, func(i gateway.Info) bool {
		return i.Facts.Swarm.ControlAvailable && slices.Contains(i.Capabilities, cmd)
	}) {
		connected[i.ServerID] = i
	}
	var out []Target
	for _, t := range targets {
		if t.ClusterRole != servers.ClusterRoleManager {
			continue
		}
		if i, ok := connected[t.ID]; ok {
			out = append(out, Target{WorkerID: i.WorkerID, ServerID: t.ID, ServerName: t.Name})
		}
	}
	return out, nil
}

// ask asks the first candidate the command, with QueryTimeout, without
// the check before a deploy: the worker checks that it's a manager on
// every query, and a query carries nothing secret. not_manager,
// worker_disconnected, busy and docker_unavailable are retried once, on
// the next candidate; a timeout isn't. Its errors are mapped here, and
// only here.
func (s *Swarm) ask(ctx context.Context, projectID, cmd string, payload json.RawMessage) (json.RawMessage, Target, error) {
	cands, err := s.queryCandidates(ctx, projectID, cmd)
	if err != nil {
		return nil, Target{}, err
	}
	if len(cands) == 0 {
		return nil, Target{}, s.noCandidate(ctx, projectID, cmd)
	}
	retried := false
	for _, t := range cands {
		raw, err := s.askOne(ctx, t, cmd, payload)
		if err == nil {
			return raw, t, nil
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return nil, t, ErrWorkerTimeout
		}
		pe, ok := errors.AsType[*protocol.Error](err)
		if !ok {
			s.log.Error("a query failed", "worker_id", t.WorkerID, "cmd", cmd, "error", err.Error())
			return nil, t, fmt.Errorf("orchestrator: %s on the worker %s: %w", cmd, t.WorkerID, err)
		}
		switch pe.Code {
		case protocol.CodeNotManager, protocol.CodeWorkerDisconnected, protocol.CodeWorkerUnavailable,
			protocol.CodeBusy, protocol.CodeDockerUnavailable:
			if !retried {
				retried = true
				continue
			}
			return nil, t, ErrClusterUnavailable
		case protocol.CodeDeadlineExceeded:
			return nil, t, ErrWorkerTimeout
		case protocol.CodeDockerError:
			return nil, t, clusterUnavailable(pe.Message)
		case protocol.CodeNotFound:
			return nil, t, ErrServiceNotFound
		default:
			s.log.Error("a query failed", "worker_id", t.WorkerID, "cmd", cmd, "code", pe.Code, "error", pe.Message)
			return nil, t, fmt.Errorf("orchestrator: %s on the worker %s: %w", cmd, t.WorkerID, pe)
		}
	}
	return nil, Target{}, ErrClusterUnavailable
}

// askOne calls the command on the target, with QueryTimeout.
func (s *Swarm) askOne(ctx context.Context, t Target, cmd string, payload json.RawMessage) (json.RawMessage, error) {
	m, err := s.gw.Mux(t.WorkerID, cmd)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, s.queryTimeout)
	defer cancel()
	raw, err := m.CallRaw(ctx, cmd, payload)
	if err != nil && ctx.Err() != nil {
		return nil, context.DeadlineExceeded
	}
	return raw, err
}

// decode decodes a query's answer.
func decode[T any](raw json.RawMessage, cmd string) (T, error) {
	var v T
	if err := json.Unmarshal(raw, &v); err != nil {
		return v, fmt.Errorf("orchestrator: the answer of %s doesn't decode: %w", cmd, err)
	}
	return v, nil
}

// ClusterHealth answers the cluster's health.
func (s *Swarm) ClusterHealth(ctx context.Context, projectID string) (ClusterHealth, error) {
	raw, obs, err := s.query(ctx, projectID, protocol.CmdSwarmGetClusterHealth, protocol.Empty{})
	if err != nil {
		return ClusterHealth{}, err
	}
	h, err := decode[protocol.ClusterHealth](raw, protocol.CmdSwarmGetClusterHealth)
	if err != nil {
		return ClusterHealth{}, err
	}
	out := ClusterHealth{
		Observed: obs, ClusterID: h.ClusterID, CreatedAt: h.CreatedAt, Quorum: h.Quorum, Error: h.Error,
		Nodes: NodeCounts{Total: h.Nodes.Total, Ready: h.Nodes.Ready, Down: h.Nodes.Down,
			Disconnected: h.Nodes.Disconnected, Unknown: h.Nodes.Unknown},
		Managers: ManagerCounts{Total: h.Managers.Total, Reachable: h.Managers.Reachable, Unreachable: h.Managers.Unreachable},
	}
	if h.Leader != nil {
		out.Leader = &Leader{NodeID: h.Leader.NodeID, Hostname: h.Leader.Hostname}
	}
	return out, nil
}

// Nodes lists the cluster's nodes.
func (s *Swarm) Nodes(ctx context.Context, projectID string) (NodeList, error) {
	raw, obs, err := s.query(ctx, projectID, protocol.CmdSwarmListNodes, protocol.Empty{})
	if err != nil {
		return NodeList{}, err
	}
	l, err := decode[protocol.NodeList](raw, protocol.CmdSwarmListNodes)
	if err != nil {
		return NodeList{}, err
	}
	out := NodeList{Observed: obs, Truncated: l.Truncated, Items: make([]Node, len(l.Items))}
	for i, n := range l.Items {
		out.Items[i] = Node{
			ID: n.ID, Hostname: n.Hostname, Role: n.Role, Availability: n.Availability, State: n.State, Message: n.Message,
			Address: n.Address, EngineVersion: n.EngineVersion, OS: n.Platform.OS, Arch: n.Platform.Arch,
			NanoCPUs: n.Resources.NanoCPUs, MemoryBytes: n.Resources.MemoryBytes, Labels: n.Labels, Leader: n.Leader,
			Reachability: n.Reachability, CreatedAt: n.CreatedAt, UpdatedAt: n.UpdatedAt,
		}
	}
	return out, nil
}

// Stacks lists the stacks in the cluster.
func (s *Swarm) Stacks(ctx context.Context, projectID string) (StackList, error) {
	raw, obs, err := s.query(ctx, projectID, protocol.CmdSwarmListStacks, protocol.Empty{})
	if err != nil {
		return StackList{}, err
	}
	l, err := decode[protocol.StackList](raw, protocol.CmdSwarmListStacks)
	if err != nil {
		return StackList{}, err
	}
	out := StackList{Observed: obs, Truncated: l.Truncated, Items: make([]Stack, len(l.Items))}
	for i, st := range l.Items {
		out.Items[i] = Stack{Name: st.Name, Services: st.Services, Networks: st.Networks, Configs: st.Configs,
			Secrets: st.Secrets, Running: st.Replicas.Running, Desired: st.Replicas.Desired}
	}
	return out, nil
}

// Services lists the services: every one, or the stack's.
func (s *Swarm) Services(ctx context.Context, projectID, stack string) (ServiceList, error) {
	var (
		raw json.RawMessage
		obs Observed
		err error
	)
	cmd := protocol.CmdSwarmListServices
	if stack == "" {
		raw, obs, err = s.query(ctx, projectID, cmd, protocol.Empty{})
	} else {
		cmd = protocol.CmdSwarmListStackServices
		raw, obs, err = s.query(ctx, projectID, cmd, protocol.StackRequest{Stack: stack})
	}
	if err != nil {
		return ServiceList{}, err
	}
	l, err := decode[protocol.ServiceList](raw, cmd)
	if err != nil {
		return ServiceList{}, err
	}
	out := ServiceList{Observed: obs, Truncated: l.Truncated, Items: make([]Service, len(l.Items))}
	for i, svc := range l.Items {
		out.Items[i] = serviceOf(svc)
	}
	return out, nil
}

func serviceOf(s protocol.Service) Service {
	out := Service{
		ID: s.ID, Name: s.Name, Stack: s.Stack, Image: s.Image, ImageDigest: s.ImageDigest, Mode: s.Mode,
		Running: s.Replicas.Running,
		Desired: s.Replicas.Desired, Completed: s.Replicas.Completed, CreatedAt: s.CreatedAt, UpdatedAt: s.UpdatedAt,
		Networks: s.Networks,
	}
	if s.Ports != nil {
		out.Ports = make([]Port, len(s.Ports))
		for i, p := range s.Ports {
			out.Ports[i] = Port{Protocol: p.Protocol, TargetPort: p.TargetPort, PublishedPort: p.PublishedPort,
				PublishMode: p.PublishMode}
		}
	}
	if u := s.Update; u != nil {
		out.Update = &UpdateStatus{State: u.State, Message: u.Message, StartedAt: u.StartedAt, CompletedAt: u.CompletedAt}
	}
	return out
}

// Service answers the service with the ID, in detail.
func (s *Swarm) Service(ctx context.Context, projectID, serviceID string) (ServiceDetail, error) {
	if !ValidServiceID(serviceID) {
		return ServiceDetail{}, ErrServiceNotFound
	}
	raw, obs, err := s.query(ctx, projectID, protocol.CmdSwarmGetService, protocol.ServiceRequest{ServiceID: serviceID})
	if err != nil {
		return ServiceDetail{}, err
	}
	d, err := decode[protocol.ServiceDetail](raw, protocol.CmdSwarmGetService)
	if err != nil {
		return ServiceDetail{}, err
	}
	out := ServiceDetail{
		Observed: obs, Service: serviceOf(d.Service), EnvNames: d.EnvNames, Command: d.Command, Args: d.Args,
		Labels: d.Labels, Constraints: d.Constraints, Version: d.Version,
		PreviousImage: d.PreviousImage, PreviousImageDigest: d.PreviousImageDigest,
	}
	for _, m := range d.Mounts {
		out.Mounts = append(out.Mounts, Mount{Type: m.Type, Source: m.Source, Target: m.Target, ReadOnly: m.ReadOnly})
	}
	for _, c := range d.Configs {
		out.Configs = append(out.Configs, FileRef{Name: c.Name, Target: c.Target})
	}
	for _, sec := range d.Secrets {
		out.Secrets = append(out.Secrets, FileRef{Name: sec.Name, Target: sec.Target})
	}
	if l := d.Resources.Limits; l != nil {
		out.Limits = &Resources{NanoCPUs: l.NanoCPUs, MemoryBytes: l.MemoryBytes}
	}
	if r := d.Resources.Reservations; r != nil {
		out.Reservations = &Resources{NanoCPUs: r.NanoCPUs, MemoryBytes: r.MemoryBytes}
	}
	if rp := d.RestartPolicy; rp != nil {
		out.RestartPolicy = &RestartPolicy{Condition: rp.Condition, Delay: rp.Delay, Window: rp.Window, MaxAttempts: rp.MaxAttempts}
	}
	if uc := d.UpdateConfig; uc != nil {
		out.UpdateConfig = &UpdateConfig{Parallelism: uc.Parallelism, Delay: uc.Delay, FailureAction: uc.FailureAction,
			Monitor: uc.Monitor, Order: uc.Order, MaxFailureRatio: uc.MaxFailureRatio}
	}
	return out, nil
}

// Tasks lists the service's tasks.
func (s *Swarm) Tasks(ctx context.Context, projectID, serviceID string, history bool) (TaskList, error) {
	if !ValidServiceID(serviceID) {
		return TaskList{}, ErrServiceNotFound
	}
	raw, obs, err := s.query(ctx, projectID, protocol.CmdSwarmListServiceTasks,
		protocol.ServiceTasksRequest{ServiceID: serviceID, IncludeHistory: history})
	if err != nil {
		return TaskList{}, err
	}
	l, err := decode[protocol.TaskList](raw, protocol.CmdSwarmListServiceTasks)
	if err != nil {
		return TaskList{}, err
	}
	out := TaskList{Observed: obs, Truncated: l.Truncated, Items: make([]Task, len(l.Items))}
	for i, t := range l.Items {
		out.Items[i] = Task{
			ID: t.ID, Slot: t.Slot, NodeID: t.NodeID, NodeHostname: t.NodeHostname, ContainerID: t.ContainerID,
			DesiredState: t.DesiredState, State: t.State, Message: t.Message, Error: t.Error, ExitCode: t.ExitCode,
			CreatedAt: t.CreatedAt, UpdatedAt: t.UpdatedAt, ImageDigest: t.ImageDigest,
		}
	}
	return out, nil
}
