package swarm_test

import (
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/analitika-tech/mylab/internal/worker/swarm"
	"github.com/analitika-tech/mylab/internal/worker/swarm/swarmtest"
	"github.com/analitika-tech/mylab/protocol"
	"github.com/analitika-tech/mylab/protocol/mux"
)

// The containers of the tests' server: a Compose project's two, one of
// docker run that ended, and one that never ran.
var (
	shopWebID   = strings.Repeat("a1", 32)
	shopDBID    = strings.Repeat("b2", 32)
	backupID    = strings.Repeat("c3", 32)
	unstartedID = strings.Repeat("d4", 32)
)

// containersQuerier is a querier on an engine without a swarm, with the
// tests' containers.
func containersQuerier(t *testing.T) *querier {
	t.Helper()
	q := sessionQuerier(t, nil)
	compose := func(service string) map[string]string {
		return map[string]string{"com.docker.compose.project": "shop", "com.docker.compose.service": service,
			"secret.label": "hunter2"}
	}
	q.engine.AddContainer(swarmtest.Container{ID: shopWebID, Name: "shop-web-1", Image: "whoami:1", Running: true, Health: "healthy",
		Labels: compose("web"), RestartCount: 4, StartedAt: "2025-12-08T11:00:00.5Z", FinishedAt: "2025-12-08T10:59:00Z",
		Env: []string{"PASSWORD=hunter2"}, Logs: frames("one\n", "two\n"),
		Ports: []map[string]any{{"PrivatePort": 9000, "Type": "tcp"},
			{"IP": "0.0.0.0", "PrivatePort": 80, "PublicPort": 8080, "Type": "tcp"}}})
	q.engine.AddContainer(swarmtest.Container{ID: shopDBID, Name: "shop-db-1", Image: "postgres:17", Running: true, State: "restarting",
		Labels: compose("db"), StartedAt: "2025-12-08T11:00:00Z", FinishedAt: "0001-01-01T00:00:00Z"})
	q.engine.AddContainer(swarmtest.Container{ID: backupID, Name: "backup", Image: "busybox", ExitCode: 3,
		StartedAt: "2025-12-08T09:00:00Z", FinishedAt: "2025-12-08T09:01:00Z", Logs: frames("done\n")})
	q.engine.AddContainer(swarmtest.Container{ID: unstartedID, Name: strings.Repeat("n", 600), State: "created",
		StartedAt: "0001-01-01T00:00:00Z", FinishedAt: "0001-01-01T00:00:00Z"})
	return q
}

// frames are stdout lines, as Docker's logs have them with timestamps.
func frames(lines ...string) []byte {
	var out []byte
	for _, l := range lines {
		msg := "2025-12-08T11:00:00.000000001Z " + l
		out = append(out, 1, 0, 0, 0, 0, 0, 0, byte(len(msg))) //nolint:gosec // G115: the lines are short.
		out = append(out, msg...)
	}
	return out
}

// The list has every container, the stopped ones too, by Compose project,
// service and name, with its state, restarts and times, and nothing that
// may hold a secret: no environment, command or other label.
func TestListContainers(t *testing.T) {
	q := containersQuerier(t)
	list, err := mux.Call(timeout(t), q.master, protocol.ListContainers, protocol.Empty{})
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	byName := map[string]protocol.Container{}
	for _, c := range list.Items {
		names = append(names, c.Name)
		byName[c.Name] = c
	}
	// The recorded engine's task's container has no name.
	long := strings.Repeat("n", protocol.MaxContainerText)
	if want := []string{"", "backup", long, "shop-db-1", "shop-web-1"}; !slices.Equal(names, want) || list.Truncated {
		t.Fatalf("the containers are %v", names)
	}
	web := byName["shop-web-1"]
	if web.ID != shopWebID || web.Image != "whoami:1" || web.State != "running" || web.Health != "healthy" || web.ExitCode != nil ||
		web.RestartCount == nil || *web.RestartCount != 4 || web.ComposeProject != "shop" || web.ComposeService != "web" ||
		web.StartedAt == nil || web.StartedAt.Hour() != 11 || web.FinishedAt == nil {
		t.Errorf("web is %+v", web)
	}
	if want := []protocol.ContainerPort{{HostIP: "0.0.0.0", HostPort: 8080, ContainerPort: 80, Protocol: "tcp"},
		{ContainerPort: 9000, Protocol: "tcp"}}; !slices.Equal(web.Ports, want) {
		t.Errorf("web's ports are %+v", web.Ports)
	}
	if db := byName["shop-db-1"]; db.State != "restarting" || db.FinishedAt != nil || db.Ports == nil {
		t.Errorf("db is %+v", db)
	}
	if b := byName["backup"]; b.State != "exited" || b.ExitCode == nil || *b.ExitCode != 3 || b.ComposeProject != "" {
		t.Errorf("backup is %+v", b)
	}
	if n := byName[long]; n.State != "created" || n.StartedAt != nil || n.ExitCode != nil {
		t.Errorf("the created one is %+v", n)
	}
	if b, _ := json.Marshal(list); strings.Contains(string(b), "hunter2") {
		t.Errorf("the list has a secret: %s", b)
	}
}

// A restart restarts a running container, and one that restarts, and
// never starts one that doesn't run; a name or an ID's prefix is refused.
func TestRestartContainer(t *testing.T) {
	q := containersQuerier(t)
	restart := func(id string) (protocol.Container, error) {
		return mux.Call(timeout(t), q.master, protocol.RestartContainer, protocol.ContainerRequest{ContainerID: id})
	}
	c, err := restart(shopWebID)
	if err != nil || c.ID != shopWebID || c.Name != "shop-web-1" || c.State != "running" || c.StartedAt.Hour() != 12 ||
		c.ComposeProject != "shop" {
		t.Errorf("the restart answered %+v, %v", c, err)
	}
	if _, err := restart(shopDBID); err != nil || q.engine.Container(shopDBID).Restarted != 1 {
		t.Errorf("the restart of a restarting container = %v", err)
	}
	for id, code := range map[string]string{backupID: protocol.CodeConflict, unstartedID: protocol.CodeConflict,
		strings.Repeat("ee", 32): protocol.CodeNotFound, "shop-web-1": protocol.CodeBadRequest, shopWebID[:12]: protocol.CodeBadRequest,
		"../" + shopWebID: protocol.CodeBadRequest} {
		if _, err := restart(id); !isCode(err, code) {
			t.Errorf("the restart of %s = %v, want %s", id, err, code)
		}
	}
	if q.engine.Container(shopWebID).Restarted != 1 || q.engine.Container(backupID).Restarted != 0 ||
		q.engine.Container(unstartedID).Restarted != 0 {
		t.Error("the engine restarted another container")
	}
}

func isCode(err error, code string) bool {
	pe, ok := errors.AsType[*protocol.Error](err)
	return ok && pe.Code == code
}

// A container's logs stream as a task's, without a task or a node, of a
// stopped container too.
func TestContainerLogs(t *testing.T) {
	q := containersQuerier(t)
	read := func(req protocol.ContainerLogsRequest) (string, error) {
		st, err := mux.Open(timeout(t), q.master, protocol.ContainerLogs, req)
		if err != nil {
			t.Fatal(err)
		}
		text := ""
		for {
			b, err := st.Recv()
			if errors.Is(err, io.EOF) {
				_, err := st.End()
				return text, err
			}
			if err != nil {
				return text, err
			}
			for _, l := range b.Lines {
				if l.TaskID != "" || l.NodeID != "" || l.Stream != protocol.StreamStdout || l.TS.IsZero() {
					t.Errorf("a line is %+v", l)
				}
				text += l.Text + "|"
			}
		}
	}
	both := []string{protocol.StreamStdout, protocol.StreamStderr}
	for id, want := range map[string]string{shopWebID: "one|two|", backupID: "done|"} {
		if got, err := read(protocol.ContainerLogsRequest{ContainerID: id, Streams: both}); err != nil || got != want {
			t.Errorf("the logs of %s are %q, %v, want %q", id, got, err, want)
		}
	}
	for name, tt := range map[string]struct {
		req  protocol.ContainerLogsRequest
		code string
	}{
		"no container": {protocol.ContainerLogsRequest{ContainerID: strings.Repeat("ee", 32), Streams: both}, protocol.CodeNotFound},
		"a name":       {protocol.ContainerLogsRequest{ContainerID: "backup", Streams: both}, protocol.CodeBadRequest},
		"no stream":    {protocol.ContainerLogsRequest{ContainerID: shopWebID}, protocol.CodeBadRequest},
		"a bad tail":   {protocol.ContainerLogsRequest{ContainerID: shopWebID, Streams: both, Tail: new(-1)}, protocol.CodeBadRequest},
	} {
		if _, err := read(tt.req); !isCode(err, tt.code) {
			t.Errorf("%s = %v, want %s", name, err, tt.code)
		}
	}
}

// A session runs in any running container, by its full ID, as a task's:
// never privileged, with nothing of the environment.
func TestDockerSession(t *testing.T) {
	q := containersQuerier(t)
	q.engine.SetExec(func(s *swarmtest.ExecSession) { _, _ = s.Write([]byte("hi")); s.Exit(7) })
	openOn := func(req protocol.SessionRequest) (*session, error) {
		st, err := mux.Open(timeout(t), q.master, protocol.DockerSession, req)
		if err != nil {
			t.Fatal(err)
		}
		_, err = st.Recv()
		return st, err
	}
	st, err := openOn(protocol.SessionRequest{ContainerID: shopWebID, Command: []string{"sh"}})
	if err != nil {
		t.Fatal(err)
	}
	if out, end, err := rest(t, st); err != nil || end.ExitCode != 7 || strings.Join(out, "") != "stdout hi" {
		t.Errorf("the session ended with %q, %+v, %v", out, end, err)
	}
	if x := q.engine.Execs(); len(x) != 1 || x[0].ContainerID != shopWebID || x[0].Create.Privileged || len(x[0].Create.Env) != 0 {
		t.Errorf("the execs are %+v", x)
	}
	for name, tt := range map[string]struct {
		req  protocol.SessionRequest
		code string
	}{
		"stopped":      {protocol.SessionRequest{ContainerID: backupID, Command: []string{"sh"}}, protocol.CodeConflict},
		"gone":         {protocol.SessionRequest{ContainerID: strings.Repeat("ee", 32), Command: []string{"sh"}}, protocol.CodeNotFound},
		"a name":       {protocol.SessionRequest{ContainerID: "backup", Command: []string{"sh"}}, protocol.CodeBadRequest},
		"with a task":  {protocol.SessionRequest{TaskID: recTask, ContainerID: shopWebID, Command: []string{"sh"}}, protocol.CodeBadRequest},
		"no command":   {protocol.SessionRequest{ContainerID: shopWebID}, protocol.CodeBadRequest},
		"a bad resize": {protocol.SessionRequest{ContainerID: shopWebID, Command: []string{"sh"}, TTY: true}, protocol.CodeBadRequest},
	} {
		if _, err := openOn(tt.req); !isCode(err, tt.code) {
			t.Errorf("%s = %v, want %s", name, err, tt.code)
		}
	}
	// swarm.container_session never takes a container without a task.
	if _, err := open(timeout(t), q, protocol.SessionRequest{ContainerID: shopWebID, Command: []string{"sh"}}); !isCode(err, protocol.CodeBadRequest) {
		t.Errorf("a swarm session without a task = %v", err)
	}
}

// An engine whose socket refuses the worker's user is docker_access_denied,
// and one that nobody serves docker_unavailable; the facts tell them apart
// too.
func TestDockerAccess(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root may open any socket")
	}
	dir, err := os.MkdirTemp("", "sock")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	path := filepath.Join(dir, "docker.sock")
	l, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", path)
	if err != nil {
		t.Fatal(err)
	}
	cli := filepath.Join(dir, "docker")
	if err := os.WriteFile(cli, []byte("#!/bin/sh\necho 29.1.0\n"), 0o700); err != nil { //nolint:gosec // G306: a fake CLI, which runs.
		t.Fatal(err)
	}
	d, err := swarm.New(swarm.Options{Host: "unix://" + path, DockerCLI: cli})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	check := func(what string, denied bool, code string) {
		t.Helper()
		var f protocol.Facts
		d.Facts(t.Context(), &f)
		if f.Docker != (protocol.DockerFacts{State: protocol.DockerUnreachable, AccessDenied: denied}) {
			t.Errorf("%s: the facts are %+v", what, f.Docker)
		}
		q := &querier{t: t, master: serve(t, d)}
		if _, err := mux.Call(timeout(t), q.master, protocol.ListContainers, protocol.Empty{}); !isCode(err, code) {
			t.Errorf("%s: the list = %v, want %s", what, err, code)
		}
	}
	if err := os.Chmod(path, 0); err != nil {
		t.Fatal(err)
	}
	check("a refused user", true, protocol.CodeDockerAccessDenied)
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	l.(*net.UnixListener).SetUnlinkOnClose(false)
	_ = l.Close()
	check("an engine that's down", false, protocol.CodeDockerUnavailable)
}
