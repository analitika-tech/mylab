package monitoringapi_test

import (
	"encoding/json"
	"testing"

	"github.com/analitika-tech/mylab/internal/master/monitoring"
	"github.com/analitika-tech/mylab/internal/master/monitoring/monitoringapi"
	"github.com/analitika-tech/mylab/internal/master/orchestrator"
)

// In the lists' JSON, ports and networks are empty lists for none, and
// null when they're unknown, as from a worker older than MON-05.
func TestServicePortsAndNetworks(t *testing.T) {
	for name, tt := range map[string]struct {
		service         orchestrator.Service
		ports, networks string
	}{
		"published": {
			orchestrator.Service{Networks: []string{"hello_default"}, Ports: []orchestrator.Port{
				{Protocol: "tcp", TargetPort: 80, PublishedPort: 8000, PublishMode: "ingress"}}},
			`[{"protocol":"tcp","target_port":80,"published_port":8000,"publish_mode":"ingress"}]`, `["hello_default"]`,
		},
		"none":    {orchestrator.Service{Ports: []orchestrator.Port{}, Networks: []string{}}, `[]`, `[]`},
		"unknown": {orchestrator.Service{}, `null`, `null`},
	} {
		b, err := json.Marshal(monitoringapi.ServiceOf(tt.service, monitoring.HealthOK))
		if err != nil {
			t.Fatal(err)
		}
		var got struct{ Ports, Networks json.RawMessage }
		if err := json.Unmarshal(b, &got); err != nil || string(got.Ports) != tt.ports || string(got.Networks) != tt.networks {
			t.Errorf("%s: the ports are %s, and the networks %s, %v", name, got.Ports, got.Networks, err)
		}
	}
}
