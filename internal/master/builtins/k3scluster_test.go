package builtins_test

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/analitika-tech/myLab/internal/master/builtins"
	"github.com/analitika-tech/myLab/internal/master/servers"
)

// k3sInput is a run of k3s-cluster on a control-plane node, an agent and a
// server without a worker.
var k3sInput = builtins.Input{
	RunID: "run-1", ProjectID: "p1", ServerIDs: []string{"s1", "s2", "s3"}, Timeout: time.Minute,
	Targets: []servers.Target{
		{ID: "s1", Name: "vm-5", ClusterRole: servers.ClusterRoleManager},
		{ID: "s2", Name: "vm-6", ClusterRole: servers.ClusterRoleWorker},
		{ID: "s3", Name: "vm-7", ClusterRole: servers.ClusterRoleWorker},
	},
}

// Verifying waits until every targeted server's worker has reconnected,
// after the playbook restarted it with its kubeconfig, and says to run
// worker-install for a server without one (K8S-02). A worker that doesn't
// reconnect fails the run, by its server's name.
func TestK3sClusterVerify(t *testing.T) {
	ws := &serverWorkers{workers: map[string]builtins.ServerWorker{
		"s1": {Registered: true},
		"s2": {Registered: true, Connected: true},
		"s3": {},
	}}
	kc := builtins.K3sCluster(builtins.ClusterConfig{Worker: ws.get, VerifyEvery: 10 * time.Millisecond})
	go func() {
		time.Sleep(50 * time.Millisecond)
		ws.set("s1", builtins.ServerWorker{Registered: true, Connected: true})
	}()
	var out bytes.Buffer
	if err := kc.Verify(t.Context(), k3sInput, &out); err != nil {
		t.Fatalf("Verify = %v; output:\n%s", err, out.String())
	}
	if want := "vm-5: the worker is connected, with its kubeconfig\n" +
		"vm-6: the worker is connected; an agent's worker has no kubeconfig\n" +
		"vm-7: no worker: run worker-install, which installs it\n"; out.String() != want {
		t.Errorf("the output is %q, want %q", out.String(), want)
	}

	ws.set("s1", builtins.ServerWorker{Registered: true})
	kc = builtins.K3sCluster(builtins.ClusterConfig{Worker: ws.get, VerifyTimeout: 50 * time.Millisecond,
		VerifyEvery: 10 * time.Millisecond})
	out.Reset()
	if err := kc.Verify(t.Context(), k3sInput, &out); err == nil || !strings.Contains(err.Error(), "vm-5") {
		t.Errorf("Verify without vm-5's worker = %v", err)
	}

	in := k3sInput
	in.Check = true
	out.Reset()
	if err := kc.Verify(t.Context(), in, &out); err != nil || !strings.Contains(out.String(), "check mode") {
		t.Errorf("check mode's Verify = %v, %q", err, out.String())
	}
}
