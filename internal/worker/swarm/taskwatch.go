package swarm

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/moby/moby/api/types/swarm"
	"github.com/moby/moby/client"

	"github.com/analitika-tech/mylab/protocol"
)

// The deploy's rule of failing tasks (DEP-10).
const (
	// MaxFailedTasks is how many of a slot's tasks may fail since the
	// deploy began, with none running for stableAfter in between, before
	// the deploy fails: a slot is a replicated service's replica, or a
	// global service's node.
	MaxFailedTasks = 3
	// stableAfter is how long a task runs before its slot's failures are
	// forgotten: Docker's default monitor of an update. A task that has a
	// health check runs once it's healthy.
	stableAfter = 5 * time.Second
	// rejectionGrace is how long a slot's rejected tasks don't count, from
	// its first rejection (#188): Swarm rejects a task that a node can't
	// start yet, such as while it still releases a removed stack's network
	// ("Pool overlaps"), and retries it. A failed task counts at once.
	rejectionGrace = 30 * time.Second
)

// taskWatch follows the tasks of the stack that a deploy creates (DEP-10):
// it says a line when one starts, runs, fails, with Docker's error, or
// waits with one, and fails the deploy, rollout_failed, once a slot has had
// MaxFailedTasks failed tasks since the deploy began, with none running
// stably in between. A rejected task counts only once the slot's
// rejections have lasted rejectionGrace (#188).
type taskWatch struct {
	d     *Driver
	stack string
	// before are the tasks that existed when the deploy began, which it
	// leaves out, by ID, whatever the clocks of the worker and Swarm's
	// leader say.
	before map[string]bool
	// only, when set, is the one service whose tasks it follows, as a
	// restart's (DEP-12), and what names the operation, a deploy unless
	// it says otherwise.
	only, what string

	mu sync.Mutex
	// say says a line, through the deploy's output.
	say func(string) error
	// state is each task's state last said, and seen when the watch first
	// saw it running, by ID.
	state map[string]string
	seen  map[string]time.Time
	// failed counts each slot's failed tasks since it last ran stably,
	// and counted are the tasks counted, by ID.
	failed  map[string]int
	counted map[string]bool
	// rejected is when the watch first saw each slot's rejected task,
	// since its slot last ran stably.
	rejected map[string]time.Time
	// services and hostnames name the services and the nodes, by ID.
	services, hostnames map[string]string
}

// stackFilter selects the stack's objects by its namespace's label, as
// docker stack ps does its tasks, whose services have it.
func stackFilter(stack string) client.Filters {
	return client.Filters{}.Add("label", labelNamespace+"="+stack)
}

// newTaskWatch begins to follow the stack's tasks: those that the deploy
// creates from now on.
func (d *Driver) newTaskWatch(ctx context.Context, stack string, say func(string) error) (*taskWatch, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	tasks, err := d.docker.TaskList(ctx, client.TaskListOptions{Filters: stackFilter(stack)})
	if err != nil {
		return nil, err
	}
	w := &taskWatch{d: d, stack: stack, before: map[string]bool{}, say: say, state: map[string]string{},
		seen: map[string]time.Time{}, failed: map[string]int{}, counted: map[string]bool{}, rejected: map[string]time.Time{},
		services: map[string]string{}, hostnames: map[string]string{}}
	for _, t := range tasks.Items {
		w.before[t.ID] = true
	}
	return w, nil
}

// setSay sets how the watch says its lines.
func (w *taskWatch) setSay(say func(string) error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.say = say
}

// run checks the tasks every poll, until ctx is done or a slot's tasks
// keep failing, which it returns. It ignores the reads that fail: the
// deploy's own reads say why.
func (w *taskWatch) run(ctx context.Context) error {
	for {
		if err := w.check(ctx); err != nil {
			if pe, ok := errors.AsType[*protocol.Error](err); ok && pe.Code == protocol.CodeRolloutFailed {
				return err
			}
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(w.d.poll()):
		}
	}
}

// check reads the stack's tasks once, says what changed, and returns
// rollout_failed for a slot whose tasks keep failing.
func (w *taskWatch) check(ctx context.Context) error {
	rctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	res, err := w.d.docker.TaskList(rctx, client.TaskListOptions{Filters: stackFilter(w.stack)})
	if err != nil {
		return err
	}
	var tasks []swarm.Task
	for _, t := range res.Items {
		if !w.before[t.ID] && (w.only == "" || t.ServiceID == w.only) {
			tasks = append(tasks, t)
		}
	}
	slices.SortFunc(tasks, func(a, b swarm.Task) int { return a.CreatedAt.Compare(b.CreatedAt) })
	w.names(rctx, tasks)
	w.mu.Lock()
	defer w.mu.Unlock()
	now := time.Now()
	for _, t := range tasks {
		key, name := w.slot(t)
		state := t.Status.State
		if err := w.changed(t, name); err != nil {
			return err
		}
		switch state {
		case swarm.TaskStateRunning:
			if _, ok := w.seen[t.ID]; !ok {
				w.seen[t.ID] = now
			}
			if now.Sub(w.seen[t.ID]) >= cmp.Or(w.d.opts.TaskStableAfter, stableAfter) {
				w.failed[key] = 0
				delete(w.rejected, key)
				// The slot's rejections before it, which hadn't lasted, never
				// count.
				for _, o := range tasks {
					if k, _ := w.slot(o); k == key && o.Status.State == swarm.TaskStateRejected {
						w.counted[o.ID] = true
					}
				}
			}
		case swarm.TaskStateFailed, swarm.TaskStateRejected:
			if w.counted[t.ID] {
				continue
			}
			if state == swarm.TaskStateRejected {
				first, ok := w.rejected[key]
				if !ok {
					first = now
					w.rejected[key] = now
				}
				if now.Sub(first) < cmp.Or(w.d.opts.TaskRejectionGrace, rejectionGrace) {
					// It counts once the rejections have lasted, at a
					// later check, unless a task runs meanwhile.
					continue
				}
			}
			w.counted[t.ID] = true
			w.failed[key]++
			if w.failed[key] >= MaxFailedTasks {
				return protocol.Errorf(protocol.CodeRolloutFailed,
					"the tasks of the service %s keep failing: %d of %s failed in a row since the %s began, the "+
						"last with: %s", w.services[t.ServiceID], w.failed[key], name, cmp.Or(w.what, "deploy"), taskError(t))
			}
		}
	}
	return nil
}

// changed says the task's state, when it changed and is worth a line: a
// task that starts, runs, completes, fails, or waits with Docker's error,
// such as no suitable node.
func (w *taskWatch) changed(t swarm.Task, name string) error {
	state := string(t.Status.State)
	if state == w.state[t.ID] {
		return nil
	}
	w.state[t.ID] = state
	line := ""
	switch t.Status.State {
	case swarm.TaskStateStarting, swarm.TaskStateRunning, swarm.TaskStateComplete:
		line = name + ": " + state
	case swarm.TaskStateFailed, swarm.TaskStateRejected:
		line = name + ": " + state + ": " + taskError(t)
	case swarm.TaskStatePending, swarm.TaskStateAssigned, swarm.TaskStatePreparing:
		if t.Status.Err == "" {
			// Its state changes again: a routine wait isn't said.
			w.state[t.ID] = ""
			return nil
		}
		line = name + ": " + state + ": " + t.Status.Err
	default:
		return nil
	}
	if w.say == nil {
		return nil
	}
	return w.say(line)
}

// taskError is a task's error, as Docker gives it, or its message.
func taskError(t swarm.Task) string {
	if t.Status.Err != "" {
		return t.Status.Err
	}
	if t.Status.Message != "" {
		return t.Status.Message
	}
	return "no error given"
}

// slot returns the task's slot's key and its name in a line: a replicated
// service's replica, as web.1, or a global service's node, as web@vm-2.
func (w *taskWatch) slot(t swarm.Task) (key, name string) {
	svc := w.services[t.ServiceID]
	if t.Slot > 0 {
		n := strconv.Itoa(t.Slot)
		return t.ServiceID + "." + n, svc + "." + n
	}
	node := w.hostnames[t.NodeID]
	if node == "" {
		node = t.NodeID
	}
	return t.ServiceID + "@" + t.NodeID, svc + "@" + node
}

// names reads the names of the tasks' services and nodes that it doesn't
// know yet, as it can: an ID stands in for a name that it can't read.
func (w *taskWatch) names(ctx context.Context, tasks []swarm.Task) {
	w.mu.Lock()
	var services, nodes bool
	for _, t := range tasks {
		services = services || w.services[t.ServiceID] == ""
		nodes = nodes || t.Slot == 0 && t.NodeID != "" && w.hostnames[t.NodeID] == ""
	}
	w.mu.Unlock()
	var svcs []swarm.Service
	if services {
		if res, err := w.d.docker.ServiceList(ctx, client.ServiceListOptions{Filters: stackFilter(w.stack)}); err == nil {
			svcs = res.Items
		}
	}
	var hosts []swarm.Node
	if nodes {
		if res, err := w.d.docker.NodeList(ctx, client.NodeListOptions{}); err == nil {
			hosts = res.Items
		}
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, s := range svcs {
		w.services[s.ID] = s.Spec.Name
	}
	for _, n := range hosts {
		w.hostnames[n.ID] = n.Description.Hostname
	}
	for _, t := range tasks {
		if w.services[t.ServiceID] == "" {
			w.services[t.ServiceID] = t.ServiceID
		}
	}
}
