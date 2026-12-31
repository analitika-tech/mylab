package web

import (
	"net/http"
	"strings"
	"testing"
	"time"
)

// overviewSnapshot returns the one event of the stream of p's overview, as
// the user with email, a snapshot, with its lines joined.
func overviewSnapshot(t *testing.T, api *fakeAPI, p *fakeProject, email string) string {
	t.Helper()
	b := newBrowser(t, Config{}, api, nil)
	b.cookies[sessionCookie] = api.signIn(email)
	events := streamEvents(b.getStream("/projects/"+p.id+"/overview/events", nil))
	if len(events) != 1 || !strings.HasPrefix(events[0], "id: 1\nevent: snapshot\n") {
		t.Fatalf("GET the overview's stream of %s, as %s: %q, want a snapshot", p.name, email, events)
	}
	return strings.ReplaceAll(events[0], "\ndata: ", "")
}

// The overview of every project type shows its servers' metrics (issue
// #20): the totals, and a card for each server, live, with or without a
// worker, a database server beside a cluster too.
func TestOverviewServerMetrics(t *testing.T) {
	for _, typ := range []string{clusterSwarm, clusterKubernetes, typeBareMetal, typeDatabase} {
		t.Run(typ, func(t *testing.T) {
			api := newFakeAPI().withAdmin().withMember()
			api.addUser(monitorEmail, "Mona Monitor", "")
			api.addRole(monitor, "project", []string{"project.read", "monitoring.read"})
			p := api.addProject("Lab", map[string][]string{monitorEmail: {monitor}})
			p.clusterType = typ
			b := signedInAs(t, api, adminEmail)
			overview := "/projects/" + p.id
			region := `sse-connect="` + overview + `/overview/events"`

			// Without a server, there's nothing to measure, and no stream.
			if rec := b.get(overview); strings.Contains(rec.Body.String(), region) {
				t.Error("the overview of a project without servers has the metrics")
			}

			key := api.addSSHKey(p, "deploy", "ssh-ed25519")
			var servers []*fakeServer
			for i, name := range []string{"vm-1", "vm-2", "vm-3", "db-1"} {
				address := "192.0.2.4" + string(rune('1'+i))
				api.addHost(address, name, "ssh-ed25519")
				servers = append(servers, api.addServer(p, name, address, key))
			}
			servers[3].clusterRole = clusterRoleDatabase
			v1 := fakeVitals(fakeCreated, 3*time.Second, 37.4, gib(16))
			v1["interfaces"], v1["interfaces_omitted"] = fakeInterfaces(), 0
			v1["filesystems"] = fakeDisks(gib(16), gib(340), true)
			wk := api.addWorker(p, servers[0], v1)
			gone := api.addWorker(p, servers[1], nil)
			gone.connected = false
			api.addWorker(p, servers[3], fakeVitals(fakeCreated, 2*time.Second, 12.6, gib(32)))

			// The page has the servers, which wait for the first snapshot.
			rec := b.get(overview)
			checkPage(t, "the overview", rec, http.StatusOK, "Resources", "Servers", waitingForSnapshot)
			checkHTML(t, "the overview", rec, region, `<article id="server-`+servers[2].id+`"`)

			snap := overviewSnapshot(t, api, p, adminEmail)
			for _, want := range []string{
				"25 % of 8 cores", "6.2 GiB of 16 GiB (39 %)", "Storage of 3 filesystems", "388 GiB of 528 GiB (140 GiB free)",
				"have reported their vitals: 2 of 4 servers.",
				"37 % of 4 cores", "/srv/e2e-data", "340 GiB of 400 GiB (60 GiB free)", "10.213.0.11/24", "192.0.2.41",
				`<article id="server-` + servers[3].id + `"`, "13 % of 4 cores",
				"The worker isn&#39;t connected.", "Disconnected", "The server has no worker.", "No worker",
				`href="` + overview + "/workers/" + wk.id + `"`, `href="` + overview + "/servers/" + servers[0].id + `"`,
			} {
				if !strings.Contains(snap, want) {
					t.Errorf("the snapshot doesn't contain %s", want)
				}
			}

			// The monitor, without workers.read, sees no metrics, and their
			// stream ends at once.
			if rec := signedInAs(t, api, monitorEmail).get(overview); strings.Contains(rec.Body.String(), region) {
				t.Error("the overview has the metrics without workers.read")
			}
			mb := newBrowser(t, Config{}, api, nil)
			mb.cookies[sessionCookie] = api.signIn(monitorEmail)
			if events := streamEvents(mb.getStream(overview+"/overview/events", nil)); len(events) != 1 ||
				events[0] != "event: ended\ndata: not_allowed" {
				t.Errorf("the overview's stream, as the monitor: %q, want ended", events)
			}
		})
	}
}

// A viewer who may read the workers but not the servers sees the workers'
// servers, without links to them or their SSH addresses.
func TestOverviewServerMetricsWithoutServersRead(t *testing.T) {
	api := newFakeAPI().withAdmin()
	api.addUser(monitorEmail, "Mona Monitor", "")
	api.addRole(monitor, "project", []string{"project.read", "monitoring.read", "workers.read"})
	p := api.addProject("Lab", map[string][]string{monitorEmail: {monitor}})
	p.clusterType = typeBareMetal
	key := api.addSSHKey(p, "deploy", "ssh-ed25519")
	api.addHost("192.0.2.41", "vm-1", "ssh-ed25519")
	srv := api.addServer(p, "vm-1", "192.0.2.41", key)
	api.addWorker(p, srv, fakeVitals(fakeCreated, time.Second, 37.4, gib(16)))
	snap := overviewSnapshot(t, api, p, monitorEmail)
	if !strings.Contains(snap, `<article id="server-`+srv.id+`"`) || !strings.Contains(snap, "37 % of 4 cores") ||
		strings.Contains(snap, "/servers/"+srv.id) || strings.Contains(snap, "192.0.2.41") {
		t.Errorf("the snapshot without servers.read: %s", snap)
	}
}

// A connected cluster has no servers: its overview has its nodes' metrics,
// or why the cluster can't answer.
func TestOverviewMetricsConnected(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	shop, kube, _, _ := withKubeClusterLab(api)
	shop.clusterSource = sourceConnected
	snap := overviewSnapshot(t, api, shop, adminEmail)
	for _, want := range []string{"Resources", "Nodes", `<article id="kube-node-vm-5"`, `<article id="kube-node-vm-6"`} {
		if !strings.Contains(snap, want) {
			t.Errorf("the connected cluster's snapshot doesn't contain %s", want)
		}
	}
	kube.fail = clusterNoManager
	if snap = overviewSnapshot(t, api, shop, adminEmail); !strings.Contains(snap, "The cluster is unavailable.") {
		t.Errorf("the unavailable cluster's snapshot: %s", snap)
	}
}
