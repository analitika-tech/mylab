package inventory_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/analitika-tech/myLab/internal/master/gateway"
	"github.com/analitika-tech/myLab/internal/master/inventory"
	"github.com/analitika-tech/myLab/internal/master/rbac"
	"github.com/analitika-tech/myLab/internal/master/testworld"
)

// setVersion sets the version that the worker last connected with.
func (e *env) setVersion(workerID, version string) {
	e.t.Helper()
	e.exec("UPDATE workers SET worker_version = ? WHERE id = ?", version, workerID)
}

// outdated returns the worker_outdated items.
func outdated(inv inventory.Inventory) []inventory.Item {
	var out []inventory.Item
	for _, it := range inv.Attention.Items {
		if it.Code == inventory.WorkerOutdated {
			out = append(out, it)
		}
	}
	return out
}

// Workers older than the master, in SemVer's order, give one item for the
// project, which names each with its version, and the master's, and whose
// command installs the master's version (INV-03). Workers of the master's
// version, or newer, give none, and development builds are left out.
func TestWorkerOutdated(t *testing.T) {
	e := newEnv(t)
	e.s.MasterVersion = "0.1.0-dev.120"
	vm2, vm3 := e.addServer("vm-2", "worker"), e.addServer("vm-3", "worker")
	w2, w3 := e.addWorker(vm2, "b"), e.addWorker(vm3, "c")
	e.setVersion(e.worker, "0.1.0-dev.105")
	e.setVersion(w2, "0.1.0-dev.105")
	e.setVersion(w3, "0.1.0-dev.120")
	items := outdated(e.get(e.ctx))
	if len(items) != 1 {
		t.Fatalf("the items are %+v", items)
	}
	const want = "The workers of vm-1 (0.1.0-dev.105) and vm-2 (0.1.0-dev.105) are older than the master, 0.1.0-dev.120: " +
		"what newer workers send, such as the services' ports and networks, may be unknown until worker-install installs " +
		"the master's version."
	it := items[0]
	if it.Message != want || it.Resource != nil || it.Command != "labctl run worker-install --builtin --follow --project "+e.project ||
		it.Permission != rbac.PlaybookRunsExecute {
		t.Errorf("the item is %+v", it)
	}
	if _, md := render(t, e.get(e.ctx)); !strings.Contains(md, "| worker_outdated | the project | "+want+" |") {
		t.Errorf("the document doesn't have the item:\n%s", md)
	}

	// One worker.
	e.setVersion(w2, "0.1.0-dev.121")
	if items := outdated(e.get(e.ctx)); len(items) != 1 ||
		!strings.HasPrefix(items[0].Message, "The worker of vm-1 (0.1.0-dev.105) is older than the master, 0.1.0-dev.120:") {
		t.Errorf("the items are %+v", items)
	}

	// An operator lacks join_tokens.manage, which worker-install needs too.
	operator := e.w.User(t)
	e.w.Bind(t, e.project, operator, rbac.OperatorRole)
	if items := outdated(e.get(testworld.As(t.Context(), operator))); len(items) != 1 || items[0].Permission != rbac.JoinTokensManage {
		t.Errorf("an operator's items are %+v", items)
	}

	for name, c := range map[string]struct {
		master  string
		workers []string // vm-1's, vm-2's and vm-3's
	}{
		"all of the master's version":     {"0.1.0-dev.120", []string{"0.1.0-dev.120", "0.1.0-dev.120", "0.1.0-dev.120"}},
		"newer than the master":           {"0.1.0-dev.120", []string{"0.1.0-dev.130", "0.1.0", "0.1.1-dev.2"}},
		"a release after its pre-release": {"0.1.0", []string{"0.1.0", "0.1.0", "0.1.0"}},
		"development builds":              {"0.1.0-dev.120", []string{"0.0.0-dev", "4f2c9e1", "0.1.0-dev.120"}},
		"a master built for development":  {"0.0.0-dev", []string{"0.1.0-dev.105", "0.1.0-dev.105", "0.1.0-dev.105"}},
		"a master that isn't SemVer":      {"4f2c9e1", []string{"0.1.0-dev.105", "0.1.0-dev.105", "0.1.0-dev.105"}},
	} {
		t.Run(name, func(t *testing.T) {
			e.s.MasterVersion = c.master
			for i, w := range []string{e.worker, w2, w3} {
				e.setVersion(w, c.workers[i])
			}
			if items := outdated(e.get(e.ctx)); len(items) != 0 {
				t.Errorf("the items are %+v", items)
			}
		})
	}

	// A pre-release is older than its release.
	e.s.MasterVersion = "0.1.0"
	e.setVersion(w3, "0.1.0-rc.1")
	if items := outdated(e.get(e.ctx)); len(items) != 1 || !strings.Contains(items[0].Message, "vm-3 (0.1.0-rc.1)") {
		t.Errorf("the items are %+v", items)
	}
}

// Where the services' ports, networks or image digests are unknown because
// the worker that answered is too old to send them, the inventory says so,
// with both versions; a worker that sends them leaves none unknown.
func TestUnknownFields(t *testing.T) {
	for name, c := range map[string]struct {
		version string
		want    []inventory.UnknownField
	}{
		"before MON-05": {"0.1.0-dev.105", []inventory.UnknownField{
			{Field: "ports", WorkerVersion: "0.1.0-dev.105", Since: "0.1.0-dev.117"},
			{Field: "networks", WorkerVersion: "0.1.0-dev.105", Since: "0.1.0-dev.117"},
		}},
		"before MON-04": {"0.1.0-dev.90", []inventory.UnknownField{
			{Field: "image_digest", WorkerVersion: "0.1.0-dev.90", Since: "0.1.0-dev.98"},
			{Field: "ports", WorkerVersion: "0.1.0-dev.90", Since: "0.1.0-dev.117"},
			{Field: "networks", WorkerVersion: "0.1.0-dev.90", Since: "0.1.0-dev.117"},
		}},
		"MON-05's":            {"0.1.0-dev.117", nil},
		"a development build": {"0.0.0-dev", nil},
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			// The fake cluster's answers come from the worker w.
			e.conns["w"] = gateway.Info{WorkerID: "w", WorkerVersion: c.version}
			if c.want != nil {
				e.cluster.services[0].Ports, e.cluster.services[0].Networks = nil, nil
				if c.version == "0.1.0-dev.90" {
					e.cluster.services[0].ImageDigest = nil
				}
			}
			inv := e.get(e.ctx)
			if !slices.Equal(inv.ServicesUnknown, c.want) {
				t.Errorf("the unknown fields are %+v, want %+v", inv.ServicesUnknown, c.want)
			}
			js, md := render(t, inv)
			if c.want == nil {
				if !strings.Contains(js, `"unknown_fields":[]`) || strings.Contains(md, "unknown: the worker is") {
					t.Errorf("the inventory says that fields are unknown:\n%s", md)
				}
				return
			}
			why := "unknown: the worker is " + c.version + ", and this needs 0.1.0-dev.117"
			if !strings.Contains(md, " | "+why+" | "+why+" | ") {
				t.Errorf("the document doesn't say why the ports and networks are unknown:\n%s", md)
			}
			if !strings.Contains(js, `{"field":"ports","worker_version":"`+c.version+`","needs":"0.1.0-dev.117"}`) {
				t.Errorf("the JSON doesn't say why the ports are unknown:\n%s", js)
			}
			if c.version == "0.1.0-dev.90" && !strings.Contains(md, "unknown: the worker is 0.1.0-dev.90, and this needs 0.1.0-dev.98") {
				t.Errorf("the document doesn't say why the digest is unknown:\n%s", md)
			}
		})
	}
}
