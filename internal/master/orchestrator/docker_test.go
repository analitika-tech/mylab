package orchestrator_test

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"github.com/analitika-tech/mylab/internal/master/apperr"
	"github.com/analitika-tech/mylab/internal/master/gateway"
	"github.com/analitika-tech/mylab/internal/master/orchestrator"
	"github.com/analitika-tech/mylab/protocol"
	"github.com/analitika-tech/mylab/protocol/mux"
)

// dockerGateway is fakeGateway with the servers' workers' connections: a
// server in gone has a worker that isn't connected.
type dockerGateway struct {
	*fakeGateway
	gone    string
	version string
}

func (g *dockerGateway) ServerConnection(_ context.Context, projectID, serverID string) (bool, gateway.Info, bool, error) {
	if serverID == g.gone {
		return true, gateway.Info{}, false, nil
	}
	for _, i := range g.ProjectWhere(projectID, func(i gateway.Info) bool { return i.ServerID == serverID }) {
		i.WorkerVersion = g.version
		return true, i, true, nil
	}
	return false, gateway.Info{}, false, nil
}

const webID = "3f4d2c1b0a99887766554433221100ffeeddccbbaa99887766554433221100ff"

// dockerServer is a bare-metal project's server's connected worker, whose
// containers are web, or err.
func dockerServer(t *testing.T, id, serverID string, err error) *fakeWorker {
	t.Helper()
	w := &fakeWorker{id: id, serverID: serverID, docker: protocol.DockerReady,
		serves: []string{protocol.CmdDockerListContainers, protocol.CmdDockerRestartContainer, protocol.CmdDockerContainerLogs},
		queries: map[string]func(context.Context, json.RawMessage) (any, error){
			protocol.CmdDockerListContainers: func(context.Context, json.RawMessage) (any, error) {
				return protocol.ContainerList{Items: []protocol.Container{{ID: webID, Name: id}}}, err
			},
			protocol.CmdDockerRestartContainer: func(_ context.Context, p json.RawMessage) (any, error) {
				var req protocol.ContainerRequest
				_ = json.Unmarshal(p, &req)
				return protocol.Container{ID: req.ContainerID, Name: id}, err
			},
		},
		extra: func(m *mux.Mux) {
			mux.HandleStream(m, protocol.ContainerLogs, func(_ context.Context, req protocol.ContainerLogsRequest,
				items mux.Items[protocol.LogBatch]) (protocol.LogsEnd, error) {
				if err != nil {
					return protocol.LogsEnd{}, err
				}
				serr := items.Send(protocol.LogBatch{Lines: []protocol.LogLine{{Text: req.ContainerID, Stream: protocol.StreamStdout}}})
				return protocol.LogsEnd{Lines: 1}, serr
			})
		}}
	connect(t, w)
	return w
}

func codeOf(err error) string {
	if e, ok := errors.AsType[*apperr.Error](err); ok {
		return e.Code
	}
	return "none"
}

// A container's command goes to its server's own worker, and no other; a
// server that can't answer says why, each state with its own code.
func TestDocker(t *testing.T) {
	gw := &dockerGateway{fakeGateway: &fakeGateway{}, version: "1.4.0"}
	d := orchestrator.NewDocker(gw, kubeServers(), "1.4.0", slog.New(slog.DiscardHandler))
	list := func(serverID string) string {
		t.Helper()
		l, target, err := d.Containers(t.Context(), "p1", serverID)
		if err != nil {
			return codeOf(err)
		}
		return l.Items[0].Name + " on " + target.ServerName
	}
	expect := func(what, serverID, want string) {
		t.Helper()
		if got := list(serverID); got != want {
			t.Errorf("%s: %s, want %s", what, got, want)
		}
	}
	gw.workers = []*fakeWorker{dockerServer(t, "w1", "s1", nil), dockerServer(t, "w2", "s2", nil)}
	expect("the first server", "s1", "w1 on vm-5")
	expect("the second server", "s2", "w2 on vm-6")
	expect("another project's server", "s9", "server_not_found")
	expect("a server without a worker", "s3", "worker_missing")
	gw.gone = "s3"
	expect("a server whose worker is away", "s3", "worker_disconnected")

	// A worker that doesn't serve the commands.
	w := dockerServer(t, "w1", "s1", nil)
	w.serves = nil
	gw.workers = []*fakeWorker{w}
	expect("Docker installed a moment ago", "s1", "worker_disconnected")
	gw.version = "1.3.0"
	expect("an older worker", "s1", "worker_outdated")
	w.docker = protocol.DockerAbsent
	expect("a server without Docker", "s1", "docker_missing")

	for _, tc := range []struct {
		code, want string
	}{
		{protocol.CodeDockerAccessDenied, "docker_access_off"},
		{protocol.CodeDockerUnavailable, "docker_unavailable"},
		{protocol.CodeDockerError, "docker_error"},
		{protocol.CodeNotFound, "container_not_found"},
		{protocol.CodeConflict, "container_not_running"},
		{protocol.CodeBusy, "worker_busy"},
	} {
		gw.workers = []*fakeWorker{dockerServer(t, "w1", "s1", protocol.Errorf(tc.code, "no"))}
		if _, target, err := d.Restart(t.Context(), "p1", "s1", webID); codeOf(err) != tc.want || target.WorkerID != "w1" {
			t.Errorf("a restart's %s: %v by %+v, want %s", tc.code, err, target, tc.want)
		}
		_, err := d.ContainerLogs(t.Context(), "p1", "s1", webID, orchestrator.LogOptions{}, nil, func() {},
			func([]orchestrator.LogLine) error { return nil })
		if codeOf(err) != tc.want {
			t.Errorf("the logs' %s: %v, want %s", tc.code, err, tc.want)
		}
	}
}

// A container is named by its full ID alone: anything else is of no
// container, and never reaches a worker.
func TestDockerContainerID(t *testing.T) {
	w := dockerServer(t, "w1", "s1", nil)
	gw := &dockerGateway{fakeGateway: &fakeGateway{workers: []*fakeWorker{w}}}
	d := orchestrator.NewDocker(gw, kubeServers(), "", slog.New(slog.DiscardHandler))
	for _, id := range []string{"", "web", webID[:12], strings.ToUpper(webID), webID + "0", webID + "\n"} {
		if _, _, err := d.Restart(t.Context(), "p1", "s1", id); !errors.Is(err, orchestrator.ErrServerContainerNotFound) {
			t.Errorf("a restart of %q = %v", id, err)
		}
		if _, err := d.ContainerLogs(t.Context(), "p1", "s1", id, orchestrator.LogOptions{}, nil, func() {}, nil); !errors.Is(err, orchestrator.ErrServerContainerNotFound) {
			t.Errorf("the logs of %q = %v", id, err)
		}
		if _, _, err := d.OpenContainerSession(t.Context(), "p1", "s1", orchestrator.SessionRequest{ContainerID: id}); !errors.Is(err, orchestrator.ErrServerContainerNotFound) {
			t.Errorf("a session in %q = %v", id, err)
		}
	}
	if w.qcalls != 0 {
		t.Errorf("the worker got %d commands", w.qcalls)
	}
	var lines []orchestrator.LogLine
	started := false
	totals, err := d.ContainerLogs(t.Context(), "p1", "s1", webID, orchestrator.LogOptions{}, nil, func() { started = true },
		func(ls []orchestrator.LogLine) error { lines = append(lines, ls...); return nil })
	if err != nil || !started || totals.Lines != 1 || len(lines) != 1 || lines[0].Text != webID || lines[0].TaskID != "" {
		t.Errorf("the logs are %+v, %+v, %v", lines, totals, err)
	}
}
