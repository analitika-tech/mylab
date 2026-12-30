package swarm

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"

	"github.com/analitika-tech/mylab/internal/worker/driver"
	"github.com/analitika-tech/mylab/internal/worker/vitals"
	"github.com/analitika-tech/mylab/protocol"
	"github.com/analitika-tech/mylab/protocol/mux"
)

// The labels of docker compose, which the list groups the containers by.
const (
	labelComposeProject = "com.docker.compose.project"
	labelComposeService = "com.docker.compose.service"
)

// inspectors is how many of a list's containers are inspected at once.
const inspectors = 8

// containerCommands are the docker.* commands: a server's containers
// without an orchestrator, in a bare-metal project alone
// (protocol.ServesProject). None creates, starts, stops, changes or removes
// a container.
func (d *Driver) containerCommands() []driver.Command {
	return []driver.Command{
		{Name: protocol.CmdDockerListContainers, Register: func(m *mux.Mux) {
			mux.Handle(m, protocol.ListContainers, d.listContainers)
		}},
		{Name: protocol.CmdDockerContainerLogs, Register: func(m *mux.Mux) {
			mux.HandleStream(m, protocol.ContainerLogs, d.containerLogs)
		}},
		{Name: protocol.CmdDockerRestartContainer, Register: func(m *mux.Mux) {
			mux.Handle(m, protocol.RestartContainer, d.restartContainer)
		}},
		{Name: protocol.CmdDockerContainerSession, Register: func(m *mux.Mux) {
			mux.HandleStream(m, protocol.DockerSession, d.dockerSession)
		}},
	}
}

// containerError is dockerError, which tells an engine that refuses the
// worker's user, docker_access_denied, from one that doesn't answer.
func (d *Driver) containerError(err error) error {
	if client.IsErrConnectionFailed(err) && d.accessDenied() {
		return protocol.Errorf(protocol.CodeDockerAccessDenied,
			"the Docker engine's socket refuses the worker's user, which isn't in the group docker")
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return protocol.Errorf(protocol.CodeDockerUnavailable, "the Docker engine doesn't answer within %s", timeout)
	}
	return dockerError(err)
}

// noContainer is the error of a container that the engine doesn't have.
func noContainer(id string) error {
	return protocol.Errorf(protocol.CodeNotFound, "no container has the ID %s", id)
}

// checkContainerID checks that the ID is a full one, so that a name, or a
// prefix, never selects a container.
func checkContainerID(id string) error {
	if !containerID.MatchString(id) {
		return protocol.Errorf(protocol.CodeBadRequest, "the container ID %q isn't a full ID, 64 hex digits", id)
	}
	return nil
}

// inspectContainer inspects the container with the full ID.
func (d *Driver) inspectContainer(ctx context.Context, id string) (container.InspectResponse, error) {
	if err := checkContainerID(id); err != nil {
		return container.InspectResponse{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	res, err := d.docker.ContainerInspect(ctx, id, client.ContainerInspectOptions{})
	switch {
	case cerrdefs.IsNotFound(err) || err == nil && res.Container.ID != id:
		return container.InspectResponse{}, noContainer(id)
	case err != nil:
		return container.InspectResponse{}, d.containerError(err)
	}
	return res.Container, nil
}

// listContainers serves docker.list_containers: every container of the
// engine, stopped ones included, from its list, and, for the restart count
// and the times, which the list hasn't, each one's inspect. One that's
// removed meanwhile is left out, and one whose inspect fails has neither.
func (d *Driver) listContainers(ctx context.Context, _ protocol.Empty) (protocol.ContainerList, error) {
	start := time.Now()
	items, err := d.containers(ctx, func(container.Summary) bool { return true })
	if err != nil {
		return protocol.ContainerList{}, err
	}
	slices.SortFunc(items, func(a, b protocol.Container) int {
		return cmp.Or(cmp.Compare(a.ComposeProject, b.ComposeProject), cmp.Compare(a.ComposeService, b.ComposeService),
			cmp.Compare(a.Name, b.Name), cmp.Compare(a.ID, b.ID))
	})
	var out protocol.ContainerList
	out.Items, out.Truncated = fit(items, d.opts.MaxMessageBytes)
	d.opts.Log.Debug("listed the containers", "containers", len(items), "duration", time.Since(start).String())
	return out, nil
}

// containers returns the engine's containers that want wants, each with its
// inspect's fields.
func (d *Driver) containers(ctx context.Context, want func(container.Summary) bool) ([]protocol.Container, error) {
	lctx, cancel := context.WithTimeout(ctx, timeout)
	res, err := d.docker.ContainerList(lctx, client.ContainerListOptions{All: true})
	cancel()
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, d.containerError(err)
	}
	found := slices.DeleteFunc(res.Items, func(s container.Summary) bool { return !want(s) })
	items := make([]protocol.Container, len(found))
	gone := make([]bool, len(found))
	next := make(chan int)
	var wg sync.WaitGroup
	for range min(inspectors, len(found)) {
		wg.Go(func() {
			for i := range next {
				items[i] = summaryOf(found[i])
				ictx, cancel := context.WithTimeout(ctx, timeout)
				in, err := d.docker.ContainerInspect(ictx, found[i].ID, client.ContainerInspectOptions{})
				cancel()
				switch {
				case cerrdefs.IsNotFound(err):
					gone[i] = true
				case err == nil && in.Container.ID == found[i].ID:
					addInspect(&items[i], in.Container)
				}
			}
		})
	}
	for i := range found {
		next <- i
	}
	close(next)
	wg.Wait()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	out := make([]protocol.Container, 0, len(items))
	for i, c := range items {
		if !gone[i] {
			out = append(out, c)
		}
	}
	return out, nil
}

// summaryOf returns the container as the engine's list has it.
func summaryOf(s container.Summary) protocol.Container {
	c := protocol.Container{ID: s.ID, Image: containerText(s.Image), State: string(s.State), Ports: portsOf(s.Ports),
		CreatedAt:      time.Unix(s.Created, 0).UTC(),
		ComposeProject: containerText(s.Labels[labelComposeProject]),
		ComposeService: containerText(s.Labels[labelComposeService])}
	// A container has its own name, and one per legacy link to it, such as
	// /other/alias.
	for _, n := range s.Names {
		n = strings.TrimPrefix(n, "/")
		if c.Name == "" || !strings.Contains(n, "/") {
			c.Name = containerText(n)
		}
	}
	return c
}

// addInspect adds what only the container's inspect says: never its
// environment, its command or its mounts, which may hold secrets.
func addInspect(c *protocol.Container, in container.InspectResponse) {
	c.RestartCount = new(in.RestartCount)
	if in.Config != nil && in.Config.Image != "" {
		c.Image = containerText(in.Config.Image)
	}
	st := in.State
	if st == nil {
		return
	}
	c.State = cmp.Or(string(st.Status), c.State)
	if st.Health != nil && st.Health.Status != container.NoHealthcheck {
		c.Health = string(st.Health.Status)
	}
	c.StartedAt, c.FinishedAt = dockerTime(st.StartedAt), dockerTime(st.FinishedAt)
	if !st.Running && c.StartedAt != nil {
		c.ExitCode = new(st.ExitCode)
	}
}

// containerOf returns the container as its inspect has it.
func containerOf(in container.InspectResponse) protocol.Container {
	var ports []container.PortSummary
	if in.NetworkSettings != nil {
		for port, bindings := range in.NetworkSettings.Ports {
			p := container.PortSummary{PrivatePort: port.Num(), Type: string(port.Proto())}
			if len(bindings) == 0 {
				ports = append(ports, p)
			}
			for _, b := range bindings {
				host, err := strconv.ParseUint(b.HostPort, 10, 16)
				if err != nil {
					continue
				}
				p.IP, p.PublicPort = b.HostIP, uint16(host)
				ports = append(ports, p)
			}
		}
	}
	c := protocol.Container{ID: in.ID, Name: containerText(strings.TrimPrefix(in.Name, "/")), Ports: portsOf(ports)}
	if t := dockerTime(in.Created); t != nil {
		c.CreatedAt = *t
	}
	if in.Config != nil {
		c.ComposeProject = containerText(in.Config.Labels[labelComposeProject])
		c.ComposeService = containerText(in.Config.Labels[labelComposeService])
	}
	addInspect(&c, in)
	return c
}

// portsOf returns the container's ports, the published ones first, each by
// its number, once per address: at most protocol.MaxContainerPorts.
func portsOf(ports []container.PortSummary) []protocol.ContainerPort {
	out := make([]protocol.ContainerPort, 0, len(ports))
	for _, p := range ports {
		port := protocol.ContainerPort{HostPort: int(p.PublicPort), ContainerPort: int(p.PrivatePort),
			Protocol: containerText(p.Type)}
		if p.IP.IsValid() {
			port.HostIP = p.IP.String()
		}
		out = append(out, port)
	}
	slices.SortFunc(out, func(a, b protocol.ContainerPort) int {
		return cmp.Or(cmp.Compare(boolInt(a.HostPort == 0), boolInt(b.HostPort == 0)), cmp.Compare(a.ContainerPort, b.ContainerPort),
			cmp.Compare(a.Protocol, b.Protocol), cmp.Compare(a.HostPort, b.HostPort), cmp.Compare(a.HostIP, b.HostIP))
	})
	out = slices.Compact(out)
	return out[:min(len(out), protocol.MaxContainerPorts)]
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// containerText cuts a text that a container's author chose to
// protocol.MaxContainerText bytes of valid UTF-8.
func containerText(s string) string {
	if len(s) > protocol.MaxContainerText {
		s = s[:protocol.MaxContainerText]
	}
	return strings.ToValidUTF8(s, "")
}

// dockerTime parses a time of an inspect, or returns nil for Docker's zero
// time, as a container's that never started.
func dockerTime(s string) *time.Time {
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil || t.Year() <= 1 {
		return nil
	}
	return utc(t)
}

// containerLogs serves docker.container_logs: the lines that the engine
// keeps of the container, running or not, as swarm.task_logs reads a
// task's.
func (d *Driver) containerLogs(ctx context.Context, req protocol.ContainerLogsRequest,
	items mux.Items[protocol.LogBatch]) (protocol.LogsEnd, error) {
	q := containerRead{id: req.ContainerID, tail: req.Tail, since: req.Since, until: req.Until, follow: req.Follow,
		streams: req.Streams}
	if err := q.check(); err != nil {
		return protocol.LogsEnd{}, err
	}
	c, err := d.inspectContainer(ctx, req.ContainerID)
	if err != nil {
		return protocol.LogsEnd{}, err
	}
	q.tty = c.Config != nil && c.Config.Tty
	return d.readContainer(ctx, q, items)
}

// restartContainer serves docker.restart_container, as docker restart does:
// the engine stops the container, waiting as long as the container's own
// stop timeout says, and starts it. A container that doesn't run is
// conflict, since docker restart would start it, which myLab doesn't do.
func (d *Driver) restartContainer(ctx context.Context, req protocol.ContainerRequest) (protocol.Container, error) {
	before, err := d.inspectContainer(ctx, req.ContainerID)
	if err != nil {
		return protocol.Container{}, err
	}
	if st := before.State; st == nil || st.Status != container.StateRunning && st.Status != container.StateRestarting {
		state := "unknown"
		if st != nil {
			state = string(st.Status)
		}
		return protocol.Container{}, protocol.Errorf(protocol.CodeConflict, "the container %s isn't running: it's %s",
			req.ContainerID, state)
	}
	log := d.opts.Log.With("container_id", req.ContainerID)
	start := time.Now()
	log.Info("restarting a container")
	if _, err := d.docker.ContainerRestart(ctx, req.ContainerID, client.ContainerRestartOptions{}); err != nil {
		log.Warn("a container's restart failed", "error", err.Error(), "duration", time.Since(start).String())
		switch {
		case ctx.Err() != nil:
			return protocol.Container{}, ctx.Err()
		case cerrdefs.IsNotFound(err):
			return protocol.Container{}, noContainer(req.ContainerID)
		}
		return protocol.Container{}, d.containerError(err)
	}
	log.Info("restarted a container", "duration", time.Since(start).String())
	after, err := d.inspectContainer(ctx, req.ContainerID)
	if err != nil {
		// It restarted, whatever became of it since.
		return containerOf(before), nil //nolint:nilerr // the restart is what was asked for.
	}
	return containerOf(after), nil
}

// dockerSession serves docker.container_session: a session in any running
// container of the engine, by its full ID, as swarm.container_session runs
// one in a task's.
func (d *Driver) dockerSession(ctx context.Context, req protocol.SessionRequest,
	items mux.Items[protocol.SessionOutput]) (protocol.SessionEnd, error) {
	if req.TaskID != "" {
		return protocol.SessionEnd{}, protocol.Errorf(protocol.CodeBadRequest, "a container's session has no task")
	}
	if err := checkContainerID(req.ContainerID); err != nil {
		return protocol.SessionEnd{}, err
	}
	if err := protocol.CheckSessionCommand(req.Command, req.TTY, req.Size); err != nil {
		return protocol.SessionEnd{}, err
	}
	return d.runSession(ctx, req, items)
}

// Restarts returns how often Docker restarted each running container, for
// the vitals, which find those that keep restarting.
func (d *Driver) Restarts(ctx context.Context) ([]vitals.ContainerRestarts, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	items, err := d.containers(ctx, func(s container.Summary) bool {
		return s.State == container.StateRunning || s.State == container.StateRestarting
	})
	if err != nil && d.accessDenied() {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	out := make([]vitals.ContainerRestarts, 0, len(items))
	for _, c := range items {
		if c.RestartCount != nil {
			c.Name = strings.ToValidUTF8(c.Name[:min(len(c.Name), protocol.MaxStoragePathBytes)], "")
			out = append(out, vitals.ContainerRestarts{ID: c.ID, Name: c.Name, Count: *c.RestartCount})
		}
	}
	return out, nil
}
