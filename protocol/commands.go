package protocol

// The names of the commands (DESIGN §9.4), which a request's cmd names.
// Each is namespaced by what serves it: core for any worker, swarm for the
// Swarm driver, k8s for the Kubernetes driver (DESIGN §11). The tickets in §9.4's last column add each
// command's payloads, beside its name, as README.md explains.
const (
	CmdCoreGetCapabilities    = "core.get_capabilities"
	CmdSwarmGetClusterHealth  = "swarm.get_cluster_health"
	CmdSwarmListNodes         = "swarm.list_nodes"
	CmdSwarmListStacks        = "swarm.list_stacks"
	CmdSwarmListServices      = "swarm.list_services"
	CmdSwarmListStackServices = "swarm.list_stack_services"
	CmdSwarmGetService        = "swarm.get_service"
	CmdSwarmListServiceTasks  = "swarm.list_service_tasks"
	CmdSwarmDeployStack       = "swarm.deploy_stack"
	CmdSwarmRemoveStack       = "swarm.remove_stack"
	CmdSwarmServiceLogs       = "swarm.service_logs"
	CmdSwarmGetTask           = "swarm.get_task"
	CmdSwarmContainerSession  = "swarm.container_session"
	CmdSwarmRefreshService    = "swarm.refresh_service"
	CmdSwarmPreviewStack      = "swarm.preview_stack"
	CmdSwarmTaskLogs          = "swarm.task_logs"
	CmdSwarmRestartService    = "swarm.restart_service"
	CmdK8sClusterHealth       = "k8s.cluster_health"
	CmdK8sListNodes           = "k8s.list_nodes"
	CmdK8sListNamespaces      = "k8s.list_namespaces"
	CmdK8sNamespaceTree       = "k8s.namespace_tree"
	CmdK8sGetPod              = "k8s.get_pod"
	CmdK8sGetObject           = "k8s.get_object"
	CmdK8sLogs                = "k8s.logs"
	CmdK8sExec                = "k8s.exec"
	CmdK8sCreateNamespace     = "k8s.create_namespace"
	CmdK8sDeleteNamespace     = "k8s.delete_namespace"
	CmdK8sApply               = "k8s.apply"
	CmdK8sDryRun              = "k8s.dry_run"
	CmdK8sRemove              = "k8s.remove"
	CmdK8sWorkloadLogs        = "k8s.workload_logs"
	CmdK8sRefreshWorkload     = "k8s.refresh_workload"
	CmdK8sRestartWorkload     = "k8s.restart_workload"
	CmdK8sObjectOwners        = "k8s.object_owners"
)

// Commands are the names of every command, in the order of DESIGN §9.4.
var Commands = []string{
	CmdCoreGetCapabilities,
	CmdSwarmGetClusterHealth,
	CmdSwarmListNodes,
	CmdSwarmListStacks,
	CmdSwarmListServices,
	CmdSwarmListStackServices,
	CmdSwarmGetService,
	CmdSwarmListServiceTasks,
	CmdSwarmDeployStack,
	CmdSwarmRemoveStack,
	CmdSwarmServiceLogs,
	CmdSwarmGetTask,
	CmdSwarmContainerSession,
	CmdSwarmRefreshService,
	CmdSwarmPreviewStack,
	CmdSwarmTaskLogs,
	CmdSwarmRestartService,
	CmdK8sClusterHealth,
	CmdK8sListNodes,
	CmdK8sListNamespaces,
	CmdK8sNamespaceTree,
	CmdK8sGetPod,
	CmdK8sGetObject,
	CmdK8sLogs,
	CmdK8sExec,
	CmdK8sCreateNamespace,
	CmdK8sDeleteNamespace,
	CmdK8sApply,
	CmdK8sDryRun,
	CmdK8sRemove,
	CmdK8sWorkloadLogs,
	CmdK8sRefreshWorkload,
	CmdK8sRestartWorkload,
	CmdK8sObjectOwners,
}

// The names of the events (DESIGN §9.4).
const (
	// EventHello is the worker's first frame, a Hello.
	EventHello = "hello"
	// EventWelcome is the master's answer to hello, a Welcome.
	EventWelcome = "welcome"
	// EventFactsChanged: the worker's facts changed (WRK-03).
	EventFactsChanged = "facts.changed"
	// EventTelemetryReport: the host's vitals (WRK-04).
	EventTelemetryReport = "telemetry.report"
)

// Unary declares a unary command: its name, and the Go types of its
// request's payload and its response's. Package mux's Call and Handle take
// it, so that both sides agree on the payloads.
type Unary[Req, Resp any] struct {
	Name string
}

// Streaming declares a streaming command: its name, and the Go types of its
// request's payload, of each item of its stream, and of its end's payload.
// Package mux's Open and HandleStream take it.
type Streaming[Req, Item, End any] struct {
	Name string
}
