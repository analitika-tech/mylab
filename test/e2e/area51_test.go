//go:build e2e

package e2e

import (
	"os"
	"strings"
	"testing"
	"time"
)

// alertingFile is the Kubernetes resource of area 51.
const alertingFile = "/e2e/k8s/alerting.yaml"

// areaKubernetesAlerts: the alerts of a Kubernetes project (ALR-01), e2e-k8s:
// a Deployment whose container exits fires service_down, which its fix
// resolves; and a node that isn't ready fires node_down. It pulls its image
// with the registry's credentials that area 26 gives the project.
func areaKubernetesAlerts(t *testing.T, s *suite) {
	admin := s.user(t, "admin")
	k8s := []string{"--project", "e2e-k8s"}
	s.run(t, call{user: admin, args: append([]string{"resource", "apply", "-f", alertingFile, "--deploy", "--follow"}, k8s...)})
	raw, err := os.ReadFile("testdata/k8s/alerting.yaml") //nolint:gosec // G304: the suite's own fixture.
	if err != nil {
		t.Fatal(err)
	}
	brokenPod := strings.Replace(string(raw), `command: [sleep, "86400"]`, `command: [sh, -c, "exit 1"]`, 1)
	// Its rollout fails, or completes, if the container ran for a moment
	// first: either way, its pod crashes from then on.
	s.run(t, call{user: admin, args: append([]string{"resource", "apply", "-f", "-", "--resource", "alerting", "--deploy",
		"--follow", "--timeout", "1m"}, k8s...), stdin: []byte(brokenPod), poll: true})
	workload := s.waitAlert(t, admin, 2*time.Minute, "service_down of shop/alerting firing",
		about("service_down", "shop/alerting", "firing"), append([]string{"--rule", "service_down"}, k8s...)...)
	mustEqual(t, "the workload's target", workload.str("target.type")+" "+workload.str("target.id"),
		"workload shop/deployment/alerting")
	s.run(t, call{user: admin, args: append([]string{"resource", "apply", "-f", alertingFile, "--resource", "alerting",
		"--deploy", "--follow"}, k8s...)})
	s.waitState(t, admin, workload.str("id"), "resolved", 2*time.Minute, k8s...)

	s.vm(t, 6, "systemctl", "stop", "k3s-agent")
	node := s.waitAlert(t, admin, 3*time.Minute, "node_down of vm-6 firing", about("node_down", "vm-6", "firing"),
		append([]string{"--rule", "node_down"}, k8s...)...)
	mustEqual(t, "node_down's target", node.str("target.type"), "node")
	s.vm(t, 6, "systemctl", "start", "k3s-agent")
	s.waitState(t, admin, node.str("id"), "resolved", 3*time.Minute, k8s...)

	s.run(t, call{user: admin, args: append([]string{"resource", "undeploy", "alerting", "--confirm", "alerting", "--follow"}, k8s...)})
	s.run(t, call{user: admin, args: append([]string{"resource", "delete", "alerting"}, k8s...)})
}
