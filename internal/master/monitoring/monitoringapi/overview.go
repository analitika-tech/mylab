package monitoringapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/analitika-tech/mylab/internal/master/api"
	"github.com/analitika-tech/mylab/internal/master/gateway"
	"github.com/analitika-tech/mylab/internal/master/monitoring"
	"github.com/analitika-tech/mylab/internal/master/projects"
	"github.com/analitika-tech/mylab/internal/master/rbac"
	"github.com/analitika-tech/mylab/internal/master/request"
	"github.com/analitika-tech/mylab/internal/master/streams"
	"github.com/analitika-tech/mylab/internal/master/workers/workersapi"
)

// OverviewPath is the path of a project's overview stream.
const OverviewPath = api.ProjectPath + "/monitoring"

// SnapshotCluster is the cluster's part of a snapshot.
type SnapshotCluster struct {
	Status string         `json:"status" enum:"available,unavailable"`
	Error  *SnapshotError `json:"error" doc:"Why it's unavailable; null when it's available."`
	Health *ClusterHealth `json:"health" doc:"Its health; null when it's unavailable."`
}

// SnapshotError is why the cluster is unavailable: a 503's or a 504's code
// and message.
type SnapshotError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// AttentionService is a service that needs attention.
type AttentionService struct {
	ID     string         `json:"id"`
	Name   string         `json:"name"`
	Stack  *string        `json:"stack"`
	Health string         `json:"health"`
	Update *ClusterUpdate `json:"update"`
}

// SnapshotWorker is a worker of the project.
type SnapshotWorker struct {
	ID        string             `json:"id"`
	Server    *Ref               `json:"server"`
	Connected bool               `json:"connected"`
	Vitals    *workersapi.Vitals `json:"vitals" doc:"Its latest report, or null."`
}

// SnapshotCapacity is the connected workers' that have reported.
type SnapshotCapacity struct {
	CPUCores    int    `json:"cpu_cores"`
	MemoryTotal uint64 `json:"memory_total"`
	MemoryUsed  uint64 `json:"memory_used"`
}

// Snapshot is the data of a Swarm project's snapshot event: its overview.
type Snapshot struct {
	ClusterType     string             `json:"cluster_type"`
	ObservedAt      time.Time          `json:"observed_at"`
	IntervalMS      int64              `json:"interval_ms"`
	Cluster         SnapshotCluster    `json:"cluster"`
	Services        map[string]int     `json:"services"`
	Stacks          map[string]int     `json:"stacks"`
	Attention       []AttentionService `json:"attention"`
	AttentionTotal  *int               `json:"attention_total"`
	Workers         []SnapshotWorker   `json:"workers" doc:"The workers of the cluster's servers: a database server's, which is in no cluster, isn't one."`
	Capacity        *SnapshotCapacity  `json:"capacity"`
	DatabaseWorkers []SnapshotWorker   `json:"database_workers" doc:"The workers of the project's database servers, which are in no cluster, and not in capacity."`
}

// KubeSnapshotCluster is a Kubernetes cluster's part of a snapshot.
type KubeSnapshotCluster struct {
	Status string         `json:"status" enum:"available,unavailable"`
	Error  *SnapshotError `json:"error"`
	Health *KubeCluster   `json:"health"`
}

// KubeSnapshotNode is a node of a Kubernetes snapshot, with its worker's
// vitals.
type KubeSnapshotNode struct {
	KubeNode
	Vitals *workersapi.Vitals `json:"vitals" doc:"Its worker's latest report, or null."`
}

// KubeSnapshot is the data of a Kubernetes project's snapshot event
// (K8S-07): its cluster's health, its nodes with their workers' vitals and
// metrics-server's figures, and every namespace with its counts, from the
// workers' caches; never a Swarm snapshot's fields.
type KubeSnapshot struct {
	ClusterType     string              `json:"cluster_type"`
	ObservedAt      time.Time           `json:"observed_at"`
	IntervalMS      int64               `json:"interval_ms"`
	Cluster         KubeSnapshotCluster `json:"cluster"`
	Nodes           []KubeSnapshotNode  `json:"nodes"`
	MetricsError    *string             `json:"metrics_error"`
	Namespaces      []KubeNamespace     `json:"namespaces"`
	Workers         []SnapshotWorker    `json:"workers" doc:"The workers of the cluster's servers: a database server's, which is in no cluster, isn't one."`
	Capacity        *SnapshotCapacity   `json:"capacity"`
	DatabaseWorkers []SnapshotWorker    `json:"database_workers" doc:"The workers of the project's database servers, which are in no cluster, and not in capacity."`
}

// ServersSnapshot is the data of the snapshot event of a project of a type
// without a cluster, bare-metal or database (P44): its servers' workers.
type ServersSnapshot struct {
	ClusterType string            `json:"cluster_type"`
	ObservedAt  time.Time         `json:"observed_at"`
	IntervalMS  int64             `json:"interval_ms"`
	Workers     []SnapshotWorker  `json:"workers" doc:"The workers of the project's servers."`
	Capacity    *SnapshotCapacity `json:"capacity"`
}

// SnapshotView is a snapshot of any cluster type: one of its fields.
type SnapshotView struct {
	Swarm   *Snapshot
	Kube    *KubeSnapshot
	Servers *ServersSnapshot
}

// MarshalJSON marshals the snapshot that it holds.
func (v SnapshotView) MarshalJSON() ([]byte, error) {
	switch {
	case v.Kube != nil:
		return json.Marshal(v.Kube)
	case v.Servers != nil:
		return json.Marshal(v.Servers)
	}
	return json.Marshal(v.Swarm)
}

// dropWorkers leaves the workers and the capacity out, for a subscriber
// who doesn't hold workers.read.
func (v SnapshotView) dropWorkers() {
	switch {
	case v.Kube != nil:
		v.Kube.Workers, v.Kube.Capacity, v.Kube.DatabaseWorkers = nil, nil, nil
		for i := range v.Kube.Nodes {
			v.Kube.Nodes[i].Vitals = nil
		}
	case v.Servers != nil:
		v.Servers.Workers, v.Servers.Capacity = nil, nil
	default:
		v.Swarm.Workers, v.Swarm.Capacity, v.Swarm.DatabaseWorkers = nil, nil, nil
	}
}

// SnapshotOf returns the API's form of an overview, of its cluster type, at
// the time now.
func SnapshotOf(ov monitoring.Overview, now time.Time) SnapshotView {
	switch ov.ClusterType {
	case projects.Kubernetes:
		return SnapshotView{Kube: new(kubeSnapshotOf(ov, now))}
	case projects.BareMetal, projects.Database:
		out := ServersSnapshot{ClusterType: string(ov.ClusterType), ObservedAt: ov.ObservedAt.UTC(),
			IntervalMS: ov.Interval.Milliseconds(), Workers: workersOf(ov.Workers, now), Capacity: capacityOf(ov.Capacity)}
		return SnapshotView{Servers: &out}
	}
	return SnapshotView{Swarm: new(swarmSnapshotOf(ov, now))}
}

// vitalsOf returns the API's form of a worker's vitals, at the time now.
func vitalsOf(v *gateway.Vitals, now time.Time) *workersapi.Vitals {
	if v == nil {
		return nil
	}
	return &workersapi.Vitals{TelemetryReport: v.Report, ReceivedAt: v.ReceivedAt.UTC(), AgeMS: now.Sub(v.ReceivedAt).Milliseconds()}
}

// workersOf returns the API's form of an overview's workers.
func workersOf(ws []monitoring.OverviewWorker, now time.Time) []SnapshotWorker {
	out := make([]SnapshotWorker, len(ws))
	for i, w := range ws {
		out[i] = SnapshotWorker{ID: w.ID, Server: refOf(w.Server), Connected: w.Connected, Vitals: vitalsOf(w.Vitals, now)}
	}
	return out
}

// capacityOf returns the API's form of an overview's capacity.
func capacityOf(c monitoring.Capacity) *SnapshotCapacity {
	return &SnapshotCapacity{CPUCores: c.CPUCores, MemoryTotal: c.MemoryTotal, MemoryUsed: c.MemoryUsed}
}

// kubeSnapshotOf returns the API's form of a Kubernetes project's overview.
func kubeSnapshotOf(ov monitoring.Overview, now time.Time) KubeSnapshot {
	out := KubeSnapshot{ClusterType: string(projects.Kubernetes), ObservedAt: ov.ObservedAt.UTC(),
		IntervalMS: ov.Interval.Milliseconds(), Cluster: KubeSnapshotCluster{Status: "unavailable"}}
	if k := ov.Kube; ov.Cluster.Available && k != nil {
		out.Cluster.Status = "available"
		out.Cluster.Health = new(KubeClusterOf(k.Health))
		out.Nodes = make([]KubeSnapshotNode, len(k.Nodes.Items))
		for i, n := range k.Nodes.Items {
			out.Nodes[i] = KubeSnapshotNode{KubeNode: KubeNodeOf(n), Vitals: vitalsOf(n.Vitals, now)}
		}
		out.MetricsError = orNil(k.Nodes.MetricsError)
		out.Namespaces = make([]KubeNamespace, len(k.Namespaces.Items))
		for i, n := range k.Namespaces.Items {
			out.Namespaces[i] = KubeNamespaceOf(n)
		}
	} else {
		out.Cluster.Error = &SnapshotError{Code: ov.Cluster.Code, Message: ov.Cluster.Message}
	}
	out.Workers, out.Capacity = workersOf(ov.Workers, now), capacityOf(ov.Capacity)
	out.DatabaseWorkers = workersOf(ov.DatabaseWorkers, now)
	return out
}

// swarmSnapshotOf returns the API's form of a Swarm project's overview.
func swarmSnapshotOf(ov monitoring.Overview, now time.Time) Snapshot {
	out := Snapshot{ClusterType: string(projects.Swarm), ObservedAt: ov.ObservedAt.UTC(), IntervalMS: ov.Interval.Milliseconds(),
		Cluster: SnapshotCluster{Status: "unavailable"}}
	if c := ov.Cluster; c.Available {
		out.Cluster.Status = "available"
		h := HealthOf(*c.Health)
		out.Cluster.Health = &h
		out.Services, out.Stacks = counts(ov.Services), counts(ov.Stacks)
		out.Attention = make([]AttentionService, len(ov.Attention))
		for i, svc := range ov.Attention {
			s := ServiceOf(svc, monitoring.ServiceHealth(svc))
			out.Attention[i] = AttentionService{ID: s.ID, Name: s.Name, Stack: s.Stack, Health: s.Health, Update: s.Update}
		}
		out.AttentionTotal = &ov.AttentionTotal
	} else {
		out.Cluster.Error = &SnapshotError{Code: c.Code, Message: c.Message}
	}
	out.Workers, out.Capacity = workersOf(ov.Workers, now), capacityOf(ov.Capacity)
	out.DatabaseWorkers = workersOf(ov.DatabaseWorkers, now)
	return out
}

func counts(m map[monitoring.Health]int) map[string]int {
	out := make(map[string]int, len(m))
	for h, n := range m {
		out[string(h)] = n
	}
	return out
}

type overviewInput struct {
	ProjectID string `path:"project_id" doc:"The project's ID."`
	Origin    string `header:"Origin" doc:"The origin of the page that opens the stream, which browsers send. A stream opened from a page of another origin than the master's own, or one of MYLAB_ALLOWED_ORIGINS, is a 403 origin_not_allowed."`
}

// overviewDoc describes the overview stream.
var overviewDoc = fmt.Sprintf("Streams the project's overview as server-sent events: a snapshot every %d seconds, "+
	"which one poller per project builds for every subscriber. A new stream gets the latest snapshot at once, when it's "+
	"younger than an interval, and the next one otherwise.\n\n"+
	"snapshot, whose ID is a sequence number, with the data of the project's cluster type, which its cluster_type says. "+
	"A Swarm project's is {cluster_type: swarm, observed_at, interval_ms, cluster, services, stacks, "+
	"attention, attention_total, workers, capacity, database_workers}: cluster is {status: available | unavailable, error: {code, "+
	"message} | null, health}, health as GET …/cluster answers it, or null; services and stacks count them by health; "+
	"attention lists up to %d services that are down or degraded, or whose update is paused or rolled back, of "+
	"attention_total; workers are the project's, each with its server, whether it's connected, and its latest vitals, or "+
	"null; capacity sums the cores and the memory of the connected workers that have reported; database_workers are, as "+
	"workers, those of the project's database servers, which are in no cluster, and not in capacity. When the cluster can't "+
	"answer, as GET …/cluster would answer 503 or 504, the snapshot is unavailable, with the error's code and message, "+
	"and its cluster's sections null: it never repeats what an earlier snapshot said. workers, capacity and database_workers, which come "+
	"from the workers' connections, are still sent, unless you don't hold workers.read in the project: then they're "+
	"null. Last-Event-ID is ignored: each snapshot replaces the one before.\n\n"+
	"A Kubernetes project's (K8S-07) is {cluster_type: kubernetes, observed_at, interval_ms, cluster, nodes, "+
	"metrics_error, namespaces, workers, capacity, database_workers}, from its workers' watch-based caches, without a list of the cluster: "+
	"cluster is {status, error, health}, health as GET …/cluster answers it; nodes as GET …/cluster/nodes answers "+
	"them, each with its worker's vitals, or null; namespaces as GET …/cluster/namespaces answers them, with their "+
	"counts; nodes, metrics_error and namespaces are null when the cluster is unavailable. It never has a Swarm "+
	"snapshot's fields, nor a Swarm snapshot a Kubernetes one's. Without workers.read, the nodes' vitals are null too.\n\n"+
	"A project's of a type without a cluster is {cluster_type: bare-metal | database, observed_at, interval_ms, workers, "+
	"capacity}: the workers of all its servers, and their capacity, as above.\n\n"+
	"closed, with the data {\"reason\": %q | %q | %q | %q}, and no ID: the stream ends early, because your session "+
	"ended, or you're no longer active, you no longer hold monitoring.read in the project, the project was deleted, "+
	"or the master shuts down. A stream from a page whose Origin is neither the master's own nor one of "+
	"MYLAB_ALLOWED_ORIGINS is a 403 origin_not_allowed, and one beyond the %d that you may have open at once a 429 "+
	"stream_limit_reached.", int(monitoring.OverviewEvery.Seconds()), monitoring.AttentionMax, streams.SessionEnded,
	streams.PermissionRevoked, streams.ProjectDeleted, api.ShuttingDown, streams.MaxPerUser)

// RegisterOverview registers on a the overview stream, whose pollers ov
// are, and which guards guard, sending workers and capacity to those whom
// roles say hold workers.read. They're nil when a serves no requests, as
// for the OpenAPI document.
func RegisterOverview(a *api.API, ov *monitoring.Overviews, guards *streams.Service, roles *rbac.Service) {
	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "stream-project-overview",
			Method:      http.MethodGet,
			Path:        OverviewPath,
			Summary:     "Stream a project's overview",
			Description: overviewDoc,
			Tags:        []string{"Cluster"},
			Errors:      []int{http.StatusNotFound, http.StatusTooManyRequests},
		},
		Permission: string(rbac.MonitoringRead),
	}, func(ctx context.Context, in *overviewInput) (*api.SSEOutput, error) {
		if err := guards.CheckOrigin(in.Origin); err != nil {
			return nil, err
		}
		sub, err := ov.Subscribe(ctx, in.ProjectID)
		if err != nil {
			return nil, err
		}
		g, err := guards.Open(ctx, in.ProjectID, rbac.MonitoringRead)
		if err != nil {
			sub.Close()
			return nil, err
		}
		principal := request.FromContext(ctx).Principal
		return api.ServeSSE(func(ctx context.Context, sse *api.SSE) error {
			defer sub.Close()
			defer g.Close()
			g.Watch(ctx, sse.Close)
			var seq int64
			for {
				select {
				case <-ctx.Done():
					return nil
				case snap := <-sub.C:
					seq++
					body := SnapshotOf(snap, time.Now())
					// Checked on each send, without an audit event.
					if ok, err := roles.HoldsAs(ctx, principal, rbac.WorkersRead, in.ProjectID); err != nil || !ok {
						body.dropWorkers()
					}
					if err := sse.Send(strconv.FormatInt(seq, 10), "snapshot", body); err != nil {
						return err
					}
				}
			}
		}), nil
	})
}
