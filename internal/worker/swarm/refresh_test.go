package swarm_test

import (
	"errors"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/analitika-tech/myLab/internal/worker/swarm/swarmtest"
	"github.com/analitika-tech/myLab/protocol"
	"github.com/analitika-tech/myLab/protocol/mux"
)

// The digests of the refresh tests: the lab's recorded rec_web's, and a
// new one.
const (
	recWebDigest = "sha256:fb8458a97e9695115b0367e5ecf2a1a72de48b306acccccd01455b46334d2300"
	newDigest    = "sha256:1111111111111111111111111111111111111111111111111111111111111111"
)

// refresher is a deployer whose engine replays the dev lab's recorded
// services.
func refresher(t *testing.T, s script) *deployer {
	t.Helper()
	d := newDeployer(t, s)
	if err := d.engine.Replay("swarmtest/testdata/lab"); err != nil {
		t.Fatal(err)
	}
	return d
}

// refresh runs swarm.refresh_service, and returns its output and end.
func (d *deployer) refresh(req protocol.RefreshServiceRequest) (string, protocol.RefreshServiceEnd, error) {
	d.t.Helper()
	st, err := mux.Open(timeout(d.t), d.master, protocol.RefreshService, req)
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
			return out.String(), protocol.RefreshServiceEnd{}, err
		}
		out.WriteString(item.Text)
	}
}

// A refresh updates the service, through the Engine API, to the image of
// its label, never one of the request, which the registry resolves to the
// digest that it has now, with the request's credentials of the image's
// registry, and waits until the update has rolled. It ends with the
// digests before and after, which its last line names.
func TestRefresh(t *testing.T) {
	d := refresher(t, script{})
	d.engine.SetDigest("registry:5000/whoami:v1.12.0", newDigest)
	out, end, err := d.refresh(protocol.RefreshServiceRequest{ServiceID: webID, RegistryAuth: []protocol.RegistryAuth{
		{Host: "ghcr.io", Username: "someone", Password: "another-password"},
		{Host: "registry:5000", Username: "lab", Password: "fake-password"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if end.Image != "registry:5000/whoami:v1.12.0" || end.DigestBefore == nil || *end.DigestBefore != recWebDigest ||
		end.DigestAfter == nil || *end.DigestAfter != newDigest || !end.Changed {
		t.Errorf("the end is %+v", end)
	}
	updates := d.engine.Updates()
	if len(updates) != 1 || updates[0].Image != "registry:5000/whoami:v1.12.0@"+newDigest || updates[0].AuthUsername != "lab" ||
		updates[0].Version == "" {
		t.Errorf("the engine got the updates %+v", updates)
	}
	if users := d.engine.DistributionUsers(); !slices.Equal(users, []string{"lab"}) {
		t.Errorf("the registry was asked with %q", users)
	}
	if strings.Contains(out, "fake-password") || !strings.Contains(out, "\nrec_web: completed\n") {
		t.Errorf("the output is %q", out)
	}
	lines := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
	if last := lines[len(lines)-1]; last != "rec_web: updated registry:5000/whoami:v1.12.0 from "+recWebDigest+" to "+newDigest {
		t.Errorf("the last line is %q", last)
	}
	var args []string
	if d.recorded("args.json", &args) {
		t.Errorf("the docker CLI ran: %q", args)
	}
}

// A refresh whose tag still names the running image ends unchanged, and
// starts no update; one whose update pauses is docker_error; one whose
// registry can't be reached says so, and leaves the service unpinned, as
// docker's CLI warns.
func TestRefreshUnchanged(t *testing.T) {
	d := refresher(t, script{})
	d.engine.SetDigest("registry:5000/whoami:v1.12.0", recWebDigest)
	out, end, err := d.refresh(protocol.RefreshServiceRequest{ServiceID: webID})
	if err != nil {
		t.Fatal(err)
	}
	if end.Changed || end.DigestBefore == nil || *end.DigestBefore != recWebDigest || end.DigestAfter == nil ||
		*end.DigestAfter != recWebDigest || strings.Contains(out, "rec_web: updating") || strings.Contains(out, "rec_web: completed") {
		t.Errorf("the end is %+v, the output %q", end, out)
	}
	if !strings.HasSuffix(out, "rec_web: unchanged: registry:5000/whoami:v1.12.0 still names "+recWebDigest+
		", and no task restarted\n") {
		t.Errorf("the output is %q", out)
	}

	d = refresher(t, script{})
	d.engine.SetDigest("registry:5000/whoami:v1.12.0", newDigest)
	d.engine.SetUpdateEnd("paused", "update paused due to failure or early termination of task x")
	out, _, err = d.refresh(protocol.RefreshServiceRequest{ServiceID: webID})
	checkCode(t, "a paused update", err, protocol.CodeDockerError)
	if !strings.Contains(out, "\nrec_web: paused: update paused due to failure or early termination of task x\n") {
		t.Errorf("a paused update's output is %q", out)
	}

	d = refresher(t, script{})
	out, end, err = d.refresh(protocol.RefreshServiceRequest{ServiceID: webID})
	if err != nil || !end.Changed || end.DigestAfter != nil || !strings.Contains(out, "could not be accessed on a registry") {
		t.Errorf("without the registry = %+v, %q, %v", end, out, err)
	}
}

// A refresh needs a service of a stack, named by its ID, on a manager.
func TestRefreshRefuses(t *testing.T) {
	d := refresher(t, script{})
	for name, c := range map[string]struct {
		req  protocol.RefreshServiceRequest
		code string
	}{
		"a name":            {protocol.RefreshServiceRequest{ServiceID: "rec_web"}, protocol.CodeBadRequest},
		"an unknown ID":     {protocol.RefreshServiceRequest{ServiceID: "0000000000000000000000000"}, protocol.CodeNotFound},
		"no stack's labels": {protocol.RefreshServiceRequest{ServiceID: plainID}, protocol.CodeBadRequest},
		"a credential without a host": {protocol.RefreshServiceRequest{ServiceID: webID,
			RegistryAuth: []protocol.RegistryAuth{{Username: "lab", Password: "x"}}}, protocol.CodeBadRequest},
	} {
		_, _, err := d.refresh(c.req)
		checkCode(t, name, err, c.code)
	}
	var args []string
	if d.recorded("args.json", &args) {
		t.Errorf("the CLI ran: %q", args)
	}
	d.engine.SetSwarm(swarmtest.Swarm{State: "active", NodeID: "n2"})
	_, _, err := d.refresh(protocol.RefreshServiceRequest{ServiceID: webID})
	checkCode(t, "on a worker node", err, protocol.CodeNotManager)
}
