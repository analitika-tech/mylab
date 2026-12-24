package swarm_test

import (
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/analitika-tech/mylab/internal/worker/swarm/swarmtest"
	"github.com/analitika-tech/mylab/protocol"
	"github.com/analitika-tech/mylab/protocol/mux"
)

// remove runs a removal of the stack hello, and returns its output and
// its end.
func (d *deployer) remove(ctx context.Context) (string, protocol.RemoveStackEnd, error) {
	d.t.Helper()
	st, err := mux.Open(ctx, d.master, protocol.RemoveStack, protocol.RemoveStackRequest{Stack: "hello"})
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
			return out.String(), protocol.RemoveStackEnd{}, err
		}
		out.WriteString(item.Text)
	}
}

// stack seeds the engine with the stack hello's objects, an external
// network, a secret without labels, and another stack's service.
func stack(e *swarmtest.Engine) {
	hello := map[string]string{"com.docker.stack.namespace": "hello"}
	managed := map[string]string{"com.docker.stack.namespace": "hello", "mylab.managed": "true"}
	e.AddObject(swarmtest.Object{Kind: "service", Name: "hello_web", Labels: hello})
	e.AddObject(swarmtest.Object{Kind: "service", Name: "hello_db", Labels: hello})
	e.AddObject(swarmtest.Object{Kind: "network", Name: "hello_default", Labels: hello})
	e.AddObject(swarmtest.Object{Kind: "config", Name: "hello_app_000000000001", Labels: managed})
	e.AddObject(swarmtest.Object{Kind: "secret", Name: "hello_pw_00000000000a", Labels: managed})
	e.AddObject(swarmtest.Object{Kind: "network", Name: "proxy"})
	e.AddObject(swarmtest.Object{Kind: "secret", Name: "shared_tls"})
	e.AddObject(swarmtest.Object{Kind: "service", Name: "other_web", Labels: map[string]string{
		"com.docker.stack.namespace": "other",
	}})
}

func names(e *swarmtest.Engine, kind string) []string {
	var out []string
	for _, o := range e.Objects(kind) {
		out = append(out, o.Name)
	}
	return out
}

// A removal removes the stack's services, then its networks, waiting while
// one still has endpoints, then its configs and secrets, and nothing else:
// an external network, an unlabelled secret and another stack's service
// stay.
func TestRemove(t *testing.T) {
	d := newDeployer(t, script{})
	stack(d.engine)
	d.engine.FailRemovals("hello_default", 3)
	out, end, err := d.remove(timeout(t))
	if err != nil {
		t.Fatalf("the removal ended with %v, after %q", err, out)
	}
	want := protocol.Removed{
		Services: []string{"hello_db", "hello_web"}, Networks: []string{"hello_default"},
		Configs: []string{"hello_app_000000000001"}, Secrets: []string{"hello_pw_00000000000a"},
	}
	slices.Sort(end.Removed.Services)
	if !slices.Equal(end.Removed.Services, want.Services) || !slices.Equal(end.Removed.Networks, want.Networks) ||
		!slices.Equal(end.Removed.Configs, want.Configs) || !slices.Equal(end.Removed.Secrets, want.Secrets) {
		t.Errorf("the removal removed %+v", end.Removed)
	}
	for _, line := range []string{"Removing service hello_web\n", "Removing network hello_default\n",
		"Waiting for the network hello_default to be free: ", "Removing config hello_app_000000000001\n",
		"Removing secret hello_pw_00000000000a\n", "Removed the stack hello: volumes stay"} {
		if !strings.Contains(out, line) {
			t.Errorf("the output doesn't have %q: %q", line, out)
		}
	}
	if strings.Index(out, "Removing service") > strings.Index(out, "Removing network") ||
		strings.Index(out, "Removing network") > strings.Index(out, "Removing config") {
		t.Errorf("the removal's order is wrong: %q", out)
	}
	if got := names(d.engine, "network"); !slices.Equal(got, []string{"proxy"}) {
		t.Errorf("the networks left are %v", got)
	}
	if got := names(d.engine, "secret"); !slices.Equal(got, []string{"shared_tls"}) {
		t.Errorf("the secrets left are %v", got)
	}
	if got := names(d.engine, "service"); !slices.Equal(got, []string{"other_web"}) {
		t.Errorf("the services left are %v", got)
	}
}

// A stack that isn't in the cluster is removed at once.
func TestRemoveNothing(t *testing.T) {
	d := newDeployer(t, script{})
	out, end, err := d.remove(timeout(t))
	if err != nil || out != "stack hello isn't in the cluster\n" || len(end.Removed.Services) != 0 {
		t.Errorf("the removal said %q, and ended %+v, %v", out, end, err)
	}
}

// A node that isn't a manager answers not_manager, and removes nothing.
func TestRemoveNotManager(t *testing.T) {
	d := newDeployer(t, script{})
	stack(d.engine)
	d.engine.SetSwarm(swarmtest.Swarm{State: "active", NodeID: "n2"})
	_, _, err := d.remove(timeout(t))
	checkCode(t, "a removal on a worker node", err, protocol.CodeNotManager)
	if got := names(d.engine, "service"); len(got) != 3 {
		t.Errorf("the services are %v", got)
	}
}

// A removal that reaches its deadline ends with deadline_exceeded, which
// lists what's left.
func TestRemoveDeadline(t *testing.T) {
	d := newDeployer(t, script{})
	stack(d.engine)
	d.engine.FailRemovals("hello_default", 1000)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	out, _, err := d.remove(ctx)
	pe, ok := errors.AsType[*protocol.Error](err)
	if !ok || pe.Code != protocol.CodeDeadlineExceeded || !strings.Contains(pe.Message, "network hello_default") ||
		strings.Contains(pe.Message, "hello_web") {
		t.Errorf("the removal ended with %v", err)
	}
	if !strings.Contains(out, "Still in the cluster at the deadline: network hello_default, config hello_app_000000000001") {
		t.Errorf("the output is %q", out)
	}
}
