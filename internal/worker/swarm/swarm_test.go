package swarm_test

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
	"time"

	"github.com/analitika-tech/mylab/internal/worker/swarm"
	"github.com/analitika-tech/mylab/internal/worker/swarm/swarmtest"
	"github.com/analitika-tech/mylab/internal/worker/vitals"
	"github.com/analitika-tech/mylab/protocol"
)

// waitBound is how long a test waits for what the driver, the engine or the
// fake does on its own, such as the fake's start or a process's end: long
// enough for a machine under load, where a test of several go test -race
// at once may wait seconds for an exec (#202). A test that passes waits
// only as long as it takes.
const waitBound = 30 * time.Second

// eventually waits until cond holds, for up to waitBound, and reports
// whether it does.
func eventually(cond func() bool) bool {
	deadline := time.Now().Add(waitBound)
	for !cond() {
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(10 * time.Millisecond)
	}
	return true
}

// roomBound is how long withRoom tries in all.
const roomBound = time.Minute

// withRoom runs attempt with a deadline of first, and, while attempt
// reports that the deadline left no room for what the test checks, again
// with twice as long, while its tries fit in roomBound (#202). A test of a
// deadline can't wait past it: a machine under load may start the fake so
// late that a short deadline ends the command before it ran, and the test
// would check nothing. attempt checks what it can, and returns why the
// deadline had no room, or "". The test fails when no deadline had room.
func withRoom(t *testing.T, first time.Duration, attempt func(deadline time.Duration) (noRoom string)) {
	t.Helper()
	var spent time.Duration
	for deadline := first; ; deadline *= 2 {
		start := time.Now()
		why := attempt(deadline)
		if why == "" || t.Failed() {
			return
		}
		spent += time.Since(start)
		if spent+2*deadline > roomBound {
			t.Fatalf("no deadline up to %v had room: %s", deadline, why)
		}
		t.Logf("a deadline of %v had no room, trying %v: %s", deadline, 2*deadline, why)
	}
}

// newDriver returns a driver of the engine at host, with a fake docker CLI
// that prints its version, when cli is set.
func newDriver(t *testing.T, host string, cli bool) *swarm.Driver {
	t.Helper()
	path := filepath.Join(t.TempDir(), "no-docker")
	if cli {
		path = filepath.Join(t.TempDir(), "docker")
		if err := os.WriteFile(path, []byte("#!/bin/sh\necho 29.0.1\n"), 0o700); err != nil { //nolint:gosec // G306: an executable.
			t.Fatal(err)
		}
	}
	d, err := swarm.New(swarm.Options{Host: host, DockerCLI: path})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	return d
}

// facts returns the driver's facts, over the host's own.
func facts(t *testing.T, d *swarm.Driver) protocol.Facts {
	t.Helper()
	f := protocol.Facts{Hostname: "worker-host", OS: runtime.GOOS, Arch: runtime.GOARCH, MachineID: "m"}
	d.Facts(t.Context(), &f)
	return f
}

// The facts come from the engine's /info, with Go's names for the
// architecture, and the CLI's version from docker version.
func TestFacts(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fake CLI is a shell script")
	}
	e := swarmtest.Start(t)
	d := newDriver(t, e.Host(), true)
	if !d.Active(t.Context()) {
		t.Fatal("a driver with an engine and a CLI isn't active")
	}
	want := protocol.Facts{
		Hostname: "vm-1", OS: "linux", Arch: "arm64", MachineID: "m", Docker: protocol.DockerFacts{State: protocol.DockerReady},
		EngineID: "671d8e56-31e9-4896-a728-0d0a04672a55", EngineVersion: "29.0.0", DockerCLIVersion: "29.0.1",
		Swarm: protocol.SwarmFacts{State: "inactive"},
	}
	if got := facts(t, d); got != want {
		t.Errorf("Facts = %+v, want %+v", got, want)
	}

	e.SetSwarm(swarmtest.Swarm{State: "active", NodeID: "node-1", ClusterID: "cluster-1", ControlAvailable: true})
	want.Swarm = protocol.SwarmFacts{State: "active", NodeID: "node-1", ClusterID: "cluster-1", IsManager: true, ControlAvailable: true}
	if got := facts(t, d); got != want {
		t.Errorf("a manager's Facts = %+v, want %+v", got, want)
	}
	e.SetSwarm(swarmtest.Swarm{State: "active", NodeID: "node-2"})
	want.Swarm = protocol.SwarmFacts{State: "active", NodeID: "node-2"}
	if got := facts(t, d); got != want {
		t.Errorf("a worker node's Facts = %+v, want %+v", got, want)
	}
}

// With the socket and the CLI, an engine that doesn't answer is
// unreachable: the engine's fields and the swarm's stay empty, and the
// host's name, OS and architecture are the worker's own.
func TestFactsUnreachable(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fake CLI is a shell script")
	}
	e := swarmtest.Start(t)
	e.SetDown(true)
	d := newDriver(t, e.Host(), true)
	want := protocol.Facts{
		Hostname: "worker-host", OS: runtime.GOOS, Arch: runtime.GOARCH, MachineID: "m",
		Docker: protocol.DockerFacts{State: protocol.DockerUnreachable}, DockerCLIVersion: "29.0.1",
	}
	if !d.Active(t.Context()) {
		t.Error("a driver whose engine is down isn't active: it has the socket and the CLI")
	}
	if got := facts(t, d); got != want {
		t.Errorf("Facts of an engine that's down = %+v, want %+v", got, want)
	}
}

// Without the CLI, or without the socket, Docker is absent: the driver
// isn't active, runs nothing, and leaves every Docker field empty but the
// state.
func TestFactsAbsent(t *testing.T) {
	want := protocol.Facts{
		Hostname: "worker-host", OS: runtime.GOOS, Arch: runtime.GOARCH, MachineID: "m",
		Docker: protocol.DockerFacts{State: protocol.DockerAbsent},
	}
	e := swarmtest.Start(t)
	noCLI := newDriver(t, e.Host(), false)
	if noCLI.Active(t.Context()) {
		t.Error("a driver without the docker CLI is active")
	}
	if got := facts(t, noCLI); got != want {
		t.Errorf("Facts without the CLI = %+v, want %+v", got, want)
	}
	if runtime.GOOS != "windows" {
		noSocket := newDriver(t, "unix://"+filepath.Join(t.TempDir(), "docker.sock"), true)
		if noSocket.Active(t.Context()) {
			t.Error("a driver without the engine's socket is active")
		}
		if got := facts(t, noSocket); got != want {
			t.Errorf("Facts without the socket = %+v, want %+v", got, want)
		}
	}
	var names []string
	for _, c := range noCLI.Commands() {
		names = append(names, c.Name)
	}
	if want := []string{protocol.CmdSwarmGetClusterHealth, protocol.CmdSwarmListNodes, protocol.CmdSwarmListStacks,
		protocol.CmdSwarmListServices, protocol.CmdSwarmListStackServices, protocol.CmdSwarmGetService,
		protocol.CmdSwarmListServiceTasks, protocol.CmdSwarmDeployStack, protocol.CmdSwarmRemoveStack,
		protocol.CmdSwarmRefreshService, protocol.CmdSwarmRestartService, protocol.CmdSwarmServiceLogs, protocol.CmdSwarmTaskLogs, protocol.CmdSwarmPreviewStack, protocol.CmdSwarmGetTask,
		protocol.CmdSwarmContainerSession, protocol.CmdDockerListContainers, protocol.CmdDockerContainerLogs,
		protocol.CmdDockerRestartContainer, protocol.CmdDockerContainerSession}; !slices.Equal(names, want) {
		t.Errorf("the driver serves %v, want %v", names, want)
	}
}

// A socket that exists counts, whatever answers on it.
func TestActiveWithSocket(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fake CLI is a shell script")
	}
	sock := filepath.Join(t.TempDir(), "docker.sock")
	if err := os.WriteFile(sock, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if d := newDriver(t, "unix://"+sock, true); !d.Active(t.Context()) {
		t.Error("a driver with the socket and the CLI isn't active")
	}
}

// BindVolumes lists the stacks' local volumes of the bind kind, by their
// namespace's label (#204): not a plain volume, one of NFS, another
// driver's, or one that no stack created.
func TestBindVolumes(t *testing.T) {
	e := swarmtest.Start(t)
	ns := map[string]string{"com.docker.stack.namespace": "media"}
	bind := func(device string) map[string]string {
		return map[string]string{"type": "none", "o": "bind", "device": device}
	}
	e.SetVolumes([]swarmtest.Volume{
		{Name: "media_config", Driver: "local", Labels: ns, Options: bind("/srv/media/config")},
		{Name: "media_cache", Driver: "local", Labels: ns,
			Options: map[string]string{"type": "none", "o": "rw,bind", "device": "/srv/media/cache"}},
		{Name: "media_data", Driver: "local", Labels: ns},
		{Name: "media_nfs", Driver: "local", Labels: ns,
			Options: map[string]string{"type": "nfs", "o": "addr=10.0.0.1,rw", "device": ":/export"}},
		{Name: "media_plugin", Driver: "rexray", Labels: ns, Options: bind("/srv/media/plugin")},
		{Name: "loose", Driver: "local", Options: bind("/srv/loose")},
	})
	got, err := newDriver(t, e.Host(), false).BindVolumes(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	want := []vitals.BindVolume{{Name: "media_config", Stack: "media", Device: "/srv/media/config"},
		{Name: "media_cache", Stack: "media", Device: "/srv/media/cache"}}
	if !slices.Equal(got, want) {
		t.Errorf("BindVolumes = %+v, want %+v", got, want)
	}
	e.SetDown(true)
	if _, err := newDriver(t, e.Host(), false).BindVolumes(t.Context()); err == nil {
		t.Error("an engine that's down has bind volumes")
	}
}
