// Package containersessions is the projects' container sessions (SES-02,
// DESIGN §6.9): interactive sessions in running containers of a project's
// services, over a WebSocket of the subprotocol mylab.session.v1, which the
// orchestrator opens on the worker of the container's node. A session is
// recorded, its opening and its end audited, but never its input or
// output. Opening one needs container_sessions.create, which is sensitive
// and root-equivalent; listing and ending everyone's,
// container_sessions.manage.
package containersessions

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/analitika-tech/mylab/internal/master/apperr"
	"github.com/analitika-tech/mylab/internal/master/audit"
	"github.com/analitika-tech/mylab/internal/master/lifecycle"
	"github.com/analitika-tech/mylab/internal/master/orchestrator"
	"github.com/analitika-tech/mylab/internal/master/projects"
	"github.com/analitika-tech/mylab/internal/master/rbac"
	"github.com/analitika-tech/mylab/internal/master/request"
	"github.com/analitika-tech/mylab/internal/master/store"
	"github.com/analitika-tech/mylab/internal/master/store/queries"
	"github.com/analitika-tech/mylab/internal/master/streams"
	"github.com/analitika-tech/mylab/protocol"
)

// The limits of the sessions.
const (
	// Subprotocol is the sessions' WebSocket subprotocol.
	Subprotocol = "mylab.session.v1"
	// MaxPerUser is how many active sessions a user may have, across
	// projects.
	MaxPerUser = 5
	// OpenTimeout is how long the master waits for a session's open.
	OpenTimeout = 10 * time.Second
	// TargetType is the audit events' target type.
	TargetType = "container_session"
	pruneEvery = 24 * time.Hour
	pruneBatch = 500
)

// The statuses of a session.
const (
	StatusActive = "active"
	StatusEnded  = "ended"
)

// The reasons that end a session.
const (
	ReasonExited             = "exited"
	ReasonClientClosed       = "client_closed"
	ReasonIdleTimeout        = "idle_timeout"
	ReasonMaxDuration        = "max_duration"
	ReasonTerminated         = "terminated"
	ReasonPermissionRevoked  = "permission_revoked"
	ReasonSessionEnded       = "session_ended"
	ReasonProjectDeleted     = "project_deleted"
	ReasonWorkerDisconnected = "worker_disconnected"
	ReasonMasterRestarted    = "master_restarted"
	ReasonError              = "error"
)

// Reasons are the reasons that end a session, for the API's docs.
var Reasons = []string{ReasonExited, ReasonClientClosed, ReasonIdleTimeout, ReasonMaxDuration, ReasonTerminated,
	ReasonPermissionRevoked, ReasonSessionEnded, ReasonProjectDeleted, ReasonWorkerDisconnected, ReasonMasterRestarted,
	ReasonError}

var (
	// ErrSessionLimitReached is a user's session beyond MaxPerUser.
	ErrSessionLimitReached = apperr.New(apperr.RateLimited, "session_limit_reached",
		fmt.Sprintf("you have %d active container sessions, the most at once: end one first", MaxPerUser)).
		WithDetails(apperr.Detail{Location: "limit", Message: strconv.Itoa(MaxPerUser)})
	// ErrSessionNotFound is a session that the project doesn't have, or
	// that the caller can't see.
	ErrSessionNotFound = apperr.New(apperr.NotFound, "container_session_not_found",
		"the project has no container session with the ID")
)

// sessionErrors maps the store's errors of a session.
var sessionErrors = store.ErrorMap{NotFound: ErrSessionNotFound}

// Session is a session's record: a Swarm task's, with its service, task,
// node and container, a Kubernetes pod's, with its namespace, pod and
// container (K8S-08), or a server's container's, in a bare-metal project,
// with its ID, and its name in Container, the others empty.
type Session struct {
	ID, ProjectID, UserID          string
	ServiceID, ServiceName         string
	TaskID, NodeID, ContainerID    string
	Namespace, Pod, Container      string
	WorkerID, ServerID, ServerName *string
	Program                        string
	TTY                            bool
	Status                         string
	StartedAt                      time.Time
	EndedAt                        *time.Time
	EndReason                      *string
	ExitCode                       *int
	BytesIn, BytesOut              int64
	EndedBy                        *string
}

// Publisher publishes the changes of sessions.
type Publisher interface {
	// Updated publishes the session, once the transaction that ctx is in
	// commits.
	Updated(ctx context.Context, s Session) error
}

// NodeWorkers resolves a node's worker, verified (MON-02).
type NodeWorkers interface {
	NodeWorker(ctx context.Context, projectID, nodeID string) (orchestrator.Target, error)
}

// KubeTerminals is the Kubernetes orchestrator's terminals, and the reads
// that check one before it opens (K8S-08).
type KubeTerminals interface {
	KubeNamespaces(ctx context.Context, projectID string) (protocol.KubeNamespaceList, orchestrator.Target, error)
	KubePod(ctx context.Context, projectID, namespace, name string) (protocol.KubePodDetail, orchestrator.Target, error)
	OpenKubeSession(ctx context.Context, projectID string, req protocol.KubeExecRequest) (orchestrator.Session,
		orchestrator.Target, error)
}

// DockerTerminals opens a session in a container of a bare-metal project's
// server, and lists them, which checks one before it opens, as
// orchestrator.Docker does.
type DockerTerminals interface {
	Containers(ctx context.Context, projectID, serverID string) (protocol.ContainerList, orchestrator.Target, error)
	OpenContainerSession(ctx context.Context, projectID, serverID string, req orchestrator.SessionRequest) (orchestrator.Session,
		orchestrator.Target, error)
}

// NamespaceNames returns a project's namespaces' IDs by their names
// (K8S-04).
type NamespaceNames interface {
	Names(ctx context.Context, projectID string) (map[string]string, error)
}

// Deps are what the sessions use.
type Deps struct {
	DB            *store.DB
	RBAC          *rbac.Service
	Projects      *projects.Service
	Orchestrators *orchestrator.Orchestrators
	NodeWorkers   NodeWorkers
	// Docker opens the sessions in a bare-metal project's servers'
	// containers.
	Docker DockerTerminals
	// Kubernetes and Namespaces serve a Kubernetes project's terminals.
	Kubernetes KubeTerminals
	Namespaces NamespaceNames
	Streams    *streams.Service
	Audit      *audit.Recorder
	Publisher  Publisher
	Log        *slog.Logger
}

// Config is the sessions' timing.
type Config struct {
	// IdleTimeout ends a session without input from its client for that
	// long, and MaxDuration one that lasted that long.
	IdleTimeout, MaxDuration time.Duration
	// Retention is how long an ended session's record is kept.
	Retention time.Duration
}

// Service is the sessions' service.
type Service struct {
	Deps
	cfg Config
	now func() time.Time

	mu sync.Mutex
	// perUser counts the users' sessions, reserved at the handshake, and
	// active; live are the active sessions, by ID.
	perUser map[string]int
	live    map[string]*liveSession
}

// liveSession is an active session, as the registry holds it.
type liveSession struct {
	projectID, userID string
	end               func(*endCause)
	done              chan struct{}
}

// New returns the sessions' service.
func New(d Deps, cfg Config) *Service {
	return &Service{Deps: d, cfg: cfg, now: time.Now, perUser: map[string]int{}, live: map[string]*liveSession{}}
}

// Authorize checks container_sessions.create in the project, as the
// handshake's first check: a denial is audited.
func (s *Service) Authorize(ctx context.Context, projectID string) error {
	return s.RBAC.CheckProject(ctx, rbac.ContainerSessionsCreate, projectID)
}

// Target is what a session opens in: a task, or a running task of a
// service, of a Swarm project; or a pod's container, of a Kubernetes
// project, the only one when Container is empty (K8S-08); or a container of
// a server, of a bare-metal project, by its full ID.
type Target struct {
	TaskID, ServiceID         string
	Namespace, Pod, Container string
	ServerID, ContainerID     string
}

// ErrNamespaceNotManaged is a terminal in a namespace that myLab doesn't
// manage, such as kube-system: reading it is fine, but a shell there is
// cluster-admin's power over the node (K8S-08).
var ErrNamespaceNotManaged = apperr.New(apperr.Forbidden, "namespace_not_managed",
	"a terminal opens only in a namespace that myLab manages for the project")

// podTarget is a Kubernetes session's pod's container.
type podTarget struct {
	namespace, pod, container string
}

// containerTarget is a session's server's container.
type containerTarget struct {
	serverID, id, name string
}

// Pending is a session whose handshake passed, which Serve serves once
// the connection is upgraded. Its user's session and its stream guard are
// taken until it ends, or Release.
type Pending struct {
	s         *Service
	projectID string
	userID    string
	task      orchestrator.TaskInfo
	// pod is a Kubernetes session's, whose worker is the one that opens
	// it, any with credentials.
	pod *podTarget
	// container is a server's container's, whose worker is its server's.
	container *containerTarget
	worker    orchestrator.Target
	orc       orchestrator.Orchestrator
	guard     *streams.Guard
	released  sync.Once
}

// Prepare makes the handshake's checks after the permission's, the
// Origin's and the subprotocol's: the user's session limit (429
// session_limit_reached), the stream guard (429 stream_limit_reached), and
// the target, which must be a running task, with the verified worker of its
// node: 404 task_not_found or service_not_found, 409 task_not_running or
// no_running_task, 503 cluster_unavailable or worker_unavailable, 504
// worker_timeout.
func (s *Service) Prepare(ctx context.Context, projectID string, t Target) (*Pending, error) {
	if err := s.Authorize(ctx, projectID); err != nil {
		return nil, err
	}
	p := &Pending{s: s, projectID: projectID, userID: request.FromContext(ctx).Principal.ID}
	if err := s.reserve(p.userID); err != nil {
		return nil, err
	}
	g, err := s.Streams.Open(ctx, projectID, rbac.ContainerSessionsCreate)
	if err != nil {
		s.unreserve(p.userID)
		return nil, err
	}
	p.guard = g
	if err := p.resolve(ctx, t); err != nil {
		p.Release()
		return nil, err
	}
	return p, nil
}

// resolve resolves the target's task, and its node's worker, or its pod's
// container.
func (p *Pending) resolve(ctx context.Context, t Target) error {
	s := p.s
	ct, err := s.Projects.ClusterType(ctx, p.projectID)
	if err != nil {
		return err
	}
	if t.ServerID != "" {
		if ct != projects.BareMetal || s.Docker == nil {
			return orchestrator.ErrNotBareMetal
		}
		return p.resolveContainer(ctx, t)
	}
	if t.Pod != "" {
		if ct != projects.Kubernetes {
			return orchestrator.ErrNotKubernetes
		}
		return p.resolvePod(ctx, t)
	}
	if p.orc, err = s.Orchestrators.For(ct); err != nil {
		return err
	}
	taskID := t.TaskID
	if t.ServiceID != "" {
		if !orchestrator.ValidServiceID(t.ServiceID) {
			return orchestrator.ErrServiceNotFound
		}
		l, err := p.orc.Tasks(ctx, p.projectID, t.ServiceID, false)
		if err != nil {
			return err
		}
		pick, ok := runningTask(l.Items)
		if !ok {
			return orchestrator.ErrNoRunningTask
		}
		taskID = pick.ID
	} else if !orchestrator.ValidTaskID(taskID) {
		return orchestrator.ErrTaskNotFound
	}
	if p.task, err = p.orc.Task(ctx, p.projectID, taskID); err != nil {
		return err
	}
	if p.task.State != "running" || p.task.DesiredState != "running" || p.task.ContainerID == "" {
		if t.ServiceID != "" {
			return orchestrator.ErrNoRunningTask
		}
		return orchestrator.ErrTaskNotRunning
	}
	p.worker, err = s.NodeWorkers.NodeWorker(ctx, p.projectID, p.task.NodeID)
	return err
}

// resolveContainer checks a session's server's container: a server of the
// project, whose Docker has the container, by its full ID, running.
func (p *Pending) resolveContainer(ctx context.Context, t Target) error {
	if !orchestrator.ValidContainerID(t.ContainerID) {
		return orchestrator.ErrServerContainerNotFound
	}
	l, worker, err := p.s.Docker.Containers(ctx, p.projectID, t.ServerID)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(l.Items, func(c protocol.Container) bool { return c.ID == t.ContainerID })
	if i < 0 {
		return orchestrator.ErrServerContainerNotFound
	}
	if l.Items[i].State != "running" {
		return orchestrator.ErrServerContainerNotRunning
	}
	p.container, p.worker = &containerTarget{serverID: t.ServerID, id: t.ContainerID, name: l.Items[i].Name}, worker
	return nil
}

// resolvePod checks a Kubernetes session's target: a namespace that myLab
// manages for the project, a record of the project's whose namespace in the
// cluster has myLab's labels for it, as K8S-07's list shows it, or
// ErrNamespaceNotManaged; then the pod, not_found, its container, the one
// named, an init container too, or its only app container
// (orchestrator.PodContainer), and that it runs, or ErrContainerNotRunning,
// as an init container that ended does. A reserved name, such as
// kube-system, is never a record's (K8S-04), so such a namespace is refused
// before the cluster is asked.
func (p *Pending) resolvePod(ctx context.Context, t Target) error {
	s := p.s
	if s.Kubernetes == nil || s.Namespaces == nil {
		return orchestrator.ErrKubernetesUnsupported
	}
	names, err := s.Namespaces.Names(ctx, p.projectID)
	if err != nil {
		return err
	}
	id, ours := names[t.Namespace]
	if !ours {
		return ErrNamespaceNotManaged
	}
	l, _, err := s.Kubernetes.KubeNamespaces(ctx, p.projectID)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(l.Items, func(n protocol.KubeNamespace) bool { return n.Name == t.Namespace })
	if i < 0 || l.Items[i].Labels[protocol.LabelManagedBy] != protocol.ManagedByMyLab ||
		l.Items[i].Labels[protocol.LabelProjectID] != p.projectID || l.Items[i].Labels[protocol.LabelNamespaceID] != id {
		return ErrNamespaceNotManaged
	}
	pod, _, err := s.Kubernetes.KubePod(ctx, p.projectID, t.Namespace, t.Pod)
	if err != nil {
		return err
	}
	c, err := orchestrator.PodContainer(pod, t.Container)
	if err != nil {
		return err
	}
	if c.State != "running" {
		return orchestrator.ErrContainerNotRunning
	}
	p.pod = &podTarget{namespace: t.Namespace, pod: t.Pod, container: c.Name}
	return nil
}

// details are the audit details of the session's target.
func (p *Pending) details() audit.Details {
	if p.pod != nil {
		return audit.Details{"namespace": p.pod.namespace, "pod": p.pod.pod, "container": p.pod.container}
	}
	if c := p.container; c != nil {
		return audit.Details{"server_id": c.serverID, "container_id": c.id, "container": c.name}
	}
	return audit.Details{"task_id": p.task.ID, "service_name": p.task.ServiceName, "node_id": p.task.NodeID}
}

// fill sets the session's target in its record.
func (p *Pending) fill(out *Session) {
	if p.pod != nil {
		out.Namespace, out.Pod, out.Container = p.pod.namespace, p.pod.pod, p.pod.container
		return
	}
	if p.container != nil {
		out.ContainerID, out.Container = p.container.id, p.container.name
		return
	}
	out.ServiceID, out.ServiceName, out.TaskID = p.task.ServiceID, p.task.ServiceName, p.task.ID
	out.NodeID, out.ContainerID = p.task.NodeID, p.task.ContainerID
}

// openSession opens the session on its worker: a Swarm task's on its
// node's, a server's container's on the server's, a Kubernetes pod's through
// k8s.exec on any with credentials, which becomes the session's worker.
func (p *Pending) openSession(ctx context.Context, req orchestrator.SessionRequest) (orchestrator.Session, error) {
	if p.container != nil {
		req.ContainerID = p.container.id
		sess, t, err := p.s.Docker.OpenContainerSession(ctx, p.projectID, p.container.serverID, req)
		if err != nil {
			return nil, err
		}
		p.worker = t
		return sess, nil
	}
	if p.pod == nil {
		return p.orc.OpenSession(ctx, p.worker.WorkerID, req)
	}
	kr := protocol.KubeExecRequest{Namespace: p.pod.namespace, Pod: p.pod.pod, Container: p.pod.container,
		Command: req.Command, TTY: req.TTY}
	if req.TTY {
		kr.Size = &protocol.TermSize{Cols: req.Cols, Rows: req.Rows}
	}
	sess, t, err := p.s.Kubernetes.OpenKubeSession(ctx, p.projectID, kr)
	if err != nil {
		return nil, err
	}
	p.worker = t
	return sess, nil
}

// runningTask returns a service's running task with the lowest slot, or,
// for a global service, whose tasks have none, the one on the first node
// by hostname.
func runningTask(tasks []orchestrator.Task) (orchestrator.Task, bool) {
	var running []orchestrator.Task
	for _, t := range tasks {
		if t.State == "running" && t.DesiredState == "running" && t.ContainerID != "" {
			running = append(running, t)
		}
	}
	if len(running) == 0 {
		return orchestrator.Task{}, false
	}
	return slices.MinFunc(running, func(a, b orchestrator.Task) int {
		if a.Slot != b.Slot {
			return a.Slot - b.Slot
		}
		if a.NodeHostname != b.NodeHostname {
			if a.NodeHostname < b.NodeHostname {
				return -1
			}
			return 1
		}
		if a.ID < b.ID {
			return -1
		}
		return 1
	}), true
}

// Release gives the user's session and the stream guard back, unless the
// session's end did.
func (p *Pending) Release() {
	p.released.Do(func() {
		p.guard.Close()
		p.s.unreserve(p.userID)
	})
}

// reserve takes one of the user's sessions.
func (s *Service) reserve(userID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.perUser[userID] >= MaxPerUser {
		return ErrSessionLimitReached
	}
	s.perUser[userID]++
	return nil
}

func (s *Service) unreserve(userID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.perUser[userID]--; s.perUser[userID] <= 0 {
		delete(s.perUser, userID)
	}
}

// Filter narrows a list of sessions.
type Filter struct {
	Status, UserID string
}

// List returns up to limit of the project's sessions, newest first, before
// the one with the ID before when it's set: every one's for a holder of
// container_sessions.manage, and otherwise the caller's own, under
// container_sessions.create, for whom a filter by user is a 403.
func (s *Service) List(ctx context.Context, projectID string, f Filter, before string, limit int) ([]Session, error) {
	own, err := s.ownOnly(ctx, projectID)
	if err != nil {
		return nil, err
	}
	if own != "" {
		if f.UserID != "" {
			return nil, s.RBAC.CheckProject(ctx, rbac.ContainerSessionsManage, projectID)
		}
		f.UserID = own
	}
	params := queries.ListContainerSessionsParams{ProjectID: projectID, RowLimit: int64(limit)}
	if before != "" {
		params.BeforeID = before
	}
	if f.Status != "" {
		params.Status = f.Status
	}
	if f.UserID != "" {
		params.UserID = f.UserID
	}
	rows, err := s.DB.Read().ListContainerSessions(ctx, params)
	if err != nil {
		return nil, fmt.Errorf("containersessions: list the sessions of the project %s: %w", projectID, err)
	}
	out := make([]Session, len(rows))
	for i, r := range rows {
		out[i] = sessionOf(queries.ContainerSession{ID: r.ID, ProjectID: r.ProjectID, UserID: r.UserID,
			ServiceID: r.ServiceID, ServiceName: r.ServiceName, TaskID: r.TaskID, NodeID: r.NodeID,
			ContainerID: r.ContainerID, Namespace: r.Namespace, Pod: r.Pod, Container: r.Container, WorkerID: r.WorkerID, ServerID: r.ServerID, Program: r.Program, Tty: r.Tty,
			Status: r.Status, EndReason: r.EndReason, ExitCode: r.ExitCode, BytesIn: r.BytesIn, BytesOut: r.BytesOut,
			StartedAt: r.StartedAt, EndedAt: r.EndedAt, EndedBy: r.EndedBy}, r.ServerName)
	}
	return out, nil
}

// ownOnly returns the caller's ID when the caller may see only their own
// sessions, under container_sessions.create, and "" when they may see
// every one, under container_sessions.manage.
func (s *Service) ownOnly(ctx context.Context, projectID string) (string, error) {
	p := request.FromContext(ctx).Principal
	userID := p.ID
	manage, err := s.RBAC.HoldsAs(ctx, p, rbac.ContainerSessionsManage, projectID)
	if err != nil {
		return "", err
	}
	if manage {
		if err := s.RBAC.CheckProject(ctx, rbac.ContainerSessionsManage, projectID); err != nil {
			return "", err
		}
		return "", nil
	}
	if err := s.RBAC.CheckProject(ctx, rbac.ContainerSessionsCreate, projectID); err != nil {
		return "", err
	}
	return userID, nil
}

// End ends the project's active session with terminated, by the caller,
// and returns once it ended; a session that ended already is left as it
// is. The caller's own, under container_sessions.create, or anyone's,
// under container_sessions.manage: another's is ErrSessionNotFound.
func (s *Service) End(ctx context.Context, projectID, sessionID string) error {
	own, err := s.ownOnly(ctx, projectID)
	if err != nil {
		return err
	}
	r, err := s.DB.Read().GetContainerSession(ctx, queries.GetContainerSessionParams{ProjectID: projectID, ID: sessionID})
	if err != nil {
		return sessionErrors.Translate(err)
	}
	if own != "" && r.UserID != own {
		return ErrSessionNotFound
	}
	s.mu.Lock()
	l := s.live[sessionID]
	s.mu.Unlock()
	if l == nil || l.projectID != projectID {
		return nil
	}
	l.end(&endCause{reason: ReasonTerminated, by: request.FromContext(ctx).Principal.ID})
	select {
	case <-l.done:
		return nil
	case <-ctx.Done():
		return context.Cause(ctx)
	}
}

// Start ends the sessions that a restart left active, with
// master_restarted (DESIGN §4 step 4).
func (s *Service) Start(ctx context.Context) error {
	return s.DB.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		rows, err := q.EndRestartedContainerSessions(ctx, new(store.TimeToDB(s.now())))
		if err != nil {
			return fmt.Errorf("containersessions: end the sessions that a restart left: %w", err)
		}
		for _, r := range rows {
			sess := sessionOf(r, nil)
			if err := s.Audit.Record(ctx, q, closedEvent(sess, audit.System)); err != nil {
				return err
			}
			if err := s.Publisher.Updated(ctx, sess); err != nil {
				return err
			}
		}
		if len(rows) > 0 {
			s.Log.Info("ended the container sessions that a restart left active", "count", len(rows))
		}
		return nil
	})
}

// Stop ends the active sessions, with master_restarted, and waits for
// them until ctx is done.
func (s *Service) Stop(ctx context.Context) error {
	s.mu.Lock()
	live := make([]*liveSession, 0, len(s.live))
	for _, l := range s.live {
		live = append(live, l)
	}
	s.mu.Unlock()
	for _, l := range live {
		l.end(&endCause{reason: ReasonMasterRestarted})
	}
	for _, l := range live {
		select {
		case <-l.done:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}

// Prune deletes the sessions that ended before the time, in batches, and
// returns how many it deleted.
func (s *Service) Prune(ctx context.Context, before time.Time) (int64, error) {
	var total int64
	for {
		var n int64
		err := s.DB.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
			var err error
			n, err = q.DeleteEndedContainerSessions(ctx, queries.DeleteEndedContainerSessionsParams{
				Before: new(store.TimeToDB(before)), RowLimit: pruneBatch,
			})
			return err
		})
		total += n
		if err != nil {
			return total, fmt.Errorf("containersessions: delete the sessions that ended before %s: %w",
				before.UTC().Format(time.RFC3339), err)
		}
		if n < pruneBatch {
			return total, nil
		}
	}
}

// RetentionJob returns the lifecycle component that deletes the ended
// sessions older than the retention, at startup and then every day.
func (s *Service) RetentionJob() *lifecycle.Periodic {
	return lifecycle.NewPeriodic(s.Log, "container session retention", pruneEvery, func(ctx context.Context) error {
		n, err := s.Prune(ctx, s.now().Add(-s.cfg.Retention))
		if n > 0 {
			s.Log.Info("deleted the container sessions past their retention", "count", n,
				"retention", s.cfg.Retention.String())
		}
		return err
	})
}

// sessionOf returns a session of its row, with its server's name.
func sessionOf(r queries.ContainerSession, serverName *string) Session {
	deref := func(p *string) string {
		if p == nil {
			return ""
		}
		return *p
	}
	out := Session{ID: r.ID, ProjectID: r.ProjectID, UserID: r.UserID, ServiceID: deref(r.ServiceID),
		ServiceName: deref(r.ServiceName), TaskID: deref(r.TaskID), NodeID: deref(r.NodeID),
		ContainerID: deref(r.ContainerID), Namespace: deref(r.Namespace), Pod: deref(r.Pod),
		Container: deref(r.Container), WorkerID: r.WorkerID,
		ServerID: r.ServerID, ServerName: serverName, Program: r.Program, TTY: r.Tty == 1, Status: r.Status,
		StartedAt: store.TimeFromDB(r.StartedAt), EndReason: r.EndReason, BytesIn: r.BytesIn, BytesOut: r.BytesOut,
		EndedBy: r.EndedBy}
	if r.EndedAt != nil {
		out.EndedAt = new(store.TimeFromDB(*r.EndedAt))
	}
	if r.ExitCode != nil {
		out.ExitCode = new(int(*r.ExitCode))
	}
	return out
}

// closedEvent is the audit event of a session's end.
func closedEvent(sess Session, actor audit.Actor) audit.Event {
	d := audit.Details{"end_reason": sess.EndReason, "exit_code": sess.ExitCode, "bytes_in": sess.BytesIn,
		"bytes_out": sess.BytesOut}
	if sess.EndedAt != nil {
		d["duration_ms"] = sess.EndedAt.Sub(sess.StartedAt).Milliseconds()
	}
	if sess.EndedBy != nil {
		d["ended_by"] = *sess.EndedBy
	}
	return audit.Event{Action: audit.ContainerSessionClosed, Actor: actor, ProjectID: sess.ProjectID,
		TargetType: TargetType, TargetID: sess.ID, Details: d}
}
