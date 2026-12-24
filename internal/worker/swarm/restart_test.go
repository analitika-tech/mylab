package swarm_test

import (
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/analitika-tech/mylab/internal/worker/swarm/swarmtest"
	"github.com/analitika-tech/mylab/protocol"
	"github.com/analitika-tech/mylab/protocol/mux"
)

// restart runs swarm.restart_service, and returns its output and end.
func (d *deployer) restart(req protocol.RestartServiceRequest) (string, protocol.RestartServiceEnd, error) {
	d.t.Helper()
	st, err := mux.Open(timeout(d.t), d.master, protocol.RestartService, req)
	if err != nil {
		d.t.Fatal(err)
	}
	var out strings.Builder
	for {
		item, err := st.Recv()
		if errors.Is(err, io.EOF) {
			end, err := st.End()
			return out.String(), end, err
		}
		if err != nil {
			return out.String(), protocol.RestartServiceEnd{}, err
		}
		out.WriteString(item.Text)
	}
}

// A restart updates the service with its TaskTemplate.ForceUpdate plus
// one, and nothing else of its spec: the image stays as it's pinned, the
// registry isn't asked, and no credentials go with it. It says how Swarm
// replaces the tasks, waits until the update has rolled, and ends with
// the counter.
func TestRestart(t *testing.T) {
	d := refresher(t, script{})
	out, end, err := d.restart(protocol.RestartServiceRequest{ServiceID: webID})
	if err != nil {
		t.Fatal(err)
	}
	if end.ForceUpdate != 1 {
		t.Errorf("the end is %+v", end)
	}
	updates := d.engine.Updates()
	if len(updates) != 1 || updates[0].ForceUpdate != 1 || updates[0].AuthUsername != "" || updates[0].Version == "" ||
		updates[0].Image != "registry:5000/whoami:v1.12.0@"+recWebDigest {
		t.Errorf("the engine got the updates %+v", updates)
	}
	if users := d.engine.DistributionUsers(); len(users) != 0 {
		t.Errorf("the registry was asked, with %q", users)
	}
	for _, want := range []string{
		"restarting rec_web: Swarm replaces its tasks as its update_config says: order start-first, 1 at a time, delay 2s\n",
		"\nrec_web: completed\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the output %q has no %q", out, want)
		}
	}
	if !strings.HasSuffix(out, "\nrec_web: restarted\n") {
		t.Errorf("the output is %q", out)
	}
	var args []string
	if d.recorded("args.json", &args) {
		t.Errorf("the docker CLI ran: %q", args)
	}

	// A global service restarts as well, node by node, as Swarm's defaults
	// say without an update_config.
	out, end, err = d.restart(protocol.RestartServiceRequest{ServiceID: agentID})
	if err != nil || end.ForceUpdate != 1 ||
		!strings.Contains(out, "restarting rec_agent: Swarm replaces its tasks as its update_config says: order stop-first, 1 at a time, delay 0s\n") {
		t.Errorf("a global service's restart = %+v, %q, %v", end, out, err)
	}

	// A restart's update that pauses is docker_error.
	d = refresher(t, script{})
	d.engine.SetUpdateEnd("paused", "update paused due to failure or early termination of task x")
	out, _, err = d.restart(protocol.RestartServiceRequest{ServiceID: webID})
	checkCode(t, "a paused update", err, protocol.CodeDockerError)
	if !strings.Contains(out, "\nrec_web: paused: update paused due to failure or early termination of task x\n") {
		t.Errorf("a paused update's output is %q", out)
	}
}

// A restart needs a service of a stack, named by its ID, on a manager.
func TestRestartRefuses(t *testing.T) {
	d := refresher(t, script{})
	for name, c := range map[string]struct {
		req  protocol.RestartServiceRequest
		code string
	}{
		"a name":            {protocol.RestartServiceRequest{ServiceID: "rec_web"}, protocol.CodeBadRequest},
		"an unknown ID":     {protocol.RestartServiceRequest{ServiceID: "0000000000000000000000000"}, protocol.CodeNotFound},
		"no stack's labels": {protocol.RestartServiceRequest{ServiceID: plainID}, protocol.CodeBadRequest},
	} {
		_, _, err := d.restart(c.req)
		checkCode(t, name, err, c.code)
	}
	if updates := d.engine.Updates(); len(updates) != 0 {
		t.Errorf("the engine got the updates %+v", updates)
	}
	d.engine.SetSwarm(swarmtest.Swarm{State: "active", NodeID: "n2"})
	_, _, err := d.restart(protocol.RestartServiceRequest{ServiceID: webID})
	checkCode(t, "on a worker node", err, protocol.CodeNotManager)
}
