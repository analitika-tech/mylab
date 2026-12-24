package builtins_test

import (
	"bytes"
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/analitika-tech/myLab/internal/master/builtins"
	"github.com/analitika-tech/myLab/internal/master/servers"
	"github.com/analitika-tech/myLab/protocol"
)

// serverWorkers is a fake of the gateway's view of the servers' workers,
// which a test changes.
type serverWorkers struct {
	mu      sync.Mutex
	workers map[string]builtins.ServerWorker
}

func (s *serverWorkers) get(_ context.Context, _, serverID string) (builtins.ServerWorker, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.workers[serverID], nil
}

func (s *serverWorkers) set(serverID string, w builtins.ServerWorker) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.workers[serverID] = w
}

// withDocker is a worker connected with Docker, as after swarm-cluster.
var withDocker = builtins.ServerWorker{
	Registered: true, Connected: true, Docker: protocol.DockerReady,
	Capabilities: []string{protocol.CmdCoreGetCapabilities, protocol.CmdSwarmListNodes},
}

// swarmInput is a run of swarm-cluster on three servers.
var swarmInput = builtins.Input{
	RunID: "run-1", ProjectID: "p1", ServerIDs: []string{"s1", "s2", "s3"}, Timeout: time.Minute,
	Targets: []servers.Target{{ID: "s1", Name: "vm-1"}, {ID: "s2", Name: "vm-2"}, {ID: "s3", Name: "vm-3"}},
}

// Verifying waits until every targeted server's worker has reconnected
// with Docker, and says to run worker-install for a server without one
// (WRK-08).
func TestSwarmClusterVerify(t *testing.T) {
	ws := &serverWorkers{workers: map[string]builtins.ServerWorker{
		"s1": withDocker,
		// Restarting: connected before, without the docker group.
		"s2": {Registered: true, Connected: true, Docker: protocol.DockerUnreachable,
			Capabilities: []string{protocol.CmdCoreGetCapabilities, protocol.CmdSwarmListNodes}},
		"s3": {},
	}}
	sc := builtins.SwarmCluster(builtins.ClusterConfig{Worker: ws.get, VerifyEvery: 10 * time.Millisecond})
	go func() {
		time.Sleep(50 * time.Millisecond)
		ws.set("s2", builtins.ServerWorker{Registered: true})
		time.Sleep(50 * time.Millisecond)
		ws.set("s2", withDocker)
	}()
	var out bytes.Buffer
	if err := sc.Verify(t.Context(), swarmInput, &out); err != nil {
		t.Fatalf("Verify = %v; output:\n%s", err, out.String())
	}
	if want := "vm-1: the worker is connected, with Docker\nvm-2: the worker is connected, with Docker\n" +
		"vm-3: no worker: run worker-install, which installs it\n"; out.String() != want {
		t.Errorf("the output is %q, want %q", out.String(), want)
	}

	// An older worker doesn't say Docker's state: its engine answering is
	// enough.
	older := builtins.ServerWorker{Registered: true, Connected: true, EngineVersion: "29.1.0",
		Capabilities: []string{protocol.CmdSwarmListNodes}}
	ws = &serverWorkers{workers: map[string]builtins.ServerWorker{"s1": older, "s2": withDocker, "s3": withDocker}}
	out.Reset()
	sc = builtins.SwarmCluster(builtins.ClusterConfig{Worker: ws.get, VerifyEvery: 10 * time.Millisecond})
	if err := sc.Verify(t.Context(), swarmInput, &out); err != nil {
		t.Errorf("Verify with an older worker = %v; output:\n%s", err, out.String())
	}
}

// A worker that doesn't reconnect with Docker within the timeout fails the
// run, by its server's name.
func TestSwarmClusterVerifyFails(t *testing.T) {
	ws := &serverWorkers{workers: map[string]builtins.ServerWorker{
		"s1": withDocker,
		"s2": {Registered: true},
		"s3": {Registered: true, Connected: true, Docker: protocol.DockerAbsent,
			Capabilities: []string{protocol.CmdCoreGetCapabilities}},
	}}
	sc := builtins.SwarmCluster(builtins.ClusterConfig{Worker: ws.get, VerifyTimeout: 50 * time.Millisecond,
		VerifyEvery: 10 * time.Millisecond})
	var out bytes.Buffer
	err := sc.Verify(t.Context(), swarmInput, &out)
	if err == nil || !strings.Contains(err.Error(), "vm-2, vm-3") {
		t.Errorf("Verify = %v, want the names of vm-2 and vm-3", err)
	}
	if want := "vm-1: the worker is connected, with Docker\nvm-2: the worker didn't reconnect\n" +
		"vm-3: the worker is connected, but without Docker (absent)\n"; out.String() != want {
		t.Errorf("the output is %q, want %q", out.String(), want)
	}

	in := swarmInput
	in.Check = true
	out.Reset()
	if err := sc.Verify(t.Context(), in, &out); err != nil || !strings.Contains(out.String(), "check mode") {
		t.Errorf("check mode's Verify = %v, %q", err, out.String())
	}
}
