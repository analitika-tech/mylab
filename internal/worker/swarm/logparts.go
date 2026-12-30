package swarm

import (
	"context"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/api/types/swarm"
	"github.com/moby/moby/client"

	"github.com/analitika-tech/mylab/internal/worker/logbatch"
	"github.com/analitika-tech/mylab/protocol"
	"github.com/analitika-tech/mylab/protocol/mux"
)

// logProbeTimeout is how long a probe of a node's logs waits (LOG-03).
const logProbeTimeout = 5 * time.Second

// dockerLogError starts the message that Docker's engine writes into a
// log stream, as a system error frame, or a TTY service's raw text, when
// it couldn't get some of the logs, such as "Error grabbing logs: warning:
// incomplete log stream. some logs could not be retrieved for the
// following reasons: node … is not available".
const dockerLogError = "Error grabbing logs: "

// unavailableNode finds the nodes that Swarm's log broker names in such a
// message: those whose agents have no subscription to it, and those that
// disconnected during the stream.
var unavailableNode = regexp.MustCompile(`node ([a-z0-9]{25}) (?:is not available|disconnected unexpectedly)`)

// partTimeout is how long a stream that doesn't follow waits for Docker's
// next message.
func (d *Driver) partTimeout() time.Duration {
	if d.opts.LogPartTimeout > 0 {
		return d.opts.LogPartTimeout
	}
	return protocol.LogPartTimeout
}

// probeTimeout is how long a probe of a node waits.
func (d *Driver) probeTimeout() time.Duration {
	if d.opts.LogProbeTimeout > 0 {
		return d.opts.LogProbeTimeout
	}
	return logProbeTimeout
}

// idleReader reads r, and calls stalled when a read waits longer than
// after: only the time spent waiting for the engine counts, not the time
// that the stream waits for the master's credits between reads.
type idleReader struct {
	r       io.Reader
	after   time.Duration
	stalled func()
}

func (r *idleReader) Read(p []byte) (int, error) {
	t := time.AfterFunc(r.after, r.stalled)
	defer t.Stop()
	return r.r.Read(p)
}

// logParts names the parts of a service's logs that a stream doesn't have
// (LOG-03): the nodes that Docker says it can't reach, and those whose
// parts don't come. It warns about each node once, with the service's
// tasks on it that the stream covers, which the master may read from the
// node's own worker instead.
type logParts struct {
	d       *Driver
	service string
	follow  bool
	warn    func(protocol.LogWarning) error

	mu     sync.Mutex
	warned map[string]bool
	// tasks are the tasks that the stream covers, by node, and hostnames
	// the nodes', once read.
	tasks     map[string][]swarm.Task
	hostnames map[string]string
	read      bool
}

func newLogParts(d *Driver, service string, follow bool, warn func(protocol.LogWarning) error) *logParts {
	return &logParts{d: d, service: service, follow: follow, warn: warn, warned: map[string]bool{}}
}

// covered reports whether Docker's service logs cover the task: as Swarm's
// log broker selects them, one that was assigned a node and, unless the
// stream follows, has run.
func covered(t swarm.Task, follow bool) bool {
	if t.NodeID == "" {
		return false
	}
	if follow {
		return true
	}
	switch t.Status.State {
	case swarm.TaskStateNew, swarm.TaskStateAllocated, swarm.TaskStatePending, swarm.TaskStateAssigned,
		swarm.TaskStateAccepted, swarm.TaskStatePreparing, swarm.TaskStateReady, swarm.TaskStateStarting:
		return false
	}
	return true
}

// load reads the service's tasks that the stream covers, by node, and the
// nodes' hostnames, once.
func (lp *logParts) load(ctx context.Context) error {
	lp.mu.Lock()
	defer lp.mu.Unlock()
	if lp.read {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	tasks, err := lp.d.docker.TaskList(ctx, client.TaskListOptions{Filters: client.Filters{}.Add("service", lp.service)})
	if err != nil {
		return err
	}
	lp.tasks, lp.hostnames = map[string][]swarm.Task{}, map[string]string{}
	for _, t := range tasks.Items {
		if t.ServiceID == lp.service && covered(t, lp.follow) {
			lp.tasks[t.NodeID] = append(lp.tasks[t.NodeID], t)
		}
	}
	if nodes, err := lp.d.docker.NodeList(ctx, client.NodeListOptions{}); err == nil {
		for _, n := range nodes.Items {
			lp.hostnames[n.ID] = n.Description.Hostname
		}
	}
	lp.read = true
	return nil
}

// nodes returns the nodes of the covered tasks, sorted.
func (lp *logParts) nodes() []string {
	lp.mu.Lock()
	defer lp.mu.Unlock()
	out := make([]string, 0, len(lp.tasks))
	for n := range lp.tasks {
		out = append(out, n)
	}
	slices.Sort(out)
	return out
}

// node names a node in a message: its hostname and its ID.
func (lp *logParts) node(id string) string {
	lp.mu.Lock()
	defer lp.mu.Unlock()
	if h := lp.hostnames[id]; h != "" {
		return h + " (" + id + ")"
	}
	return id
}

// nodeWarning warns about the node, unless it did already: with its covered
// tasks, which it reads first.
func (lp *logParts) nodeWarning(ctx context.Context, nodeID, reason, message string) error {
	_ = lp.load(ctx)
	lp.mu.Lock()
	if lp.warned[nodeID] {
		lp.mu.Unlock()
		return nil
	}
	lp.warned[nodeID] = true
	w := protocol.LogWarning{NodeID: nodeID, NodeHostname: lp.hostnames[nodeID], Tasks: []protocol.LogTask{},
		Reason: reason, Message: message}
	for _, t := range lp.tasks[nodeID] {
		lt := protocol.LogTask{ID: t.ID}
		if cs := t.Status.ContainerStatus; cs != nil {
			lt.ContainerID = cs.ContainerID
		}
		w.Tasks = append(w.Tasks, lt)
	}
	lp.mu.Unlock()
	return lp.warn(w)
}

// dockerWarning turns Docker's message about the logs that it couldn't
// get into warnings: one per node that it names, and the message itself
// when it names none.
func (lp *logParts) dockerWarning(ctx context.Context, msg string) error {
	msg = strings.TrimSpace(strings.TrimPrefix(msg, dockerLogError))
	found := unavailableNode.FindAllStringSubmatch(msg, -1)
	if len(found) == 0 {
		return lp.warn(protocol.LogWarning{Tasks: []protocol.LogTask{}, Reason: protocol.LogDockerWarning,
			Message: "Docker: " + msg})
	}
	_ = lp.load(ctx)
	for _, m := range found {
		if err := lp.nodeWarning(ctx, m[1], protocol.LogNodeUnavailable,
			fmt.Sprintf("Docker can't get the logs of node %s: %s", lp.node(m[1]), m[0])); err != nil {
			return err
		}
	}
	return nil
}

// probe reads, for each node of the covered tasks, one task's logs with a
// tail of 0, at once, each for at most the probe's timeout, and warns about
// the nodes that Docker can't reach and those that don't answer: a node
// whose agent answers ends such a read at once. It returns how many nodes
// it warned about.
func (lp *logParts) probe(ctx context.Context) (int, error) {
	if err := lp.load(ctx); err != nil {
		return 0, err
	}
	type result struct {
		node, warning string
		timedOut      bool
	}
	nodes := lp.nodes()
	results := make(chan result, len(nodes))
	for _, n := range nodes {
		lp.mu.Lock()
		task := lp.tasks[n][0].ID
		lp.mu.Unlock()
		go func() {
			warning, timedOut := lp.d.probeTask(ctx, task)
			results <- result{node: n, warning: warning, timedOut: timedOut}
		}()
	}
	warned := 0
	for range nodes {
		r := <-results
		var err error
		switch {
		case ctx.Err() != nil:
			continue
		case r.timedOut:
			err = lp.nodeWarning(ctx, r.node, protocol.LogTimedOut, fmt.Sprintf(
				"Docker didn't send the logs of node %s: its agent didn't answer within %s", lp.node(r.node),
				lp.d.probeTimeout()))
		case r.warning != "":
			err = lp.nodeWarning(ctx, r.node, protocol.LogNodeUnavailable, fmt.Sprintf(
				"Docker can't get the logs of node %s: %s", lp.node(r.node), r.warning))
		default:
			continue
		}
		if err != nil {
			return warned, err
		}
		warned++
	}
	return warned, ctx.Err()
}

// probeTask reads the task's logs with a tail of 0, which ends at once
// when its node's agent answers: it returns Docker's warning when the
// engine wrote one, and whether it timed out.
func (d *Driver) probeTask(ctx context.Context, taskID string) (warning string, timedOut bool) {
	ctx, cancel := context.WithTimeout(ctx, d.probeTimeout())
	defer cancel()
	rc, err := d.docker.TaskLogs(ctx, taskID, client.TaskLogsOptions{ShowStdout: true, ShowStderr: true,
		Tail: "0", Timestamps: true, Details: true})
	if err != nil {
		return "", errors.Is(ctx.Err(), context.DeadlineExceeded)
	}
	defer func() { _ = rc.Close() }()
	b, _ := io.ReadAll(io.LimitReader(rc, 64<<10))
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return "", true
	}
	if i := strings.Index(string(b), dockerLogError); i >= 0 {
		msg, _, _ := strings.Cut(string(b[i+len(dockerLogError):]), "\n")
		if m := unavailableNode.FindString(msg); m != "" {
			return m, false
		}
	}
	return "", false
}

// stalled ends a stream that Docker stopped sending without ending it: it
// probes the nodes, and warns about those that don't answer, or, when
// every node answers, that the logs may be incomplete.
func (lp *logParts) stalled(ctx context.Context, after time.Duration) error {
	n, err := lp.probe(ctx)
	if err != nil || n > 0 {
		return err
	}
	lp.mu.Lock()
	again := lp.warned[""]
	lp.warned[""] = true
	lp.mu.Unlock()
	if again {
		return nil
	}
	return lp.warn(protocol.LogWarning{Tasks: []protocol.LogTask{}, Reason: protocol.LogTimedOut, Message: fmt.Sprintf(
		"Docker sent nothing for %s without ending the service's logs: they may be incomplete", after)})
}

// taskLogs serves swarm.task_logs (LOG-03): on the task's node, the logs of
// the task's container, read from this engine, not through Swarm's log
// broker, which the master asks for when a manager's engine couldn't serve
// this node's part of a service's logs. The container must be the task's,
// as a session's must. Its items and end are swarm.service_logs'.
func (d *Driver) taskLogs(ctx context.Context, req protocol.TaskLogsRequest,
	items mux.Items[protocol.LogBatch]) (protocol.LogsEnd, error) {
	if !serviceID.MatchString(req.TaskID) {
		return protocol.LogsEnd{}, protocol.Errorf(protocol.CodeBadRequest,
			"the task ID %q isn't 25 lower-case letters and digits", req.TaskID)
	}
	if !containerID.MatchString(req.ContainerID) {
		return protocol.LogsEnd{}, protocol.Errorf(protocol.CodeBadRequest,
			"the container ID %q isn't a full ID, 64 hex digits", req.ContainerID)
	}
	q := containerRead{id: req.ContainerID, task: req.TaskID, tail: req.Tail, since: req.Since, until: req.Until,
		follow: req.Follow, streams: req.Streams}
	if err := q.check(); err != nil {
		return protocol.LogsEnd{}, err
	}
	ictx, cancel := context.WithTimeout(ctx, timeout)
	info, err := d.docker.Info(ictx, client.InfoOptions{})
	if err != nil {
		cancel()
		return protocol.LogsEnd{}, protocol.Errorf(protocol.CodeDockerUnavailable, "the Docker engine doesn't answer: %v", err)
	}
	res, err := d.docker.ContainerInspect(ictx, req.ContainerID, client.ContainerInspectOptions{})
	cancel()
	c := res.Container
	if cerrdefs.IsNotFound(err) || err == nil && (c.ID != req.ContainerID || c.Config == nil ||
		c.Config.Labels[TaskLabel] != req.TaskID) {
		return protocol.LogsEnd{}, protocol.Errorf(protocol.CodeNotFound, "no container of the task %s has the ID %s",
			req.TaskID, req.ContainerID)
	}
	if err != nil {
		return protocol.LogsEnd{}, dockerError(err)
	}
	q.node, q.tty = info.Info.Swarm.NodeID, c.Config.Tty
	return d.readContainer(ctx, q, items)
}

// containerRead is a read of a container's logs, from the host's engine: a
// task's container's, whose lines name the task and the node, or any one's
// of a server without an orchestrator.
type containerRead struct {
	id, task, node string
	// tty is a container's with a TTY, whose stream is raw.
	tty          bool
	tail         *int
	since, until *time.Time
	follow       bool
	streams      []string
}

// check checks the read's options, before anything reaches Docker.
func (q containerRead) check() error {
	if _, _, err := logStreamsOf(q.streams); err != nil {
		return err
	}
	if q.tail != nil && *q.tail < 0 {
		return protocol.Errorf(protocol.CodeBadRequest, "the tail is negative")
	}
	return nil
}

// readContainer streams the lines of the container's logs, which the
// caller has inspected, to items: first an item without lines, which says
// that the checks passed, then the lines, batched.
func (d *Driver) readContainer(ctx context.Context, q containerRead, items mux.Items[protocol.LogBatch]) (protocol.LogsEnd, error) {
	stdout, stderr, err := logStreamsOf(q.streams)
	if err != nil {
		return protocol.LogsEnd{}, err
	}
	if n := d.logStreams.Add(1); n > MaxLogStreams {
		d.logStreams.Add(-1)
		return protocol.LogsEnd{}, protocol.Errorf(protocol.CodeBusy, "the worker streams %d logs already", MaxLogStreams)
	}
	defer d.logStreams.Add(-1)

	read := logReadOf(q.tail, q.until, q.follow, time.Now())
	opts := client.ContainerLogsOptions{ShowStdout: stdout, ShowStderr: stderr, Timestamps: true, Follow: read.follow,
		Tail: read.dockerTail}
	if q.since != nil {
		opts.Since = q.since.UTC().Format(time.RFC3339Nano)
	}
	rctx, rcancel := context.WithCancel(ctx)
	defer rcancel()
	// An engine answers with its headers at once: one that doesn't, as a
	// frozen one, ends the read too.
	answered := time.AfterFunc(d.partTimeout(), rcancel)
	rc, err := d.docker.ContainerLogs(rctx, q.id, opts)
	if !answered.Stop() && err != nil && ctx.Err() == nil {
		return protocol.LogsEnd{}, protocol.Errorf(protocol.CodeDeadlineExceeded,
			"the engine didn't answer the read of the container's logs within %s", d.partTimeout())
	}
	if err != nil {
		if ctx.Err() != nil {
			return protocol.LogsEnd{}, ctx.Err()
		}
		return protocol.LogsEnd{}, dockerError(err)
	}
	defer func() { _ = rc.Close() }()
	if err := items.Send(protocol.LogBatch{Lines: []protocol.LogLine{}}); err != nil {
		return protocol.LogsEnd{}, err
	}
	b := logbatch.New(items.Send)
	defer b.Stop()
	// A container's lines come in the order of their times: a later one
	// ends the stream.
	p := &logParser{carry: map[string][]byte{}, emit: b.Add, until: q.until, untilEnds: true, plain: true,
		task: q.task, node: q.node}
	var tail *lineTail
	if read.keep >= 0 {
		tail = newLineTail(read.keep, d.tailBytes())
		p.emit = tail.add
	}
	var r io.Reader = rc
	stalled := false
	var mu sync.Mutex
	if !read.follow {
		r = &idleReader{r: rc, after: d.partTimeout(), stalled: func() {
			mu.Lock()
			stalled = true
			mu.Unlock()
			rcancel()
		}}
	}
	if q.tty {
		err = p.readRaw(r)
	} else {
		err = p.readFrames(r)
	}
	if tail != nil && ctx.Err() == nil {
		err = flushTail(tail, b, err)
	}
	if ferr := b.Flush(); err == nil {
		err = ferr
	}
	if ctx.Err() != nil {
		return protocol.LogsEnd{}, ctx.Err()
	}
	mu.Lock()
	timedOut := stalled
	mu.Unlock()
	if timedOut {
		return protocol.LogsEnd{}, protocol.Errorf(protocol.CodeDeadlineExceeded,
			"the engine sent nothing of the container's logs for %s", d.partTimeout())
	}
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, errPastUntil) {
		return protocol.LogsEnd{}, protocol.Errorf(protocol.CodeDockerError, "the container's logs: %v", err)
	}
	return b.Totals(), nil
}
