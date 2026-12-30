// Package servicelogsapi is the API of a service's logs (LOG-02): a live
// stream of server-sent events, and a download as text.
package servicelogsapi

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"time"
	"unicode/utf8"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"

	"github.com/analitika-tech/mylab/internal/master/api"
	"github.com/analitika-tech/mylab/internal/master/apperr"
	"github.com/analitika-tech/mylab/internal/master/httpserver"
	"github.com/analitika-tech/mylab/internal/master/orchestrator"
	"github.com/analitika-tech/mylab/internal/master/rbac"
	"github.com/analitika-tech/mylab/internal/master/servicelogs"
	"github.com/analitika-tech/mylab/internal/master/streams"
	"github.com/analitika-tech/mylab/protocol"
)

// The paths of a service's logs.
const (
	LogsPath     = api.ProjectPath + "/services/{service_id}/logs"
	DownloadPath = LogsPath + "/download"
)

// The reasons of the end event.
const (
	EndCompleted   = "completed"
	EndMaxDuration = "max_duration"
	EndError       = "error"
)

// writeTimeout is how long a write of a download may take, so that a client
// that stops reading is dropped, as a stream's is (DESIGN §5).
const writeTimeout = 30 * time.Second

// LogLine is a log line, masked, or a piece of one that the worker cut.
type LogLine struct {
	TS      time.Time `json:"ts"`
	Stream  string    `json:"stream"`
	TaskID  string    `json:"task_id" doc:"Empty for a server's container, of no task."`
	NodeID  string    `json:"node_id" doc:"Empty for a server's container, of no node."`
	Text    string    `json:"text"`
	Partial bool      `json:"partial"`
	// Pod and Container are a Kubernetes line's (K8S-08).
	Pod       string `json:"pod,omitempty" doc:"A Kubernetes line's pod; left out for a Swarm service's."`
	Container string `json:"container,omitempty" doc:"A Kubernetes line's container; left out for a Swarm service's."`
}

// LogLines is the data of a lines event.
type LogLines struct {
	Lines []LogLine `json:"lines"`
}

// LogWarning is the data of the warning event (LOG-03): a part of the logs
// that the stream doesn't have.
type LogWarning struct {
	NodeID       string   `json:"node_id" doc:"The node whose part it is; empty for a warning of Docker's that names none."`
	NodeHostname string   `json:"node_hostname" doc:"The node's hostname, when the manager knows the node."`
	TaskIDs      []string `json:"task_ids" doc:"The node's tasks that the stream covers."`
	Reason       string   `json:"reason" enum:"node_unavailable,timed_out,docker_warning,worker_failed"`
	Message      string   `json:"message"`
	Recovered    bool     `json:"recovered" doc:"The master reads the tasks' logs from the node's own worker instead, and their lines follow."`
}

// warningOf returns a warning's event data.
func warningOf(w *orchestrator.LogWarning) LogWarning {
	out := LogWarning{NodeID: w.NodeID, NodeHostname: w.NodeHostname, Reason: w.Reason, Message: w.Message,
		Recovered: w.Recovered, TaskIDs: make([]string, 0, len(w.Tasks))}
	for _, t := range w.Tasks {
		out.TaskIDs = append(out.TaskIDs, t.ID)
	}
	return out
}

// LogEnd is the data of the end event.
type LogEnd struct {
	Reason string       `json:"reason"`
	Error  *LogEndError `json:"error"`
}

// LogEndError is why a stream failed after it started.
type LogEndError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

type logsInput struct {
	ProjectID   string   `path:"project_id" doc:"The project's ID."`
	ServiceID   string   `path:"service_id" doc:"The service's ID, 25 lower-case letters and digits: never its name."`
	Tail        int      `query:"tail" default:"200" minimum:"0" maximum:"10000" doc:"How many of each task's latest lines, as Docker's tail counts them: with until, the latest before then."`
	Since       string   `query:"since" doc:"Only the lines from then: an RFC 3339 time, or a duration, such as 1h, for that long ago."`
	Until       string   `query:"until" doc:"Only the lines until then, as since: not earlier than since. Once it has passed, the stream doesn't follow."`
	Follow      bool     `query:"follow" default:"true" doc:"Streams the new lines too."`
	Stream      []string `query:"stream,explode" enum:"stdout,stderr" doc:"The streams, which may repeat; both when none is given."`
	Origin      string   `header:"Origin" doc:"The origin of the page that opens the stream, which browsers send. A stream opened from a page of another origin than the master's own, or one of MYLAB_ALLOWED_ORIGINS, is a 403 origin_not_allowed."`
	LastEventID string   `header:"Last-Event-ID" doc:"The ID of the last event that a reconnecting client got, a line's time: the stream resumes with the lines from then, of every tail. Lines of exactly that time may repeat; none is skipped."`
}

type downloadInput struct {
	ProjectID string   `path:"project_id" doc:"The project's ID."`
	ServiceID string   `path:"service_id" doc:"The service's ID, 25 lower-case letters and digits: never its name."`
	Tail      string   `query:"tail" pattern:"^[0-9]{1,9}$" doc:"How many of each task's latest lines, as Docker's tail counts them, with until the latest before then; all when it's not given."`
	Since     string   `query:"since" doc:"Only the lines from then: an RFC 3339 time, or a duration, such as 1h, for that long ago."`
	Until     string   `query:"until" doc:"Only the lines until then, as since: not earlier than since."`
	Stream    []string `query:"stream,explode" enum:"stdout,stderr" doc:"The streams, which may repeat; both when none is given."`
}

type downloadOutput struct {
	ContentType        string `header:"Content-Type"`
	ContentDisposition string `header:"Content-Disposition"`
	CacheControl       string `header:"Cache-Control"`
	AccelBuffering     string `header:"X-Accel-Buffering"`
	Body               func(huma.Context)
}

// logsDoc describes the live stream.
var logsDoc = fmt.Sprintf("Streams a service's logs as server-sent events: the latest lines, and, unless follow is "+
	"false, the new ones as they come, from the cluster's manager, through its worker. The lines are masked with the "+
	"project's secrets and the platform's, as they were when the stream started. Nothing is stored. A client that "+
	"reads slowly slows its own stream down; one that stops reading for 30 s is dropped. The response starts once a manager's worker "+
	"accepted the stream: until then, the errors are problems, a 404 service_not_found, a 503 cluster_unavailable, a "+
	"504 worker_timeout, or a 422 for bad parameters. A user may have %d log streams open at once, live and "+
	"downloads together: another is a 429 stream_limit_reached.\n\n"+
	"lines, whose ID is the time of its last line, with the data {lines: [{ts, stream, task_id, node_id, text, "+
	"partial}]}: stream is stdout, stderr, or tty, for a service with a TTY; a line over 16 KiB comes in pieces, each "+
	"partial but the last. A client that reconnects with Last-Event-ID resumes with the lines from that time: lines "+
	"of exactly that time may repeat, and none is skipped.\n\n"+
	"warning, with no ID, and the data {node_id, node_hostname, task_ids, reason, message, recovered}: a part of the "+
	"logs that the stream doesn't have. reason is node_unavailable, a node that Docker says it can't reach; "+
	"timed_out, a node whose part Docker didn't send within 20 s, for a stream that doesn't follow, which then ends "+
	"without it, or that didn't answer a probe; docker_warning, another warning of Docker's, which names no node; "+
	"worker_failed, a task that the node's own worker couldn't read either; or tail_truncated, the earliest lines of a "+
	"tail with until, which the worker left out, since it holds at most %d MiB of the latest lines before until. With "+
	"recovered, the master reads the "+
	"node's tasks' logs from the node's own worker, and their lines follow in lines events.\n\n"+
	"end, with no ID, and the data {reason: %q | %q | %q, error: {code, message} | null}: the stream ended, because "+
	"the logs ended (completed), because it lasted %d hours (max_duration), or because it failed after it started "+
	"(error).\n\n"+
	"closed, with the data {\"reason\": %q | %q | %q | %q}, and no ID: the stream ends early, because your session "+
	"ended, or you're no longer active, you no longer hold logs.read in the project, the project was deleted, or the "+
	"master shuts down. A stream from a page whose Origin is neither the master's own nor one of "+
	"MYLAB_ALLOWED_ORIGINS is a 403 origin_not_allowed, and one beyond the %d streams that you may have open at once "+
	"a 429 stream_limit_reached.", servicelogs.MaxPerUser, protocol.LogTailBytes>>20, EndCompleted, EndMaxDuration, EndError,
	int(servicelogs.MaxLive.Hours()), streams.SessionEnded, streams.PermissionRevoked, streams.ProjectDeleted,
	api.ShuttingDown, streams.MaxPerUser)

// RegisterLogs registers on a the logs of the services, which s streams. s
// is nil when a serves no requests, as for the OpenAPI document.
func RegisterLogs(a *api.API, s *servicelogs.Service) {
	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "stream-service-logs",
			Method:      http.MethodGet,
			Path:        LogsPath,
			Summary:     "Stream a service's logs",
			Description: logsDoc,
			Tags:        []string{"Cluster"},
			Errors: []int{http.StatusNotFound, http.StatusUnprocessableEntity, http.StatusTooManyRequests,
				http.StatusServiceUnavailable, http.StatusGatewayTimeout},
		},
		Permission:  string(rbac.LogsRead),
		ClusterType: api.ClusterSwarm,
	}, func(ctx context.Context, in *logsInput) (*api.SSEOutput, error) {
		if err := s.Streams.CheckOrigin(in.Origin); err != nil {
			return nil, err
		}
		opts, err := optionsOf(in.Since, in.Until, in.Stream, time.Now())
		if err != nil {
			return nil, err
		}
		opts.Tail, opts.Follow, opts.Live = &in.Tail, in.Follow, true
		if t, err := time.Parse(time.RFC3339Nano, in.LastEventID); in.LastEventID != "" && err == nil {
			t = t.UTC()
			opts.Since, opts.Tail = &t, nil
		}
		st, err := s.Open(ctx, in.ProjectID, in.ServiceID, opts)
		if err != nil {
			return nil, err
		}
		return api.ServeSSE(func(ctx context.Context, sse *api.SSE) error {
			defer st.Close()
			st.Guard.Watch(ctx, sse.Close)
			return serveLive(ctx, sse, st)
		}), nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "download-service-logs",
			Method:      http.MethodGet,
			Path:        DownloadPath,
			Summary:     "Download a service's logs",
			Description: fmt.Sprintf("Downloads a service's logs as text, a line each: `<ts> <stream> <task_id> "+
				"<text>`, masked as the stream's are. It never follows, and lasts %d minutes at most. The body "+
				"streams from the cluster to the client, and nothing is stored: it stops at MYLAB_LOG_DOWNLOAD_MAX_BYTES, "+
				"256 MiB by default, with the line `[output truncated: <limit> byte limit]`. A part of the logs that "+
				"the download doesn't have, as the stream's warning event names it, is the line `[mylab] warning: "+
				"<message>`. An error after the "+
				"start ends the body with the line `[mylab] failed: <code>: <message>`. Before the start, the "+
				"errors are the stream's, and so is the limit of a user's log streams.",
				int(servicelogs.MaxDownload.Minutes())),
			Tags: []string{"Cluster"},
			Errors: []int{http.StatusNotFound, http.StatusUnprocessableEntity, http.StatusTooManyRequests,
				http.StatusServiceUnavailable, http.StatusGatewayTimeout},
			Responses: map[string]*huma.Response{
				"200": {
					Description: "The logs, as an attachment named `<service_id>-<time>.log`.",
					Content:     map[string]*huma.MediaType{"text/plain": {Schema: &huma.Schema{Type: huma.TypeString}}},
				},
			},
		},
		Permission:  string(rbac.LogsRead),
		ClusterType: api.ClusterSwarm,
	}, func(ctx context.Context, in *downloadInput) (*downloadOutput, error) {
		opts, err := optionsOf(in.Since, in.Until, in.Stream, time.Now())
		if err != nil {
			return nil, err
		}
		if in.Tail != "" {
			n, err := strconv.Atoi(in.Tail)
			if err != nil {
				return nil, apperr.New(apperr.Validation, "validation_failed", "the tail is invalid").
					WithDetails(apperr.Detail{Location: "query.tail", Message: "must be a number of lines"})
			}
			opts.Tail = &n
		}
		st, err := s.Open(ctx, in.ProjectID, in.ServiceID, opts)
		if err != nil {
			return nil, err
		}
		name := in.ServiceID + "-" + time.Now().UTC().Format("20060102T150405Z") + ".log"
		return &downloadOutput{
			ContentType:        "text/plain; charset=utf-8",
			ContentDisposition: `attachment; filename="` + name + `"`,
			CacheControl:       "no-store",
			AccelBuffering:     "no",
			Body: func(hctx huma.Context) {
				defer st.Close()
				serveDownload(hctx, st, s.DownloadMaxBytes, true)
			},
		}, nil
	})
}

// optionsOf returns a stream's options of the query.
func optionsOf(since, until string, streams []string, now time.Time) (servicelogs.Options, error) {
	var opts servicelogs.Options
	var err error
	if opts.Since, err = timeOf("since", since, now); err != nil {
		return opts, err
	}
	if opts.Until, err = timeOf("until", until, now); err != nil {
		return opts, err
	}
	opts.Streams = streams
	return opts, nil
}

// timeOf parses since or until: an RFC 3339 time, or a duration that
// means that long before now.
func timeOf(name, s string, now time.Time) (*time.Time, error) {
	if s == "" {
		return nil, nil
	}
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		t = t.UTC()
		return &t, nil
	}
	if d, err := time.ParseDuration(s); err == nil && d > 0 {
		t := now.Add(-d).UTC()
		return &t, nil
	}
	return nil, apperr.New(apperr.Validation, "validation_failed", "the time is invalid").
		WithDetails(apperr.Detail{Location: "query." + name, Message: "must be an RFC 3339 time, or a duration such as 1h"})
}

// serveLive sends the stream's lines as events, then its end.
func serveLive(ctx context.Context, sse *api.SSE, st *servicelogs.Stream) error {
	for {
		lines, err := st.Next(ctx)
		switch {
		case ctx.Err() != nil:
			return nil
		case errors.Is(err, io.EOF):
			return sse.Send("", "end", LogEnd{Reason: EndCompleted})
		case errors.Is(err, servicelogs.ErrMaxDuration):
			return sse.Send("", "end", LogEnd{Reason: EndMaxDuration})
		case err != nil:
			code, message := st.Failure(err)
			return sse.Send("", "end", LogEnd{Reason: EndError, Error: &LogEndError{Code: code, Message: message}})
		}
		if err := sendLines(sse, lines); err != nil {
			return err
		}
	}
}

// sendLines sends the lines as lines events, and each warning among them
// as a warning event, in their order.
func sendLines(sse *api.SSE, lines []orchestrator.LogLine) error {
	data := LogLines{Lines: make([]LogLine, 0, len(lines))}
	id := ""
	flush := func() error {
		if len(data.Lines) == 0 {
			return nil
		}
		err := sse.Send(id, "lines", data)
		data.Lines = make([]LogLine, 0, len(lines))
		return err
	}
	for _, l := range lines {
		if l.Warning != nil {
			if err := flush(); err != nil {
				return err
			}
			if err := sse.Send("", "warning", warningOf(l.Warning)); err != nil {
				return err
			}
			continue
		}
		data.Lines = append(data.Lines, LogLine{TS: l.TS, Stream: l.Stream, TaskID: l.TaskID, NodeID: l.NodeID,
			Text: l.Text, Partial: l.Partial, Pod: l.Pod, Container: l.Container})
		if !l.TS.IsZero() {
			id = l.TS.UTC().Format(time.RFC3339Nano)
		}
	}
	return flush()
}

// errTruncated ends a download at its cap.
var errTruncated = errors.New("servicelogsapi: the download reached its cap")

// serveDownload writes the stream's lines as text, a line each, until the
// stream ends or the text reaches limit; a Kubernetes pod's lines start with
// their times with timestamps.
func serveDownload(hctx huma.Context, st *servicelogs.Stream, limit int64, timestamps bool) {
	r, w := humago.Unwrap(hctx)
	ctx, release := httpserver.StreamContext(r)
	defer release()
	hctx.SetStatus(http.StatusOK)
	t := &textLog{w: w, rc: http.NewResponseController(w), limit: limit, timestamps: timestamps}
	for {
		lines, err := st.Next(ctx)
		switch {
		case errors.Is(context.Cause(ctx), httpserver.ErrShuttingDown):
			t.fail("shutting_down", "the master shuts down")
			return
		case ctx.Err() != nil:
			return
		case errors.Is(err, io.EOF):
			return
		case err != nil:
			t.fail(st.Failure(err))
			return
		}
		if err := t.lines(lines); err != nil {
			return
		}
	}
}

// textLog writes a download's text: a line each, `<ts> <stream> <task_id>
// <text>`, where the pieces of a cut line join, up to its limit.
type textLog struct {
	w io.Writer
	// timestamps starts a Kubernetes pod's lines with their times, as a
	// Swarm service's always do.
	timestamps bool
	rc         *http.ResponseController
	limit      int64
	written    int64
	// open is a line whose last piece is still to come, of key.
	open bool
	key  string
	// last is the last byte written.
	last byte
	err  error
}

func (t *textLog) lines(lines []orchestrator.LogLine) error {
	var b bytes.Buffer
	for _, l := range lines {
		if l.Warning != nil {
			// A part that the stream doesn't have (LOG-03), on a line of
			// its own.
			if t.open {
				b.WriteByte('\n')
				t.open = false
			}
			fmt.Fprintf(&b, "[mylab] warning: %s\n", l.Warning.Message)
			continue
		}
		key := l.TaskID + "\x00" + l.Pod + "\x00" + l.Container + "\x00" + l.Stream
		if t.open && key != t.key {
			b.WriteByte('\n')
			t.open = false
		}
		if !t.open {
			b.WriteString(prefixOf(l, t.timestamps))
		}
		b.WriteString(l.Text)
		if t.open, t.key = l.Partial, key; !l.Partial {
			b.WriteByte('\n')
		}
	}
	p := b.Bytes()
	if room := t.limit - t.written; int64(len(p)) > room {
		// The text stops at the limit, at the end of a line.
		var cut []byte
		switch n := int(room); {
		case n > 0 && p[n-1] == '\n':
			cut = p[:n]
		case n > 0:
			// The cut line ends within the limit, never inside a UTF-8
			// sequence.
			n = utf8Cut(p, n-1)
			cut = append(p[:n:n], '\n')
		case t.written > 0 && t.last != '\n':
			cut = []byte{'\n'}
		}
		_ = t.write(cut)
		_ = t.write(fmt.Appendf(nil, "[output truncated: %d byte limit]\n", t.limit))
		return errTruncated
	}
	return t.write(p)
}

// fail ends the text with a failure's line.
func (t *textLog) fail(code, message string) {
	var b []byte
	if t.written > 0 && t.last != '\n' {
		b = append(b, '\n')
	}
	_ = t.write(fmt.Appendf(b, "[mylab] failed: %s: %s\n", code, message))
}

// write writes p, with a deadline, and flushes it.
func (t *textLog) write(p []byte) error {
	if t.err != nil || len(p) == 0 {
		return t.err
	}
	if err := t.rc.SetWriteDeadline(time.Now().Add(writeTimeout)); err != nil && !errors.Is(err, http.ErrNotSupported) {
		t.err = err
		return err
	}
	n, err := t.w.Write(p)
	t.written += int64(n)
	if n > 0 {
		t.last = p[n-1]
	}
	if err == nil {
		if ferr := t.rc.Flush(); ferr != nil && !errors.Is(ferr, http.ErrNotSupported) {
			err = ferr
		}
	}
	t.err = err
	return err
}

// utf8Cut returns the largest n' <= n at which p can be cut without
// splitting a UTF-8 sequence.
func utf8Cut(p []byte, n int) int {
	if n >= len(p) {
		return len(p)
	}
	for n > 0 && !utf8.RuneStart(p[n]) {
		n--
	}
	return n
}

// prefixOf is a text line's start: a Swarm service's `<ts> <stream>
// <task_id> `, and a Kubernetes pod's `<pod>/<container> `, after its time
// with timestamps (K8S-08). A server's container's has no task: `<ts>
// <stream> `.
func prefixOf(l orchestrator.LogLine, timestamps bool) string {
	switch {
	case l.Pod == "" && l.TaskID == "":
		return l.TS.UTC().Format(time.RFC3339Nano) + " " + l.Stream + " "
	case l.Pod == "":
		return l.TS.UTC().Format(time.RFC3339Nano) + " " + l.Stream + " " + l.TaskID + " "
	}
	p := l.Pod + "/" + l.Container + " "
	if timestamps && !l.TS.IsZero() {
		p = l.TS.UTC().Format(time.RFC3339Nano) + " " + p
	}
	return p
}
