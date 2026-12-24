package protocol

// RestartService starts a stack's service's tasks again, as docker service
// update --force does (DEP-12): it adds one to the service's
// TaskTemplate.ForceUpdate, and changes nothing else of its spec, so that
// Swarm replaces its tasks as its update_config says, their order,
// parallelism and delay, and streams the update's progress and its tasks'
// states until it has rolled. Its items are a deploy's. A slot whose new
// tasks keep failing ends it with rollout_failed, as a deploy (DEP-10); an
// update that pauses or rolls back is docker_error.
var RestartService = Streaming[RestartServiceRequest, DeployOutput, RestartServiceEnd]{Name: CmdSwarmRestartService}

// RestartServiceRequest is the request of swarm.restart_service.
type RestartServiceRequest struct {
	// ServiceID names the service by its ID, 25 lower-case letters and
	// digits, which the master resolved from its exact name.
	ServiceID string `json:"service_id"`
}

// RestartServiceEnd is the end of swarm.restart_service.
type RestartServiceEnd struct {
	// ForceUpdate is the service's TaskTemplate.ForceUpdate after the
	// restart.
	ForceUpdate uint64 `json:"force_update"`
}

// AnnotationRestartedAt is the pod template's annotation whose change
// restarts a workload's pods, as kubectl rollout restart sets it.
const AnnotationRestartedAt = "kubectl.kubernetes.io/restartedAt"

// FieldManagerRestart is the field manager of a restart's server-side
// apply (DEP-12), which owns the pod template's AnnotationRestartedAt: a
// deploy, as FieldManager, never sets it, so the next deploy keeps it.
const FieldManagerRestart = "mylab-restart"

// KubeRestartRequest asks for a restart of a resource's Deployment,
// StatefulSet or DaemonSet, as kubectl rollout restart does it: its pod
// template's AnnotationRestartedAt set to the time, by server-side apply
// as FieldManagerRestart, then the rollout, as a deploy's, within the
// request's deadline. The workload's label mylab.resource_id must name
// ResourceID: else not_found, as for a workload that the cluster hasn't.
type KubeRestartRequest struct {
	ProjectID  string `json:"project_id"`
	ResourceID string `json:"resource_id"`
	Namespace  string `json:"namespace"`
	// Kind is Deployment, StatefulSet or DaemonSet.
	Kind string `json:"kind"`
	Name string `json:"name"`
}

// KubeRestartEnd is how k8s.restart_workload went: the annotation's value
// that it set.
type KubeRestartEnd struct {
	RestartedAt string `json:"restarted_at"`
}
