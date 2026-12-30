// Package orchestrator is the seam between the master's services and a
// project's cluster (DESIGN §11): the operations that a cluster type
// implements, each for one project, which hand the output of what they
// run to the caller as it comes. Swarm, for cluster_type = swarm, routes
// each cluster-wide command to a connected worker of a manager of the
// project's swarm (DESIGN §9.5).
//
// Its operations are deploy (DEP-05) and remove (DEP-06); the other
// operations of DESIGN §11 come with MON-02, LOG-01 and SES-02. Kubernetes,
// for cluster_type = kubernetes, routes each k8s.* command to any connected
// worker of the project that advertises it (K8S-03).
package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"

	"github.com/analitika-tech/mylab/internal/master/apperr"
	"github.com/analitika-tech/mylab/internal/master/projects"
	"github.com/analitika-tech/mylab/internal/platform/redact"
	"github.com/analitika-tech/mylab/protocol"
)

// The codes of an operation's failures, which a deployment's output's
// last line names: [mylab] failed: <code>: <message>.
const (
	CodeClusterUnavailable = "cluster_unavailable"
	CodeWorkerDisconnected = "worker_disconnected"
	CodeTimeout            = "timeout"
	CodeNotManager         = "not_manager"
	CodeDockerUnavailable  = "docker_unavailable"
	CodeDockerError        = "docker_error"
)

// ErrClusterUnavailable is a project whose cluster no suitable worker
// reaches: none of its managers' workers is connected with control
// available. Nothing stored is ever used instead.
var ErrClusterUnavailable = apperr.New(apperr.Unavailable, CodeClusterUnavailable,
	"no worker of a manager of the project's cluster is connected, with control available: start the worker of a "+
		"server whose cluster role is manager")

// Failure is how an operation failed once it had started: a code of this
// package's, and a message for people.
type Failure struct {
	Code    string
	Message string
}

func (f *Failure) Error() string {
	return f.Code + ": " + f.Message
}

// Target is the worker that an operation runs on.
type Target struct {
	WorkerID   string
	ServerID   string
	ServerName string
}

// Run is what an operation tells its caller as it runs.
type Run struct {
	// Dispatched is called when the command is sent to a worker, and
	// again for another worker, when a retry moves it.
	Dispatched func(Target)
	// Output gets the command's output, as it comes.
	Output io.Writer
}

// Result is how an operation ended: a deploy's command's exit code, what
// a removal removed, and a refresh's digests.
type Result struct {
	ExitCode int
	Removed  protocol.Removed
	// Refreshed is a refresh's end (DEP-07).
	Refreshed protocol.RefreshServiceEnd
	// Applied is a resource's deploy's end, and KubeRemoved its removal's
	// (K8S-06).
	Applied     protocol.KubeApplyEnd
	KubeRemoved protocol.KubeRemoveEnd
	// KubeRefreshed is a workload's refresh's end (K8S-09).
	KubeRefreshed protocol.KubeRefreshEnd
	// Restarted is a service's restart's end, and KubeRestarted a
	// workload's (DEP-12).
	Restarted     protocol.RestartServiceEnd
	KubeRestarted protocol.KubeRestartEnd
}

// Orchestrator is a cluster type's implementation of the seam.
type Orchestrator interface {
	// Available returns ErrClusterUnavailable unless an operation could
	// start now on the project's cluster.
	Available(ctx context.Context, projectID string) error
	// Deploy runs a deploy's request, which the deploy planner encoded,
	// on the project's cluster, until it ends or ctx is done: ctx's
	// deadline is the deploy's timeout, which the worker gets too. It
	// returns the command's exit code, or a *Failure, or ctx's cause.
	Deploy(ctx context.Context, projectID string, payload json.RawMessage, run Run) (Result, error)
	// Remove removes the stack with the name from the project's cluster,
	// its services, networks, configs and secrets, until they're gone or
	// ctx is done, whose deadline is the removal's timeout. It returns
	// what it removed, or a *Failure, or ctx's cause.
	Remove(ctx context.Context, projectID, stack string, run Run) (Result, error)
	// RefreshAvailable returns ErrClusterUnavailable unless a refresh
	// could start now on the project's cluster: a worker that may run it
	// is connected, and serves swarm.refresh_service (DEP-07).
	RefreshAvailable(ctx context.Context, projectID string) error
	// Refresh runs a refresh's request, swarm.refresh_service's, encoded,
	// on the project's cluster, until it ends or ctx is done, whose
	// deadline is its timeout: it updates one service to the image that
	// its tag names now. It returns the command's end, or a *Failure, or
	// ctx's cause. A worker that doesn't serve the command isn't a
	// candidate.
	Refresh(ctx context.Context, projectID string, payload json.RawMessage, run Run) (Result, error)
	// RestartAvailable returns ErrClusterUnavailable unless a restart
	// could start now on the project's cluster: a worker that may run it
	// is connected, and serves swarm.restart_service (DEP-12).
	RestartAvailable(ctx context.Context, projectID string) error
	// Restart runs a restart's request, swarm.restart_service's, encoded,
	// on the project's cluster, as Refresh does: it starts one service's
	// tasks again. A worker that doesn't serve the command isn't a
	// candidate.
	Restart(ctx context.Context, projectID string, payload json.RawMessage, run Run) (Result, error)
	// Preview asks a manager's worker what a deploy of a preview's
	// request, swarm.preview_stack's, encoded, would do to the project's
	// cluster, which it changes nothing of (DEP-09).
	Preview(ctx context.Context, projectID string, payload json.RawMessage) (protocol.StackPreview, error)
	// Monitor is its read-only operations (MON-02).
	Monitor
	// Sessions are its container sessions (SES-02).
	Sessions
	// Logs streams a service's log lines, masked with set (LOG-01).
	Logs(ctx context.Context, projectID, serviceID string, opts LogOptions, set *redact.Set, started func(),
		each func([]LogLine) error) (LogTotals, error)
}

// Orchestrators picks a project's orchestrator by its cluster type.
type Orchestrators struct {
	byType map[projects.ClusterType]Orchestrator
}

// New returns the orchestrators of the cluster types: swarm's, and
// another's that With adds.
func New(swarm Orchestrator) *Orchestrators {
	return &Orchestrators{byType: map[projects.ClusterType]Orchestrator{projects.Swarm: swarm}}
}

// With adds the orchestrator of the cluster type, such as Kubernetes'
// (K8S-03), and returns o.
func (o *Orchestrators) With(clusterType projects.ClusterType, orc Orchestrator) *Orchestrators {
	o.byType[clusterType] = orc
	return o
}

// For returns the orchestrator of the cluster type. Without Kubernetes'
// (K8S-03), a Kubernetes project's is a 503 cluster_unavailable, which says
// that its cluster isn't supported yet (K8S-01). A type without a cluster
// has none: ErrNoCluster.
func (o *Orchestrators) For(clusterType projects.ClusterType) (Orchestrator, error) {
	orc, ok := o.byType[clusterType]
	switch {
	case ok:
		return orc, nil
	case clusterType == projects.Kubernetes:
		return nil, ErrKubernetesUnsupported
	case slices.Contains(projects.ClusterTypes, clusterType) && !clusterType.HasCluster():
		return nil, ErrNoCluster(clusterType)
	}
	return nil, fmt.Errorf("orchestrator: no orchestrator for the cluster type %q", clusterType)
}

// ErrNoCluster is the refusal of a cluster's operation in a project of the
// type, which has no cluster (P44): 422 cluster_type_mismatch, as an
// endpoint of another type answers. The operations that serve both types of
// cluster, such as the cluster's health, declare no x-cluster-type, so that
// this refuses them.
func ErrNoCluster(clusterType projects.ClusterType) error {
	return apperr.New(apperr.Validation, "cluster_type_mismatch",
		fmt.Sprintf("the project's type is %s, which has no cluster", clusterType)).
		WithDetails(apperr.Detail{Location: "path.project_id", Message: "is a " + string(clusterType) + " project, without a cluster"})
}

// ErrKubernetesUnsupported is a Kubernetes project's cluster, asked for an
// operation of a Swarm's that it has no counterpart of yet (K8S-01), or with
// no Kubernetes orchestrator: 503.
var ErrKubernetesUnsupported = apperr.New(apperr.Unavailable, CodeClusterUnavailable,
	"the project's cluster is a Kubernetes cluster, which this operation of a Swarm's doesn't serve")

// AsFailure returns err's Failure, if it has one.
func AsFailure(err error) (*Failure, bool) {
	var f *Failure
	ok := errors.As(err, &f)
	return f, ok
}
