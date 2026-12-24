package orchestrator

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/analitika-tech/myLab/internal/platform/redact"
	"github.com/analitika-tech/myLab/protocol"
)

// LogsMaxDuration is how long a log stream lasts when its caller gives it
// no deadline.
const LogsMaxDuration = time.Hour

// LogOptions are a log stream's options.
type LogOptions struct {
	// Tail is how many of the latest lines, or nil for all.
	Tail *int
	// Since and Until bound the lines' times, when set.
	Since, Until *time.Time
	// Follow streams the new lines too.
	Follow bool
	// Streams are stdout, stderr or both.
	Streams []string
}

// LogLine is a log line, masked, or a piece of one: all but a cut line's
// last piece are partial. A line whose Warning is set is no line, but a
// part of the logs that the stream doesn't have (LOG-03), and has no text.
type LogLine struct {
	TS                           time.Time
	Stream, TaskID, NodeID, Text string
	// Pod and Container are a Kubernetes line's (K8S-08).
	Pod, Container string
	Partial        bool
	Warning        *LogWarning
}

// LogWarning is a part of a service's logs that the stream doesn't have
// (LOG-03): a node's, and the tasks of it that the stream covers, or a
// warning of Docker's that names no node, as protocol.LogWarning has it.
// Recovered says that the master reads the tasks' logs from the node's
// own worker instead.
type LogWarning struct {
	NodeID, NodeHostname string
	Tasks                []LogTask
	Reason, Message      string
	Recovered            bool
}

// LogTask is a task of a LogWarning: its ID, and its container's.
type LogTask struct {
	ID, ContainerID string
}

// TaskLogOptions are the options of a task's logs from its node's worker
// (LOG-03): the task, its container, and a service's options.
type TaskLogOptions struct {
	TaskID, ContainerID string
	LogOptions
}

// LogTotals are the lines and the bytes that a log stream sent.
type LogTotals struct {
	Lines, Bytes int64
}

// Logs streams the service's log lines, masked with set, the project's
// mask set as it was when the stream started, to each, a batch at a time,
// until the stream ends, ctx is done, or each fails (LOG-01). It routes as
// the queries do, and retries only before the first item, which says that
// the worker's checks passed: started, when set, is called then.
func (s *Swarm) Logs(ctx context.Context, projectID, serviceID string, opts LogOptions, set *redact.Set,
	started func(), each func([]LogLine) error) (LogTotals, error) {
	if !ValidServiceID(serviceID) {
		return LogTotals{}, ErrServiceNotFound
	}
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, LogsMaxDuration)
		defer cancel()
	}
	req := protocol.ServiceLogsRequest{ServiceID: serviceID, Tail: opts.Tail, Since: opts.Since, Until: opts.Until,
		Follow: opts.Follow, Streams: opts.Streams}
	cands, err := s.queryCandidates(ctx, projectID, protocol.CmdSwarmServiceLogs)
	if err != nil {
		return LogTotals{}, err
	}
	if len(cands) == 0 {
		return LogTotals{}, s.noCandidate(ctx, projectID, protocol.CmdSwarmServiceLogs)
	}
	retried := false
	for _, t := range cands {
		totals, began, err := s.logsOn(ctx, t, protocol.CmdSwarmServiceLogs, req, set, started, each)
		if err == nil || began {
			return totals, err
		}
		pe, ok := errors.AsType[*protocol.Error](err)
		if ok && retryable(pe.Code) && !retried {
			retried = true
			continue
		}
		return LogTotals{}, s.logsError(ctx, t, err)
	}
	return LogTotals{}, ErrClusterUnavailable
}

// retryable reports whether a query that failed with the code may be
// retried on the next candidate.
func retryable(code string) bool {
	switch code {
	case protocol.CodeNotManager, protocol.CodeWorkerDisconnected, protocol.CodeWorkerUnavailable,
		protocol.CodeBusy, protocol.CodeDockerUnavailable:
		return true
	}
	return false
}

// TaskLogs streams the log lines of a task's container from the worker,
// which the caller resolved as the one of the task's node, as Logs streams
// a service's (LOG-03), through swarm.task_logs: for the tasks of a node
// whose part the manager's engine couldn't serve. A worker that doesn't
// serve the command is ErrWorkerUnavailable.
func (s *Swarm) TaskLogs(ctx context.Context, workerID string, opts TaskLogOptions, set *redact.Set,
	each func([]LogLine) error) (LogTotals, error) {
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, LogsMaxDuration)
		defer cancel()
	}
	if _, err := s.gw.Mux(workerID, protocol.CmdSwarmTaskLogs); err != nil {
		return LogTotals{}, ErrWorkerUnavailable
	}
	req := protocol.TaskLogsRequest{TaskID: opts.TaskID, ContainerID: opts.ContainerID, Tail: opts.Tail,
		Since: opts.Since, Until: opts.Until, Follow: opts.Follow, Streams: opts.Streams}
	t := Target{WorkerID: workerID}
	totals, _, err := s.logsOn(ctx, t, protocol.CmdSwarmTaskLogs, req, set, nil, each)
	if err != nil {
		if pe, ok := errors.AsType[*protocol.Error](err); ok && pe.Code == protocol.CodeNotFound {
			return LogTotals{}, ErrTaskNotFound
		}
		return LogTotals{}, s.logsError(ctx, t, err)
	}
	return totals, nil
}

// logsOn streams the logs of the command from the target. began reports
// whether its first item came, after which nothing is retried.
func (s *Swarm) logsOn(ctx context.Context, t Target, cmd string, req any, set *redact.Set, started func(),
	each func([]LogLine) error) (LogTotals, bool, error) {
	m, err := s.gw.Mux(t.WorkerID, cmd)
	if err != nil {
		return LogTotals{}, false, err
	}
	st, err := m.OpenRaw(ctx, cmd, req)
	if err != nil {
		return LogTotals{}, false, err
	}
	defer st.Close()
	masker := &logMasker{set: set, partial: map[string]*partialLine{}}
	began := false
	for {
		raw, err := st.Recv()
		if errors.Is(err, io.EOF) {
			end, err := decode[protocol.LogsEnd](st.End(), cmd)
			return LogTotals{Lines: end.Lines, Bytes: end.Bytes}, true, err
		}
		if err != nil {
			if began {
				return LogTotals{}, true, s.logsError(ctx, t, err)
			}
			return LogTotals{}, false, err
		}
		if !began {
			began = true
			if started != nil {
				started()
			}
		}
		batch, err := decode[protocol.LogBatch](raw, cmd)
		if err != nil {
			return LogTotals{}, true, err
		}
		for _, w := range batch.Warnings {
			if err := each([]LogLine{{NodeID: w.NodeID, Warning: warningOf(w, set)}}); err != nil {
				return LogTotals{}, true, err
			}
		}
		if len(batch.Lines) == 0 {
			continue
		}
		lines := make([]LogLine, len(batch.Lines))
		for i, l := range batch.Lines {
			lines[i] = masker.mask(LogLine{TS: l.TS, Stream: l.Stream, TaskID: l.TaskID, NodeID: l.NodeID, Text: l.Text,
				Partial: l.Partial})
		}
		if err := each(lines); err != nil {
			return LogTotals{}, true, err
		}
	}
}

// warningOf returns the worker's warning, its message masked with set.
func warningOf(w protocol.LogWarning, set *redact.Set) *LogWarning {
	out := &LogWarning{NodeID: w.NodeID, NodeHostname: w.NodeHostname, Reason: w.Reason,
		Message: maskString(set, w.Message), Tasks: make([]LogTask, 0, len(w.Tasks))}
	for _, t := range w.Tasks {
		out.Tasks = append(out.Tasks, LogTask{ID: t.ID, ContainerID: t.ContainerID})
	}
	return out
}

// logsError maps a log stream's error, as the queries' are.
func (s *Swarm) logsError(ctx context.Context, t Target, err error) error {
	if ctx.Err() != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return ErrWorkerTimeout
		}
		return context.Cause(ctx)
	}
	pe, ok := errors.AsType[*protocol.Error](err)
	if !ok {
		s.log.Error("a log stream failed", "worker_id", t.WorkerID, "error", err.Error())
		return fmt.Errorf("orchestrator: the logs on the worker %s: %w", t.WorkerID, err)
	}
	switch {
	case retryable(pe.Code):
		return ErrClusterUnavailable
	case pe.Code == protocol.CodeDeadlineExceeded:
		return ErrWorkerTimeout
	case pe.Code == protocol.CodeDockerError:
		return clusterUnavailable(pe.Message)
	case pe.Code == protocol.CodeNotFound:
		return ErrServiceNotFound
	case pe.Code == protocol.CodeCancelled:
		return context.Canceled
	default:
		s.log.Error("a log stream failed", "worker_id", t.WorkerID, "code", pe.Code, "error", pe.Message)
		return fmt.Errorf("orchestrator: the logs on the worker %s: %w", t.WorkerID, pe)
	}
}

// logMasker masks the lines of a log stream with its mask set: a whole
// line as one string, and the pieces of a cut line through one streaming
// redactor per task and stream, flushed after the last piece, so that a
// value across a cut is caught.
type logMasker struct {
	set     *redact.Set
	partial map[string]*partialLine
}

// partialLine is a cut line's redactor, and what it writes.
type partialLine struct {
	buf bytes.Buffer
	w   *redact.Writer
}

func (m *logMasker) mask(l LogLine) LogLine {
	key := l.TaskID + "\x00" + l.Pod + "\x00" + l.Container + "\x00" + l.Stream
	p := m.partial[key]
	if p == nil && !l.Partial {
		l.Text = maskString(m.set, l.Text)
		return l
	}
	if p == nil {
		p = &partialLine{}
		p.w = redact.NewWriter(&p.buf, m.set)
		m.partial[key] = p
	}
	_, _ = p.w.Write([]byte(l.Text))
	if !l.Partial {
		_ = p.w.Close()
		delete(m.partial, key)
	}
	l.Text = p.buf.String()
	p.buf.Reset()
	return l
}

// maskString masks the string with the set.
func maskString(set *redact.Set, s string) string {
	var b bytes.Buffer
	w := redact.NewWriter(&b, set)
	_, _ = w.Write([]byte(s))
	_ = w.Close()
	return b.String()
}
