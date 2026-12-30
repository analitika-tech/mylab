package integration_test

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/analitika-tech/mylab/internal/master/api"
	"github.com/analitika-tech/mylab/internal/master/containers"
	"github.com/analitika-tech/mylab/internal/master/containers/containersapi"
	"github.com/analitika-tech/mylab/internal/master/containersessions"
	"github.com/analitika-tech/mylab/internal/master/containersessions/containersessionsapi"
	"github.com/analitika-tech/mylab/internal/master/orchestrator"
	"github.com/analitika-tech/mylab/internal/master/projects"
	"github.com/analitika-tech/mylab/internal/master/registries"
	"github.com/analitika-tech/mylab/internal/master/servers"
	"github.com/analitika-tech/mylab/internal/master/servicelogs"
	"github.com/analitika-tech/mylab/internal/master/servicelogs/servicelogsapi"
	"github.com/analitika-tech/mylab/internal/master/streams"
	"github.com/analitika-tech/mylab/internal/master/variables"
	"github.com/analitika-tech/mylab/internal/worker/swarm/swarmtest"
	"github.com/analitika-tech/mylab/protocol"
)

// newContainerLab is a lab whose project is of the type, and whose master
// serves the containers of its servers, their logs and their sessions.
func newContainerLab(t *testing.T, clusterType string) *lab {
	t.Helper()
	l := newLabOf(t, clusterType, func(l *lab, a *api.API) {
		log := slog.New(slog.DiscardHandler)
		w := l.w
		prj := projects.New(w.DB, w.RBAC, w.Keyring, w.Audit)
		regs := registries.New(w.DB, w.RBAC, w.Keyring, w.Audit)
		vars := variables.New(w.DB, w.RBAC, w.Keyring, w.Audit, prj, regs, l.keys)
		docker := orchestrator.NewDocker(l.gw, servers.New(w.DB, w.RBAC, l.keys, w.Audit), "1.4.0", log)
		guards := streams.New(l.sessions, w.RBAC, nil, log)
		containersapi.RegisterContainers(a, containers.New(containers.Deps{DB: w.DB, RBAC: w.RBAC, Projects: prj,
			Docker: docker, Audit: w.Audit, Log: log}))
		servicelogsapi.RegisterContainerLogs(a, servicelogs.New(servicelogs.Deps{RBAC: w.RBAC, Projects: prj, MaskSets: vars,
			Streams: guards, DownloadMaxBytes: 1 << 20, Docker: docker, Log: log}))
		containersessionsapi.RegisterSessions(a, containersessions.New(containersessions.Deps{
			DB: w.DB, RBAC: w.RBAC, Projects: prj, Docker: docker, Streams: guards, Audit: w.Audit,
			Publisher: containersessionsapi.NewPublisher(l.broker), Log: log,
		}, defaultConfig))
	})
	l.engine.AddContainer(swarmtest.Container{ID: sessContainer, Name: "shop-web-1", Image: "nginx:1.29", Running: true,
		TTY: true, Logs: []byte("2026-12-08T16:00:00.000000001Z ready\r\n"), Env: []string{"DB_PASSWORD=hunter2-91c4"},
		Labels: map[string]string{"com.docker.compose.project": "shop", "com.docker.compose.service": "web"}})
	l.engine.AddContainer(swarmtest.Container{ID: sessContainer2, Name: "shop-db-1", Image: "postgres:18",
		Labels: map[string]string{"com.docker.compose.project": "shop", "com.docker.compose.service": "db"}})
	l.startWorker()
	l.waitFor(5*time.Second, "connected", connected)
	return l
}

func (l *lab) problem(method, path string) string {
	l.t.Helper()
	status, b := l.call(method, path, nil)
	var p struct{ Code string }
	_ = json.Unmarshal(b, &p)
	return http.StatusText(status) + " " + p.Code
}

// A bare-metal project's containers, through a real gateway and worker:
// listed, without their environment, read, restarted, and entered, each
// session recorded and audited; and what the worker serves is that and
// nothing of a cluster's.
func TestServerContainersEndToEnd(t *testing.T) {
	l := newContainerLab(t, "bare-metal")
	wk := l.worker()
	want := []string{protocol.CmdCoreGetCapabilities, protocol.CmdDockerContainerLogs, protocol.CmdDockerContainerSession,
		protocol.CmdDockerListContainers, protocol.CmdDockerRestartContainer}
	slices.Sort(want)
	if got := slices.Sorted(slices.Values(wk.Capabilities)); !slices.Equal(got, want) {
		t.Errorf("a bare-metal project's worker serves %v, want %v", got, want)
	}

	status, b := l.call(http.MethodGet, "/containers", nil)
	var list containersapi.List
	if err := json.Unmarshal(b, &list); err != nil || status != http.StatusOK || len(list.Items) != 2 {
		t.Fatalf("the containers = %d %s", status, b)
	}
	db, web := list.Items[0], list.Items[1]
	if db.Name != "shop-db-1" || db.State != "exited" || web.Name != "shop-web-1" || web.State != "running" ||
		web.Compose == nil || web.Compose.Project != "shop" || web.Server.Name != "vm-1" || list.Servers[0].Error != nil {
		t.Errorf("the containers are %s", b)
	}
	if strings.Contains(string(b), "hunter2") || strings.Contains(string(b), "DB_PASSWORD") {
		t.Errorf("the list has the environment: %s", b)
	}

	one := "/servers/" + web.Server.ID + "/containers/"
	resp := l.do(http.MethodGet, one+web.ID+"/logs/download", nil)
	text, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if string(text) != "2026-12-08T16:00:00.000000001Z tty ready\n" ||
		!strings.HasPrefix(resp.Header.Get("Content-Disposition"), `attachment; filename="`+web.ID[:12]+`-`) {
		t.Errorf("the download is %q, %s", text, resp.Header.Get("Content-Disposition"))
	}

	if status, b := l.call(http.MethodPost, one+web.ID+"/restart", nil); status != http.StatusOK {
		t.Errorf("the restart = %d %s", status, b)
	}
	if c := l.engine.Container(web.ID); c.Restarted != 1 {
		t.Errorf("the engine restarted the container %d times", c.Restarted)
	}
	for path, want := range map[string]string{
		one + db.ID + "/restart":                                       "Conflict container_not_running",
		one + strings.Repeat("f", 64) + "/restart":                     "Not Found container_not_found",
		one + "shop-web-1/restart":                                     "Not Found container_not_found",
		"/servers/" + l.project + "/containers/" + web.ID + "/restart": "Not Found server_not_found",
	} {
		if got := l.problem(http.MethodPost, path); got != want {
			t.Errorf("POST %s = %s, want %s", path, got, want)
		}
	}
	if c := l.engine.Container(db.ID); c.Running || c.Restarted != 0 {
		t.Errorf("the stopped container is %+v", c)
	}

	l.engine.SetExec(echo)
	if _, err := l.dial(t.Context(), one+db.ID+"/session", l.session); err == nil {
		t.Error("a session opened in a stopped container")
	}
	c := l.open(t, one+web.ID+"/session", l.session, map[string]any{"command": []string{"sh"}})
	c.stdin("exit 3\r")
	if _, end := c.rest(); end["reason"] != "exited" || end["exit_code"] != float64(3) {
		t.Errorf("the session ended with %v", end)
	}
	deadline := time.Now().Add(10 * time.Second)
	var got struct {
		Items []containersessionsapi.ContainerSession
	}
	for (len(got.Items) == 0 || got.Items[0].EndReason == nil) && time.Now().Before(deadline) {
		_, b := l.call(http.MethodGet, "/container-sessions", nil)
		_ = json.Unmarshal(b, &got)
		time.Sleep(20 * time.Millisecond)
	}
	if s := got.Items[0]; s.Container == nil || s.Container.ID != web.ID || s.Container.Name != "shop-web-1" || s.Pod != nil ||
		s.Service != nil || s.TaskID != nil || s.NodeID != nil || s.EndReason == nil {
		t.Errorf("the session is %+v", s)
	}
	events := auditOf(t, l, c.id)
	if len(events) != 2 || !strings.Contains(events[0].Details, `"container":"shop-web-1"`) ||
		!strings.Contains(events[0].Details, `"container_id":"`+web.ID+`"`) {
		t.Errorf("the session's audit events are %+v", events)
	}
	if events := auditOf(t, l, web.ID); len(events) != 1 || events[0].Action != "container.restarted" {
		t.Errorf("the restart's audit events are %+v", events)
	}
}

// Another type's project has none of it: its API refuses, and its worker
// doesn't serve the commands.
func TestServerContainersOfSwarm(t *testing.T) {
	l := newContainerLab(t, "swarm")
	wk := l.worker()
	if slices.ContainsFunc(wk.Capabilities, func(c string) bool { return strings.HasPrefix(c, "docker.") }) ||
		!slices.Contains(wk.Capabilities, protocol.CmdSwarmListServices) {
		t.Errorf("a Swarm project's worker serves %v", wk.Capabilities)
	}
	one := "/servers/" + deref(wk.ServerID) + "/containers/" + sessContainer
	for _, path := range []string{"GET /containers", "GET " + one, "GET " + one + "/logs", "GET " + one + "/logs/download",
		"POST " + one + "/restart"} {
		method, p, _ := strings.Cut(path, " ")
		if got := l.problem(method, p); got != "Unprocessable Entity cluster_type_mismatch" {
			t.Errorf("%s = %s", path, got)
		}
	}
	if _, err := l.dial(t.Context(), one+"/session", l.session); err == nil || !strings.Contains(err.Error(), "422") {
		t.Errorf("a session in a Swarm project's container = %v", err)
	}
}
