package inventory

import (
	"slices"

	"github.com/analitika-tech/mylab/internal/master/rbac"
)

// Lookup is where to look for what the inventory doesn't have.
type Lookup struct {
	// Topic names it, such as service_logs, and What says what's there.
	Topic, What string
	// Part is Forbidden when the caller lacks the endpoint's permission: then
	// Path and Command are "".
	Part
	// Path is the path of the API, whose project's ID is filled in, and
	// Command the labctl command, or "" when there's none.
	Path, Command string
}

// lookups returns where to look, each line for a caller with its endpoint's
// permission.
func (g *gathering) lookups() []Lookup {
	project := "/api/v1/projects/" + g.project.ID
	lines := []struct {
		topic, what, path, command string
		permission                 rbac.Permission
	}{
		{"worker_vitals", "A connected worker's latest vitals: the CPU, the memory, the disks and the network of its server. " +
			"The master keeps the latest report only, and no history.",
			"/workers/{worker_id}/vitals", "worker vitals <worker>", rbac.WorkersRead},
		{"cluster_health", "The cluster's health, live.", "/cluster", "cluster get", rbac.MonitoringRead},
		{"service_detail", "A service in detail, live.", "/services/{service_id}", "service get <service>", rbac.MonitoringRead},
		{"service_tasks", "A service's tasks, with their nodes and errors, live.", "/services/{service_id}/tasks",
			"service tasks <service>", rbac.MonitoringRead},
		{"service_logs", "A service's logs, as text.", "/services/{service_id}/logs/download", "logs <service> --download", rbac.LogsRead},
		{"run_output", "The output of a playbook run, as text.", "/playbook-runs/{run_id}/output?format=text",
			"playbook-run output <run>", rbac.PlaybookRunsRead},
		{"deployment_output", "The output of a deployment, as text.", "/deployments/{deployment_id}/output?format=text",
			"deployment output <deployment>", rbac.DeploymentsRead},
		{"audit_log", "The project's audit log, newest first: who did what, and when.", "/audit-events", "audit list", rbac.AuditRead},
	}
	out := make([]Lookup, 0, len(lines)+1)
	for _, l := range lines {
		if !g.project.ClusterType.HasCluster() && slices.Contains(clusterTopics, l.topic) {
			continue
		}
		v := Lookup{Topic: l.topic, What: l.what, Part: Part{Status: Forbidden, Permission: l.permission}}
		if g.holds(l.permission) {
			v.Part, v.Path, v.Command = Part{Status: Available}, project+l.path, g.command(l.command)
		}
		out = append(out, v)
	}
	return append(out, Lookup{Topic: "openapi", What: "Every operation of the API, as an OpenAPI document.",
		Part: Part{Status: Available}, Path: "/api/v1/openapi.json"})
}

// clusterTopics are the topics of a cluster and what runs in it, which a
// project of a type without a cluster has none of (P44).
var clusterTopics = []string{"cluster_health", "service_detail", "service_tasks", "service_logs", "deployment_output"}
