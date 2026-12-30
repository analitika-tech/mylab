package servicelogsapi

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/analitika-tech/mylab/internal/master/api"
	"github.com/analitika-tech/mylab/internal/master/apperr"
	"github.com/analitika-tech/mylab/internal/master/rbac"
	"github.com/analitika-tech/mylab/internal/master/servicelogs"
)

// The paths of the logs of a bare-metal project's server's container (P45).
const (
	ContainerLogsPath     = api.ProjectPath + "/servers/{server_id}/containers/{container_id}/logs"
	ContainerDownloadPath = ContainerLogsPath + "/download"
)

type containerLogsInput struct {
	ProjectID   string   `path:"project_id" doc:"The project's ID."`
	ServerID    string   `path:"server_id" doc:"The ID of the container's server, of the project."`
	ContainerID string   `path:"container_id" doc:"The container's full ID, 64 hex digits: never its name, or a prefix of its ID."`
	Tail        int      `query:"tail" default:"200" minimum:"0" maximum:"10000" doc:"How many of the latest lines: with until, the latest before then."`
	Since       string   `query:"since" doc:"Only the lines from then: an RFC 3339 time, or a duration, such as 1h, for that long ago."`
	Until       string   `query:"until" doc:"Only the lines until then, as since: not earlier than since. Once it has passed, the stream doesn't follow."`
	Follow      bool     `query:"follow" default:"true" doc:"Streams the new lines too."`
	Stream      []string `query:"stream,explode" enum:"stdout,stderr" doc:"The streams, which may repeat; both when none is given."`
	Origin      string   `header:"Origin" doc:"The origin of the page that opens the stream, which browsers send. A stream opened from a page of another origin than the master's own, or one of MYLAB_ALLOWED_ORIGINS, is a 403 origin_not_allowed."`
	LastEventID string   `header:"Last-Event-ID" doc:"The ID of the last event that a reconnecting client got, a line's time: the stream resumes with the lines from then, of every tail. Lines of exactly that time may repeat; none is skipped."`
}

type containerDownloadInput struct {
	ProjectID   string   `path:"project_id" doc:"The project's ID."`
	ServerID    string   `path:"server_id" doc:"The ID of the container's server, of the project."`
	ContainerID string   `path:"container_id" doc:"The container's full ID, 64 hex digits: never its name, or a prefix of its ID."`
	Tail        string   `query:"tail" pattern:"^[0-9]{1,9}$" doc:"How many of the latest lines, with until the latest before then; all when it's not given."`
	Since       string   `query:"since" doc:"Only the lines from then: an RFC 3339 time, or a duration, such as 1h, for that long ago."`
	Until       string   `query:"until" doc:"Only the lines until then, as since: not earlier than since."`
	Stream      []string `query:"stream,explode" enum:"stdout,stderr" doc:"The streams, which may repeat; both when none is given."`
}

// containerErrors are why a container's logs don't start.
const containerErrors = "a 404 server_not_found or container_not_found, a 409 docker_error, as for a logging driver that " +
	"Docker can't read, a 503 that says why the server can't answer, worker_missing, worker_disconnected, " +
	"worker_outdated, worker_busy, docker_missing, docker_access_off or docker_unavailable, or a 504 worker_timeout"

// RegisterContainerLogs registers on a the logs of the containers of a
// bare-metal project's servers, which s streams. s is nil when a serves no
// requests, as for the OpenAPI document.
func RegisterContainerLogs(a *api.API, s *servicelogs.Service) {
	errs := []int{http.StatusNotFound, http.StatusConflict, http.StatusUnprocessableEntity, http.StatusTooManyRequests,
		http.StatusServiceUnavailable, http.StatusGatewayTimeout}
	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "stream-container-logs",
			Method:      http.MethodGet,
			Path:        ContainerLogsPath,
			Summary:     "Stream a container's logs",
			Description: "Streams the logs that Docker keeps of a container of a bare-metal project's server, running or " +
				"not, as server-sent events, from the server's own worker: the latest lines, and, unless follow is " +
				"false, the new ones as they come. The events, the masking and the limits are a Swarm service's logs', " +
				"as stream-service-logs describes them, but each line's task_id and node_id are empty, and there's no " +
				"warning but tail_truncated. Before the stream starts, the errors are problems: " + containerErrors + ".",
			Tags:   []string{"Containers"},
			Errors: errs,
		},
		Permission:  string(rbac.LogsRead),
		ClusterType: api.ClusterBareMetal,
	}, func(ctx context.Context, in *containerLogsInput) (*api.SSEOutput, error) {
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
		st, err := s.OpenContainer(ctx, in.ProjectID, in.ServerID, in.ContainerID, opts)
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
			OperationID: "download-container-logs",
			Method:      http.MethodGet,
			Path:        ContainerDownloadPath,
			Summary:     "Download a container's logs",
			Description: fmt.Sprintf("Downloads the logs that Docker keeps of a container of a bare-metal project's server "+
				"as text, a line each: `<ts> <stream> <text>`, masked as the stream's are. As a service's download, it "+
				"never follows, lasts %d minutes at most, stops at MYLAB_LOG_DOWNLOAD_MAX_BYTES with the line `[output "+
				"truncated: <limit> byte limit]`, and an error after the start ends it with the line `[mylab] failed: "+
				"<code>: <message>`. Before the start, the errors are %s.", int(servicelogs.MaxDownload.Minutes()), containerErrors),
			Tags:   []string{"Containers"},
			Errors: errs,
			Responses: map[string]*huma.Response{
				"200": {
					Description: "The logs, as an attachment named `<the ID's first 12 digits>-<time>.log`.",
					Content:     map[string]*huma.MediaType{"text/plain": {Schema: &huma.Schema{Type: huma.TypeString}}},
				},
			},
		},
		Permission:  string(rbac.LogsRead),
		ClusterType: api.ClusterBareMetal,
	}, func(ctx context.Context, in *containerDownloadInput) (*downloadOutput, error) {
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
		st, err := s.OpenContainer(ctx, in.ProjectID, in.ServerID, in.ContainerID, opts)
		if err != nil {
			return nil, err
		}
		// The worker accepted the ID, so it's 64 hex digits.
		name := in.ContainerID[:12] + "-" + time.Now().UTC().Format("20060102T150405Z") + ".log"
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
