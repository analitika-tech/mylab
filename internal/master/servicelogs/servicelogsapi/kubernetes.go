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
	"github.com/analitika-tech/mylab/protocol"
)

// The paths of a Kubernetes project's logs (K8S-08).
const (
	PodLogsPath      = api.ProjectPath + "/cluster/namespaces/{namespace}/pods/{pod}/logs"
	PodDownloadPath  = PodLogsPath + "/download"
	WorkloadLogsPath = api.ProjectPath + "/cluster/namespaces/{namespace}/workloads/{kind}/{name}/logs"
)

type podLogsInput struct {
	ProjectID   string `path:"project_id" doc:"The project's ID."`
	Namespace   string `path:"namespace" doc:"The pod's namespace."`
	Pod         string `path:"pod" doc:"The pod's name."`
	Container   string `query:"container" doc:"The container's name, which a pod of several containers needs: without it, such a pod is a 422 container_required, whose details name its containers."`
	Tail        int    `query:"tail" default:"200" minimum:"0" maximum:"10000" doc:"How many of the latest lines."`
	Since       string `query:"since" doc:"Only the lines from then: an RFC 3339 time, or a duration, such as 1h, for that long ago."`
	Follow      bool   `query:"follow" default:"true" doc:"Streams the new lines too. ?format=text never follows."`
	Timestamps  bool   `query:"timestamps" doc:"Starts each line of ?format=text's text with its time, as the API server gives it. The events' lines always have their ts."`
	Previous    bool   `query:"previous" doc:"The previous container's log: the one that ended, as in a crash loop, which the kubelet keeps until the next restart."`
	Format      string `query:"format" enum:"text" doc:"text returns the latest lines as plain text, as the download writes them, in place of the stream, and never follows."`
	Origin      string `header:"Origin" doc:"The origin of the page that opens the stream, which browsers send. A stream opened from a page of another origin than the master's own, or one of MYLAB_ALLOWED_ORIGINS, is a 403 origin_not_allowed."`
	LastEventID string `header:"Last-Event-ID" doc:"The ID of the last event that a reconnecting client got, a line's time: the stream resumes with the lines from then, of every tail. Lines of exactly that time may repeat; none is skipped."`
}

type podDownloadInput struct {
	ProjectID  string `path:"project_id" doc:"The project's ID."`
	Namespace  string `path:"namespace" doc:"The pod's namespace."`
	Pod        string `path:"pod" doc:"The pod's name."`
	Container  string `query:"container" doc:"The container's name, which a pod of several containers needs, as for the stream."`
	Tail       string `query:"tail" pattern:"^[0-9]{1,9}$" doc:"How many of the latest lines; all that the cluster keeps when it's not given."`
	Since      string `query:"since" doc:"Only the lines from then: an RFC 3339 time, or a duration, such as 1h, for that long ago."`
	Timestamps bool   `query:"timestamps" doc:"Starts each line with its time, as the API server gives it."`
	Previous   bool   `query:"previous" doc:"The previous container's log, as for the stream."`
}

type workloadLogsInput struct {
	ProjectID   string `path:"project_id" doc:"The project's ID."`
	Namespace   string `path:"namespace" doc:"The workload's namespace."`
	Kind        string `path:"kind" enum:"deployment,statefulset,daemonset,replicaset,job,cronjob" doc:"The workload's kind, in lower case."`
	Name        string `path:"name" doc:"The workload's name."`
	Container   string `query:"container" doc:"Only this container's lines, of the pods that have it, an init container's too; every app container's when it's not given."`
	Tail        int    `query:"tail" default:"200" minimum:"0" maximum:"10000" doc:"How many of each container's latest lines."`
	Since       string `query:"since" doc:"Only the lines from then: an RFC 3339 time, or a duration, such as 1h, for that long ago."`
	Follow      bool   `query:"follow" default:"true" doc:"Streams the new lines too, and those of the pods that start."`
	Timestamps  bool   `query:"timestamps" doc:"Starts each line of ?format=text's text with its time. The events' lines always have their ts."`
	Format      string `query:"format" enum:"text" doc:"text returns the latest lines as plain text, a line each, <pod>/<container> <text>, in place of the stream, and never follows."`
	Origin      string `header:"Origin" doc:"The origin of the page that opens the stream, which browsers send, as for a pod's logs."`
	LastEventID string `header:"Last-Event-ID" doc:"The ID of the last event that a reconnecting client got, a line's time: the stream resumes with the lines from then."`
}

// kubeLogsDoc describes a Kubernetes stream, of a pod's container or of a
// workload's pods.
func kubeLogsDoc(what string) string {
	return fmt.Sprintf("Streams %s as server-sent events, as a service's logs stream: the same events, limits, "+
		"masking with the project's secrets and the platform's, origin check and errors, through any worker of the "+
		"project with Kubernetes credentials, which reads them from the API server; nothing is stored. Each line "+
		"has its pod and container, and the stream is combined: Kubernetes keeps a container's stdout and stderr "+
		"as one log. The response starts once the worker accepted the stream: until then, a pod or workload that "+
		"the cluster hasn't is a 404 not_found, no worker with credentials a 503 cluster_unavailable. A user may "+
		"have %d log streams open at once, live and downloads together. ?format=text answers the latest lines as "+
		"plain text, and never follows.", what, servicelogs.MaxPerUser)
}

// RegisterKubernetesLogs registers a Kubernetes project's logs (K8S-08).
func RegisterKubernetesLogs(a *api.API, s *servicelogs.Service) {
	errs := []int{http.StatusNotFound, http.StatusUnprocessableEntity, http.StatusTooManyRequests,
		http.StatusServiceUnavailable, http.StatusGatewayTimeout}

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "stream-pod-logs",
			Method:      http.MethodGet,
			Path:        PodLogsPath,
			Summary:     "Stream a pod's container's logs",
			Description: kubeLogsDoc("a pod's container's logs") + " A pod of several containers needs container: " +
				"without it, it's a 422 container_required, whose details name the containers. previous reads the " +
				"previous container's log, as after a crash.",
			Tags:   []string{"Cluster"},
			Errors: errs,
		},
		Permission:  string(rbac.LogsRead),
		ClusterType: api.ClusterKubernetes,
		Text:        "the latest lines, a line each, `[<ts> ]<pod>/<container> <text>`, for ?format=text.",
	}, func(ctx context.Context, in *podLogsInput) (*api.SSEOutput, error) {
		opts, err := kubeOptions(in.Since, in.Format, in.Origin, in.LastEventID, in.Tail, in.Follow, s)
		if err != nil {
			return nil, err
		}
		opts.Previous = in.Previous
		st, err := s.OpenPod(ctx, in.ProjectID, in.Namespace, in.Pod, in.Container, opts)
		if err != nil {
			return nil, err
		}
		return kubeOutput(st, in.Format, in.Timestamps, s), nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "download-pod-logs",
			Method:      http.MethodGet,
			Path:        PodDownloadPath,
			Summary:     "Download a pod's container's logs",
			Description: fmt.Sprintf("Downloads a pod's container's logs as text, everything that the cluster "+
				"keeps for it unless tail or since says otherwise, a line each: `[<ts> ]<pod>/<container> <text>`, "+
				"masked as the stream's are, as a service's download: it never follows, lasts %d minutes at most, "+
				"stops at MYLAB_LOG_DOWNLOAD_MAX_BYTES with the line `[output truncated: <limit> byte limit]`, and "+
				"an error after the start ends it with the line `[mylab] failed: <code>: <message>`. Before the "+
				"start, the errors are the stream's, container_required too.", int(servicelogs.MaxDownload.Minutes())),
			Tags:   []string{"Cluster"},
			Errors: errs,
			Responses: map[string]*huma.Response{
				"200": {
					Description: "The logs, as an attachment named `<pod>-<container>-<time>.log`.",
					Content:     map[string]*huma.MediaType{"text/plain": {Schema: &huma.Schema{Type: huma.TypeString}}},
				},
			},
		},
		Permission:  string(rbac.LogsRead),
		ClusterType: api.ClusterKubernetes,
	}, func(ctx context.Context, in *podDownloadInput) (*downloadOutput, error) {
		var opts servicelogs.Options
		var err error
		if opts.Since, err = timeOf("since", in.Since, time.Now()); err != nil {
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
		opts.Previous = in.Previous
		st, err := s.OpenPod(ctx, in.ProjectID, in.Namespace, in.Pod, in.Container, opts)
		if err != nil {
			return nil, err
		}
		name := in.Pod + "-" + st.Container + "-" + time.Now().UTC().Format("20060102T150405Z") + ".log"
		return &downloadOutput{
			ContentType:        "text/plain; charset=utf-8",
			ContentDisposition: `attachment; filename="` + name + `"`,
			CacheControl:       "no-store",
			AccelBuffering:     "no",
			Body: func(hctx huma.Context) {
				defer st.Close()
				serveDownload(hctx, st, s.DownloadMaxBytes, in.Timestamps)
			},
		}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "stream-workload-logs",
			Method:      http.MethodGet,
			Path:        WorkloadLogsPath,
			Summary:     "Stream a workload's logs",
			Description: kubeLogsDoc("the logs of every pod of a workload, a Deployment's, StatefulSet's, "+
				"DaemonSet's, ReplicaSet's, Job's or CronJob's,") + fmt.Sprintf(" Every app container's, or the one "+
				"named, which may be an init container: a name that neither a pod nor the workload's pod template has "+
				"is a 422 validation_failed. Following, the pods that start are picked up as the worker's pod cache "+
				"sees them, at most %d pods. A pod whose log can't be read, as one that went, is left out; the others "+
				"go on.",
				protocol.MaxWorkloadLogPods),
			Tags:   []string{"Cluster"},
			Errors: errs,
		},
		Permission:  string(rbac.LogsRead),
		ClusterType: api.ClusterKubernetes,
		Text:        "the latest lines, a line each, `[<ts> ]<pod>/<container> <text>`, for ?format=text.",
	}, func(ctx context.Context, in *workloadLogsInput) (*api.SSEOutput, error) {
		opts, err := kubeOptions(in.Since, in.Format, in.Origin, in.LastEventID, in.Tail, in.Follow, s)
		if err != nil {
			return nil, err
		}
		st, err := s.OpenWorkload(ctx, in.ProjectID, in.Namespace, in.Kind, in.Name, in.Container, opts)
		if err != nil {
			return nil, err
		}
		return kubeOutput(st, in.Format, in.Timestamps, s), nil
	})
}

// kubeOptions returns a Kubernetes stream's options of the query, as a
// service's stream takes them: a live stream checks the Origin, and
// resumes from the time of Last-Event-ID, of every tail; ?format=text
// never follows.
func kubeOptions(since, format, origin, lastEventID string, tail int, follow bool,
	s *servicelogs.Service) (servicelogs.Options, error) {
	live := format == ""
	if live {
		if err := s.Streams.CheckOrigin(origin); err != nil {
			return servicelogs.Options{}, err
		}
	}
	opts, err := optionsOf(since, "", nil, time.Now())
	if err != nil {
		return opts, err
	}
	opts.Tail, opts.Follow, opts.Live = &tail, follow && live, live
	if t, err := time.Parse(time.RFC3339Nano, lastEventID); live && lastEventID != "" && err == nil {
		t = t.UTC()
		opts.Since, opts.Tail = &t, nil
	}
	return opts, nil
}

// kubeOutput serves a Kubernetes stream: as events, or, for ?format=text,
// as text.
func kubeOutput(st *servicelogs.Stream, format string, timestamps bool, s *servicelogs.Service) *api.SSEOutput {
	if format == "text" {
		return &api.SSEOutput{Body: func(hctx huma.Context) {
			defer st.Close()
			hctx.SetHeader("Content-Type", "text/plain; charset=utf-8")
			hctx.SetHeader("Cache-Control", "no-store")
			serveDownload(hctx, st, s.DownloadMaxBytes, timestamps)
		}}
	}
	return api.ServeSSE(func(ctx context.Context, sse *api.SSE) error {
		defer st.Close()
		st.Guard.Watch(ctx, sse.Close)
		return serveLive(ctx, sse, st)
	})
}
