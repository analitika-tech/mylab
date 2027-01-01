// Package servicelogs is a service's logs over the API (LOG-02, DESIGN
// §9.5): followed live, read for a time range, or downloaded as text, all
// through the orchestrator's log stream (LOG-01), whose lines are masked
// with the project's mask set. The master grants the worker's credits only
// as the client takes the lines, so a slow client slows its own stream
// down. Nothing is stored: neither a line nor a stream. Its methods need
// logs.read.
package servicelogs

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/analitika-tech/mylab/internal/master/apperr"
	"github.com/analitika-tech/mylab/internal/master/orchestrator"
	"github.com/analitika-tech/mylab/internal/master/projects"
	"github.com/analitika-tech/mylab/internal/master/rbac"
	"github.com/analitika-tech/mylab/internal/master/request"
	"github.com/analitika-tech/mylab/internal/master/streams"
	"github.com/analitika-tech/mylab/internal/platform/redact"
	"github.com/analitika-tech/mylab/protocol"
)

// The limits of the logs (LOG-02).
const (
	// MaxPerUser is how many log streams, live and downloads together, a
	// user may have open at once.
	MaxPerUser = 5
	// DefaultTail and MaxTail are a live stream's tail when it gives none,
	// and the most that it may give.
	DefaultTail = 200
	MaxTail     = 10000
	// MaxLive is how long a live stream lasts, so that it can't hold one
	// of the worker's log streams forever.
	MaxLive = 4 * time.Hour
	// MaxDownload is how long a download lasts.
	MaxDownload = 10 * time.Minute
)

// FirstItemTimeout is how long a stream waits for the worker's first item,
// which says that its checks passed: as long as a query waits.
var FirstItemTimeout = orchestrator.QueryTimeout

var (
	// ErrStreamLimitReached is a user's log stream beyond MaxPerUser.
	ErrStreamLimitReached = apperr.New(apperr.RateLimited, "stream_limit_reached",
		fmt.Sprintf("you have %d log streams open, the most at once: close one first", MaxPerUser)).
		WithDetails(apperr.Detail{Location: "limit", Message: strconv.Itoa(MaxPerUser)})
	// ErrMaxDuration ends a stream that reached its longest duration.
	ErrMaxDuration = apperr.New(apperr.Timeout, "max_duration", "the log stream reached its longest duration")
	// errEmptyRange is a since after until.
	errEmptyRange = apperr.New(apperr.Validation, "validation_failed", "the time range is empty").
			WithDetails(apperr.Detail{Location: "query.until", Message: "must not be earlier than since"})
)

// MaskSets returns the projects' mask sets.
type MaskSets interface {
	MaskSet(ctx context.Context, projectID string) (*redact.Set, error)
}

// Deps are what the logs use.
type Deps struct {
	RBAC          *rbac.Service
	Projects      *projects.Service
	Orchestrators *orchestrator.Orchestrators
	MaskSets      MaskSets
	// Streams guards the live streams (EVT-01).
	Streams *streams.Service
	// DownloadMaxBytes caps a download (MYLAB_LOG_DOWNLOAD_MAX_BYTES).
	DownloadMaxBytes int64
	// Kubernetes streams a Kubernetes project's pods' logs (K8S-08).
	Kubernetes KubeLogs
	// NodeWorkers resolves the worker of a node whose part of a service's
	// logs the manager's engine couldn't serve (LOG-03); nil reads none.
	NodeWorkers NodeWorkers
	// Docker streams the logs of a bare-metal project's servers'
	// containers.
	Docker ContainerLogs
	Log    *slog.Logger
}

// ContainerLogs reads a container's logs from its server's worker, as
// orchestrator.Docker does.
type ContainerLogs interface {
	ContainerLogs(ctx context.Context, projectID, serverID, containerID string, opts orchestrator.LogOptions, set *redact.Set,
		started func(), each func([]orchestrator.LogLine) error) (orchestrator.LogTotals, error)
}

// NodeWorkers resolves a node's worker, verified (MON-02).
type NodeWorkers interface {
	NodeWorker(ctx context.Context, projectID, nodeID string) (orchestrator.Target, error)
}

// TaskLogs reads a task's logs from the worker of its node (LOG-03), as the
// Swarm orchestrator does.
type TaskLogs interface {
	TaskLogs(ctx context.Context, workerID string, opts orchestrator.TaskLogOptions, set *redact.Set,
		each func([]orchestrator.LogLine) error) (orchestrator.LogTotals, error)
}

// KubeLogs is the Kubernetes orchestrator's logs, and its read of a pod,
// whose containers a pod's logs need (K8S-08).
type KubeLogs interface {
	PodLogs(ctx context.Context, projectID string, req protocol.KubeLogsRequest, set *redact.Set, started func(),
		each func([]orchestrator.LogLine) error) (orchestrator.LogTotals, error)
	WorkloadLogs(ctx context.Context, projectID string, req protocol.KubeWorkloadLogsRequest, set *redact.Set,
		started func(), each func([]orchestrator.LogLine) error) (orchestrator.LogTotals, error)
	KubePod(ctx context.Context, projectID, namespace, name string) (protocol.KubePodDetail, orchestrator.Target, error)
}

// Service is the logs' service.
type Service struct {
	Deps

	mu   sync.Mutex
	open map[string]int
}

// New returns the logs' service.
func New(d Deps) *Service {
	return &Service{Deps: d, open: map[string]int{}}
}

// Options are a stream's options.
type Options struct {
	// Tail is how many of the latest lines, or nil for all.
	Tail *int
	// Since and Until bound the lines' times, when set.
	Since, Until *time.Time
	// Follow streams the new lines too.
	Follow bool
	// Streams are stdout, stderr or both; none is both.
	Streams []string
	// Live makes the stream a guarded one (EVT-01), which lasts MaxLive;
	// otherwise it's a download, which lasts MaxDownload.
	Live bool
	// Previous is a Kubernetes pod's: its previous container's log
	// (K8S-08).
	Previous bool
}

// source streams a stream's lines.
type source func(ctx context.Context, set *redact.Set, started func(), each func([]orchestrator.LogLine) error) error

// Open checks logs.read in the project and the options, opens a live
// stream's guard, takes one of the user's MaxPerUser log streams, and opens
// the service's log stream. It returns once the worker's checks passed, or
// with what they failed with: a 404 service_not_found, a 503
// cluster_unavailable, or a 504 worker_timeout, after FirstItemTimeout
// without an answer. The stream lasts until it ends, ctx is done, or the
// caller closes it.
func (s *Service) Open(ctx context.Context, projectID, serviceID string, opts Options) (*Stream, error) {
	if err := s.RBAC.CheckProject(ctx, rbac.LogsRead, projectID); err != nil {
		return nil, err
	}
	if err := opts.check(); err != nil {
		return nil, err
	}
	if !orchestrator.ValidServiceID(serviceID) {
		return nil, orchestrator.ErrServiceNotFound
	}
	ct, err := s.Projects.ClusterType(ctx, projectID)
	if err != nil {
		return nil, err
	}
	orc, err := s.Orchestrators.For(ct)
	if err != nil {
		return nil, err
	}
	lo := orchestrator.LogOptions{Tail: opts.Tail, Since: opts.Since, Until: opts.Until, Follow: opts.Follow,
		Streams: opts.Streams}
	if len(lo.Streams) == 0 {
		lo.Streams = []string{protocol.StreamStdout, protocol.StreamStderr}
	}
	return s.openSource(ctx, projectID, "service "+serviceID, opts, func(ctx context.Context, set *redact.Set, started func(),
		each func([]orchestrator.LogLine) error) error {
		r := &recovery{s: s, projectID: projectID, opts: lo, set: set, out: each}
		r.tasks, _ = orc.(TaskLogs)
		_, err := orc.Logs(ctx, projectID, serviceID, lo, set, started, func(lines []orchestrator.LogLine) error {
			return r.each(ctx, lines)
		})
		r.wg.Wait()
		return err
	})
}

// recovery reads, from a node's own worker, the tasks' logs of the nodes
// whose parts the manager's engine couldn't serve (LOG-03), beside the
// stream: the warning says so, and the node's lines join the stream's. A
// node without a connected worker, or whose worker can't read them, stays
// a warning.
type recovery struct {
	s         *Service
	projectID string
	opts      orchestrator.LogOptions
	set       *redact.Set
	tasks     TaskLogs

	// mu orders the calls of out, which the stream and the reads share.
	mu  sync.Mutex
	out func([]orchestrator.LogLine) error
	wg  sync.WaitGroup
}

// send passes lines on, one call at a time.
func (r *recovery) send(lines []orchestrator.LogLine) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.out(lines)
}

// each passes the stream's lines on, and starts the reads of a warning
// that names a node's tasks, after it passed the warning on.
func (r *recovery) each(ctx context.Context, lines []orchestrator.LogLine) error {
	pending := lines[:0:0]
	for _, l := range lines {
		w := l.Warning
		if w == nil || len(w.Tasks) == 0 || r.tasks == nil || r.s.NodeWorkers == nil ||
			w.Reason != protocol.LogNodeUnavailable && w.Reason != protocol.LogTimedOut {
			pending = append(pending, l)
			continue
		}
		if len(pending) > 0 {
			if err := r.send(pending); err != nil {
				return err
			}
			pending = lines[:0:0]
		}
		readable := slices.ContainsFunc(w.Tasks, func(t orchestrator.LogTask) bool { return t.ContainerID != "" })
		target, err := r.s.NodeWorkers.NodeWorker(ctx, r.projectID, w.NodeID)
		switch {
		case !readable:
		case err != nil:
			w.Message += ". No connected worker is verified on the node, so the stream doesn't have its tasks' logs"
		default:
			w.Recovered = true
			w.Message += ". The master reads its tasks' logs from the node's worker instead"
		}
		if err := r.send([]orchestrator.LogLine{l}); err != nil {
			return err
		}
		if !w.Recovered {
			continue
		}
		for _, t := range w.Tasks {
			if t.ContainerID != "" {
				r.wg.Go(func() { r.read(ctx, target, w, t) })
			}
		}
	}
	if len(pending) == 0 {
		return nil
	}
	return r.send(pending)
}

// read streams the task's logs from the node's worker, and warns when it
// can't.
func (r *recovery) read(ctx context.Context, target orchestrator.Target, w *orchestrator.LogWarning,
	t orchestrator.LogTask) {
	_, err := r.tasks.TaskLogs(ctx, target.WorkerID, orchestrator.TaskLogOptions{TaskID: t.ID,
		ContainerID: t.ContainerID, LogOptions: r.opts}, r.set, r.send)
	if err == nil || ctx.Err() != nil {
		return
	}
	msg := err.Error()
	if e, ok := errors.AsType[*apperr.Error](err); ok {
		msg = e.Message
	}
	_ = r.send([]orchestrator.LogLine{{NodeID: w.NodeID, Warning: &orchestrator.LogWarning{
		NodeID: w.NodeID, NodeHostname: w.NodeHostname, Tasks: []orchestrator.LogTask{t}, Reason: ReasonWorkerFailed,
		Message: fmt.Sprintf("The worker of node %s couldn't read the logs of the task %s: %s", nodeName(w), t.ID, msg),
	}}})
}

// ReasonWorkerFailed is a warning's reason when a node's worker couldn't
// read a task's logs, which the manager's engine couldn't serve either
// (LOG-03).
const ReasonWorkerFailed = "worker_failed"

// nodeName names a warning's node: its hostname and its ID, or its ID.
func nodeName(w *orchestrator.LogWarning) string {
	if w.NodeHostname != "" {
		return w.NodeHostname + " (" + w.NodeID + ")"
	}
	return w.NodeID
}

// containerOf returns the pod's container: the one named, or its only one,
// or orchestrator.ErrContainerRequired, naming them, for a pod of several.
// It asks the cluster for the pod only without a name: the worker refuses
// a container that the pod hasn't.
func containerOf(ctx context.Context, k KubeLogs, projectID, namespace, pod, container string) (string, error) {
	if container != "" {
		return container, nil
	}
	p, _, err := k.KubePod(ctx, projectID, namespace, pod)
	if err != nil {
		return "", err
	}
	c, err := orchestrator.PodContainer(p, "")
	return c.Name, err
}

// checkKube checks logs.read, the options, and that the project is a
// Kubernetes one, which the Kubernetes orchestrator serves.
func (s *Service) checkKube(ctx context.Context, projectID string, opts Options) error {
	if err := s.RBAC.CheckProject(ctx, rbac.LogsRead, projectID); err != nil {
		return err
	}
	if err := opts.check(); err != nil {
		return err
	}
	if opts.Until != nil || len(opts.Streams) > 0 {
		return apperr.New(apperr.Validation, "validation_failed", "a pod's log has no until, nor streams").
			WithDetails(apperr.Detail{Location: "query", Message: "until and stream are a Swarm service's"})
	}
	if s.Kubernetes == nil {
		return orchestrator.ErrKubernetesUnsupported
	}
	ct, err := s.Projects.ClusterType(ctx, projectID)
	if err != nil {
		return err
	}
	if ct != projects.Kubernetes {
		return orchestrator.ErrNotKubernetes
	}
	return nil
}

// OpenPod opens a pod's container's log stream, as Open opens a service's
// (K8S-08): with LOG-02's checks, limits and masking, through k8s.logs,
// each line with its time, as the API server gives it, as a Swarm
// service's has, so that a stream resumes from a line's time. A
// pod of several containers needs container, or it's ErrContainerRequired;
// previous reads the previous container's log, as after a crash. A pod
// that the cluster hasn't is a 404 not_found.
func (s *Service) OpenPod(ctx context.Context, projectID, namespace, pod, container string, opts Options) (*Stream, error) {
	if err := s.checkKube(ctx, projectID, opts); err != nil {
		return nil, err
	}
	container, err := containerOf(ctx, s.Kubernetes, projectID, namespace, pod, container)
	if err != nil {
		return nil, err
	}
	req := protocol.KubeLogsRequest{Namespace: namespace, Pod: pod, Container: container, Follow: opts.Follow,
		Tail: opts.Tail, Since: opts.Since, Timestamps: true, Previous: opts.Previous}
	st, err := s.openSource(ctx, projectID, "pod "+namespace+"/"+pod+"/"+container, opts, func(ctx context.Context,
		set *redact.Set, started func(), each func([]orchestrator.LogLine) error) error {
		_, err := s.Kubernetes.PodLogs(ctx, projectID, req, set, started, each)
		return err
	})
	if err != nil {
		return nil, err
	}
	st.Container = container
	return st, nil
}

// OpenWorkload opens the log stream of every pod of a workload, of every
// app container or the one named, as OpenPod opens a pod's, through
// k8s.workload_logs, which follows the pods that start, at most
// protocol.MaxWorkloadLogPods; each line has its pod and container.
func (s *Service) OpenWorkload(ctx context.Context, projectID, namespace, kind, name, container string,
	opts Options) (*Stream, error) {
	if err := s.checkKube(ctx, projectID, opts); err != nil {
		return nil, err
	}
	if opts.Previous {
		return nil, apperr.New(apperr.Validation, "validation_failed", "a workload's logs have no previous").
			WithDetails(apperr.Detail{Location: "query.previous", Message: "is a pod's"})
	}
	req := protocol.KubeWorkloadLogsRequest{Namespace: namespace, Kind: kind, Name: name, Container: container,
		Follow: opts.Follow, Tail: opts.Tail, Since: opts.Since, Timestamps: true}
	return s.openSource(ctx, projectID, kind+" "+namespace+"/"+name, opts, func(ctx context.Context, set *redact.Set,
		started func(), each func([]orchestrator.LogLine) error) error {
		_, err := s.Kubernetes.WorkloadLogs(ctx, projectID, req, set, started, each)
		return err
	})
}

// OpenContainer opens the log stream of a container of a bare-metal
// project's server, running or not, as Open opens a service's: with LOG-02's
// checks, limits and masking, through docker.container_logs, on the server's
// own worker. A container that the server hasn't is a 404
// container_not_found, and a server that can't answer a 503 that says why
// (orchestrator.Docker).
func (s *Service) OpenContainer(ctx context.Context, projectID, serverID, containerID string, opts Options) (*Stream, error) {
	if err := s.RBAC.CheckProject(ctx, rbac.LogsRead, projectID); err != nil {
		return nil, err
	}
	if err := opts.check(); err != nil {
		return nil, err
	}
	ct, err := s.Projects.ClusterType(ctx, projectID)
	if err != nil {
		return nil, err
	}
	if ct != projects.BareMetal || s.Docker == nil {
		return nil, orchestrator.ErrNotBareMetal
	}
	lo := orchestrator.LogOptions{Tail: opts.Tail, Since: opts.Since, Until: opts.Until, Follow: opts.Follow,
		Streams: opts.Streams}
	if len(lo.Streams) == 0 {
		lo.Streams = []string{protocol.StreamStdout, protocol.StreamStderr}
	}
	return s.openSource(ctx, projectID, "container "+containerID, opts, func(ctx context.Context, set *redact.Set, started func(),
		each func([]orchestrator.LogLine) error) error {
		_, err := s.Docker.ContainerLogs(ctx, projectID, serverID, containerID, lo, set, started, each)
		return err
	})
}

// openSource opens the stream of what's named, whose lines src streams, as
// Open describes.
func (s *Service) openSource(ctx context.Context, projectID, what string, opts Options, src source) (*Stream, error) {
	set, err := s.MaskSets.MaskSet(ctx, projectID)
	if err != nil {
		return nil, err
	}

	st := &Stream{s: s, userID: request.FromContext(ctx).Principal.ID, projectID: projectID, serviceID: what,
		live: opts.Live, start: time.Now(), lines: make(chan []orchestrator.LogLine), started: make(chan struct{}),
		done: make(chan struct{})}
	if opts.Live {
		if st.Guard, err = s.Streams.Open(ctx, projectID, rbac.LogsRead); err != nil {
			return nil, err
		}
	}
	if err := s.acquire(st.userID); err != nil {
		if st.Guard != nil {
			st.Guard.Close()
		}
		return nil, err
	}
	st.acquired = true

	limit := MaxDownload
	if opts.Live {
		limit = MaxLive
	}
	sctx, cancel := context.WithCancel(ctx)
	sctx, cancelT := context.WithTimeoutCause(sctx, limit, ErrMaxDuration)
	st.cancel = func() { cancelT(); cancel() }
	go st.run(sctx, src, set)

	timer := time.NewTimer(FirstItemTimeout)
	defer timer.Stop()
	select {
	case <-st.started:
		return st, nil
	case <-st.done:
		select {
		case <-st.started:
			// It started, and ended without a line.
			return st, nil
		default:
		}
		err := st.err
		st.Close()
		if err == nil {
			err = errors.New("servicelogs: the stream ended before it started")
		}
		return nil, err
	case <-timer.C:
		st.Close()
		return nil, orchestrator.ErrWorkerTimeout
	case <-ctx.Done():
		st.Close()
		return nil, context.Cause(ctx)
	}
}

// check checks the options.
func (o Options) check() error {
	if o.Tail != nil && (*o.Tail < 0 || o.Live && *o.Tail > MaxTail) {
		return apperr.New(apperr.Validation, "validation_failed", "the tail is out of range").
			WithDetails(apperr.Detail{Location: "query.tail", Message: fmt.Sprintf("must be from 0 to %d", MaxTail)})
	}
	if o.Since != nil && o.Until != nil && o.Since.After(*o.Until) {
		return errEmptyRange
	}
	for _, s := range o.Streams {
		if s != protocol.StreamStdout && s != protocol.StreamStderr {
			return apperr.New(apperr.Validation, "validation_failed", "the stream is unknown").
				WithDetails(apperr.Detail{Location: "query.stream", Message: "must be stdout or stderr"})
		}
	}
	if o.Live {
		return nil
	}
	if o.Follow {
		return errors.New("servicelogs: a download never follows")
	}
	return nil
}

// acquire takes one of the user's log streams.
func (s *Service) acquire(userID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.open[userID] >= MaxPerUser {
		return ErrStreamLimitReached
	}
	s.open[userID]++
	return nil
}

func (s *Service) release(userID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.open[userID]--; s.open[userID] <= 0 {
		delete(s.open, userID)
	}
}

// Stream is a service's log stream, which Next reads, and which its
// caller closes.
type Stream struct {
	s                            *Service
	userID, projectID, serviceID string
	live                         bool
	start                        time.Time
	// Guard is a live stream's guard, which the caller watches; nil for a
	// download.
	Guard *streams.Guard
	// Container is a pod's stream's container, the one named or its only
	// one (K8S-08).
	Container string

	lines   chan []orchestrator.LogLine
	started chan struct{}
	done    chan struct{}
	// err, lines and bytes are set before done is closed.
	err          error
	nLines, size int64

	cancel   context.CancelFunc
	acquired bool
	closed   sync.Once
}

// run streams the lines to Next, one batch at a time: the next batch is
// read from the worker only once Next took this one.
func (st *Stream) run(ctx context.Context, src source, set *redact.Set) {
	defer close(st.done)
	var once sync.Once
	err := src(ctx, set, func() { once.Do(func() { close(st.started) }) },
		func(lines []orchestrator.LogLine) error {
			select {
			case st.lines <- lines:
				st.nLines += int64(len(lines))
				for _, l := range lines {
					st.size += int64(len(l.Text))
				}
				return nil
			case <-ctx.Done():
				return context.Cause(ctx)
			}
		})
	if errors.Is(context.Cause(ctx), ErrMaxDuration) {
		err = ErrMaxDuration
	}
	st.err = err
}

// Next returns the next batch of lines, masked: io.EOF once the stream
// ended, ErrMaxDuration when it reached its longest duration, the error
// that ended it otherwise, and ctx's cause when ctx is done first.
func (st *Stream) Next(ctx context.Context) ([]orchestrator.LogLine, error) {
	select {
	case l := <-st.lines:
		return l, nil
	case <-st.done:
		if st.err != nil {
			return nil, st.err
		}
		return nil, io.EOF
	case <-ctx.Done():
		return nil, context.Cause(ctx)
	}
}

// Failure returns the code and the message of the error that ended the
// stream after it started: an application error's own, and
// internal_error otherwise, which it logs.
func (st *Stream) Failure(err error) (code, message string) {
	if e, ok := errors.AsType[*apperr.Error](err); ok {
		return e.Code, e.Message
	}
	st.s.Log.Error("a log stream failed", "user_id", st.userID, "project_id", st.projectID,
		"of", st.serviceID, "error", err.Error())
	return "internal_error", "the log stream failed"
}

// Close ends the stream, which cancels the worker's, waits for it, and
// gives the user's log stream back. It logs the stream: its user, project
// and service, and how many lines and bytes it sent, never a line.
func (st *Stream) Close() {
	st.closed.Do(func() {
		if st.cancel != nil {
			st.cancel()
			<-st.done
		}
		if st.Guard != nil {
			st.Guard.Close()
		}
		if st.acquired {
			st.s.release(st.userID)
		}
		st.s.Log.Info("streamed logs", "user_id", st.userID, "project_id", st.projectID,
			"of", st.serviceID, "live", st.live, "lines", st.nLines, "bytes", st.size,
			"duration_ms", time.Since(st.start).Milliseconds())
	})
}
