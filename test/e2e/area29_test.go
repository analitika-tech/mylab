//go:build e2e

package e2e

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

// alertingFile is the Kubernetes resource of area 29.
const alertingFile = "/e2e/k8s/alerting.yaml"

// waitAlert polls labctl alert list as u, with the arguments, until an alert
// that match selects is there, and returns it.
func (s *suite) waitAlert(t *testing.T, u *user, within time.Duration, what string, match func(obj) bool, args ...string) obj {
	t.Helper()
	var found obj
	waitFor(t, within, what, func() (bool, string) {
		r := s.run(t, call{user: u, args: append(append([]string{"alert", "list"}, args...), "-o", "json"), poll: true})
		if r.exit != 0 {
			return false, r.stderr
		}
		var page obj
		if err := json.Unmarshal([]byte(r.stdout), &page); err != nil {
			return false, r.stdout
		}
		for _, a := range page.items() {
			if match(a) {
				found = a
				return true, ""
			}
		}
		return false, r.stdout
	})
	return found
}

// waitState polls labctl alert get as u until the alert is in the state,
// and returns it.
func (s *suite) waitState(t *testing.T, u *user, id, state string, within time.Duration, project ...string) obj {
	t.Helper()
	var a obj
	waitFor(t, within, "alert "+id+" "+state, func() (bool, string) {
		r := s.run(t, call{user: u, args: append([]string{"alert", "get", id, "-o", "json"}, project...), poll: true})
		if r.exit != 0 || json.Unmarshal([]byte(r.stdout), &a) != nil {
			return false, r.stdout + r.stderr
		}
		return a.str("state") == state, r.stdout
	})
	return a
}

// about returns the match of the alerts of the rule about the target with the
// name, in the states.
func about(rule, targetName string, states ...string) func(obj) bool {
	return func(a obj) bool {
		return a.str("rule") == rule && a.str("target.name") == targetName && slices.Contains(states, a.str("state"))
	}
}

// waitRemovedNetworks waits until no node of e2e's swarm has an overlay
// network of a stack that isn't in the cluster any more: a node releases a
// removed stack's network a little after Swarm does, and a new stack's
// network, which may get the same subnet meanwhile, has its tasks rejected
// with "Pool overlaps with other one on this address space" until then,
// which holds its deploy up (#188).
func (s *suite) waitRemovedNetworks(t *testing.T) {
	t.Helper()
	waitFor(t, 2*time.Minute, "the removed stacks' networks gone from the nodes", func() (bool, string) {
		stacks := strings.Fields(s.vm(t, 1, "docker", "stack", "ls", "--format", "{{.Name}}"))
		for n := 1; n <= 3; n++ {
			for _, net := range strings.Fields(s.vm(t, n, "docker", "network", "ls", "--filter", "driver=overlay",
				"--format", "{{.Name}}")) {
				// A stack's name has no underscore (DEP-01).
				if stack, _, _ := strings.Cut(net, "_"); net != "ingress" && !slices.Contains(stacks, stack) {
					return false, fmt.Sprintf("vm-%d still has %s", n, net)
				}
			}
		}
		return true, ""
	})
}

// history returns the states of an alert's history, in order.
func history(a obj) []string {
	var out []string
	for _, h := range toObjs(a.get("history")) {
		out = append(out, h.str("state"))
	}
	return out
}

// chrootWorker runs the worker of the VM numbered n in a chroot whose root
// is a 64 MiB tmpfs,
// so that filling its root filesystem fills only the tmpfs, never the host's
// Docker disk, which the VM's own root is on. The worker's systemd unit is
// stopped meanwhile; the returned function undoes it all.
func (s *suite) chrootWorker(t *testing.T, n int) func() {
	t.Helper()
	const setup = `set -eu
systemctl stop mylab-worker
r=/run/alerts-root
mkdir -p $r
mount -t tmpfs -o size=64m tmpfs $r
mkdir -p $r/proc $r/etc $r/usr/local/bin $r/var/lib/mylab-worker $r/tmp $r/dev
# The binary is bound, not copied, so that the tmpfs holds next to nothing.
touch $r/usr/local/bin/mylab-worker
mount --bind /usr/local/bin/mylab-worker $r/usr/local/bin/mylab-worker
cp /etc/hosts /etc/resolv.conf /etc/machine-id /etc/passwd /etc/group $r/etc/
mkdir -p $r/etc/ssl
mount --bind /etc/ssl $r/etc/ssl
mount --bind /var/lib/mylab-worker $r/var/lib/mylab-worker
mount -t proc proc $r/proc
mount --bind /dev $r/dev
u="$(id -u mylab-worker):$(id -g mylab-worker)"
nohup chroot --userspec="$u" $r /usr/local/bin/mylab-worker run --state-dir /var/lib/mylab-worker \
	>/run/alerts-worker.log 2>&1 &
`
	s.vm(t, n, "sh", "-c", setup)
	return func() {
		const teardown = `r=/run/alerts-root
# chroot runs the worker in its own place: the worker's command line is
# the one to find.
pkill -f "[/]usr/local/bin/mylab-worker run --state-dir /var/lib/mylab-worker" || true
while pgrep -f "[/]usr/local/bin/mylab-worker run --state-dir /var/lib/mylab-worker" >/dev/null; do sleep 0.2; done
rm -f $r/fill
for m in dev proc var/lib/mylab-worker etc/ssl usr/local/bin/mylab-worker; do umount $r/$m || true; done
umount $r || true
systemctl start mylab-worker
`
		s.vm(t, n, "sh", "-c", teardown)
	}
}

// dataDiskSetup makes vm-3's data disk: a loop device of a 64 MiB file on
// the VM's /run, a tmpfs, formatted ext4 and mounted at /srv/e2e-data, with
// the directory of the stack datadisk's volume on it. It prints the loop
// device. A privileged container's /dev has the host's devices of its
// start, so the loop devices' nodes are made first: losetup -f --show then
// takes a free one atomically, which another environment's VM, on the same
// kernel, may race for.
const dataDiskSetup = `set -eu
for i in $(seq 0 63); do [ -e /dev/loop$i ] || mknod /dev/loop$i b 7 $i; done
truncate -s 64M /run/e2e-data.img
d=$(losetup -f --show /run/e2e-data.img)
mkfs.ext4 -q -m 0 "$d"
mkdir -p /srv/e2e-data
mount "$d" /srv/e2e-data
mkdir /srv/e2e-data/data
echo "$d"
`

// sharedRoot and privateRoot set the propagation of vm-3's mounts, and
// restart its worker, whose sandbox (ProtectSystem, PrivateTmp) is a mount
// namespace of its own. On a host, systemd makes / shared at boot, so that
// the namespace is a slave of the host's, and a disk mounted or unmounted
// later shows in it; in a container, as the VMs are, it leaves / private
// (mount_setup skips it), and the worker would never see the data disk.
// sharedRoot does what a host's systemd does; privateRoot undoes it.
const (
	sharedRoot  = "mount --make-rshared / && systemctl restart mylab-worker"
	privateRoot = "mount --make-rprivate / && systemctl restart mylab-worker"
)

// dataDiskTeardown undoes dataDiskSetup, whatever it got to.
const dataDiskTeardown = `umount -l /srv/e2e-data 2>/dev/null
for d in $(losetup -j /run/e2e-data.img -n -O NAME); do losetup -d "$d"; done
rm -f /run/e2e-data.img
rmdir /srv/e2e-data 2>/dev/null
true
`

// dataDisk: a data disk under /srv (#204). vm-3's loop disk, mounted at
// /srv/e2e-data, is in its vitals, with its size; filled past 85%, it
// fires disk, about its path, which resolves once it's freed. The stack
// datadisk's bind volume on it fires volume_missing once the disk is
// unmounted, while its service still runs, and it resolves when the disk
// is back. vm-3's / is shared meanwhile, as a host's is (sharedRoot). The
// stack and its volume go afterwards, which leaves vm-3 as it was.
func (s *suite) dataDisk(t *testing.T, viewer, maintainer *user) {
	t.Helper()
	s.vm(t, 3, "sh", "-c", sharedRoot)
	shared := true
	defer func() {
		if shared {
			s.shCode(t, "vm-3", "sh", "-c", privateRoot)
		}
	}()
	dev := strings.TrimSpace(s.vm(t, 3, "sh", "-c", dataDiskSetup))
	tornDown := false
	defer func() {
		if !tornDown {
			s.shCode(t, "vm-3", "sh", "-c", dataDiskTeardown)
		}
	}()
	vitals := func() obj {
		var v obj
		r := s.run(t, call{user: maintainer, args: []string{"worker", "vitals", "vm-3", "-o", "json"}, poll: true})
		if r.exit != 0 || json.Unmarshal([]byte(r.stdout), &v) != nil {
			return nil
		}
		return v
	}
	waitFor(t, time.Minute, "vm-3's vitals listing /srv/e2e-data", func() (bool, string) {
		v := vitals()
		fs := find(toObjs(v.get("filesystems")), "path", "/srv/e2e-data")
		return fs != nil && fs.str("device") == dev && fs.str("type") == "ext4" && fs.str("total") != "0", fmt.Sprint(v)
	})

	s.vm(t, 3, "fallocate", "-l", "50M", "/srv/e2e-data/fill")
	full := s.waitAlert(t, viewer, 2*time.Minute, "disk of /srv/e2e-data on vm-3 firing", func(a obj) bool {
		return about("disk", "vm-3", "firing")(a) && strings.Contains(a.str("summary"), "Disk /srv/e2e-data on vm-3 at ")
	}, "--rule", "disk")
	mustEqual(t, "the data disk's alert's severity", full.str("severity"), "warning")
	s.vm(t, 3, "rm", "/srv/e2e-data/fill")
	s.waitState(t, viewer, full.str("id"), "resolved", 2*time.Minute)

	s.waitRemovedNetworks(t)
	s.labObj(t, maintainer, "stack", "apply", "-f", stacksDir+"datadisk/compose.yaml", "--message", "datadisk 1")
	s.lab2(t, maintainer, 0, "deploy", "datadisk", "--follow")
	// Lazily, as when a disk is detached: the service's container keeps its own.
	s.vm(t, 3, "umount", "-l", "/srv/e2e-data")
	gone := s.waitAlert(t, viewer, 2*time.Minute, "volume_missing of datadisk_data on vm-3 firing",
		about("volume_missing", "vm-3", "firing"), "--rule", "volume_missing")
	mustEqual(t, "volume_missing's severity", gone.str("severity"), "critical")
	mustEqual(t, "volume_missing's summary", gone.str("summary"),
		"Volume datadisk_data of the stack datadisk on vm-3: its directory /srv/e2e-data/data doesn't exist")
	v := vitals()
	if find(toObjs(v.get("filesystems")), "path", "/srv/e2e-data") != nil ||
		find(toObjs(v.get("missing_volumes")), "name", "datadisk_data") == nil {
		t.Errorf("vm-3's vitals without its data disk: %v", v)
	}
	s.vm(t, 3, "mount", dev, "/srv/e2e-data")
	s.waitState(t, viewer, gone.str("id"), "resolved", 2*time.Minute)

	s.lab2(t, maintainer, 0, "stack", "undeploy", "datadisk", "--confirm", "datadisk", "--follow")
	mustEqual(t, "stack delete datadisk", s.lab(t, maintainer, "stack", "delete", "datadisk"), "Stack deleted.\n")
	// A stack's removal leaves its volumes: vm-3's goes once the task's
	// container has.
	waitFor(t, time.Minute, "vm-3's volume datadisk_data removed", func() (bool, string) {
		out, errOut, code := s.shCode(t, "vm-3", "docker", "volume", "rm", "datadisk_data")
		return code == 0 || strings.Contains(errOut, "no such volume"), out + errOut
	})
	s.vm(t, 3, "sh", "-c", dataDiskTeardown)
	tornDown = true
	s.vm(t, 3, "sh", "-c", privateRoot)
	shared = false
	waitFor(t, 2*time.Minute, "vm-3's worker connected again", func() (bool, string) {
		w := s.labObj(t, maintainer, "worker", "list")
		for _, it := range w.items() {
			if it.str("server_name") == "vm-3" && it.str("status") == "active" && it.get("connected") == true {
				return true, ""
			}
		}
		return false, fmt.Sprint(w)
	})
}

// areaAlerts: the alerts (ALR-01), raised by the master itself from the
// clusters' state, the workers' vitals and failed runs and deployments,
// with the rules' durations scaled by 0.1 (MYLAB_ALERTS_DURATION_SCALE in
// compose.test.yaml), and the attention items evaluated every 5 s.
func areaAlerts(t *testing.T, s *suite) {
	admin := s.user(t, "admin")
	maintainer := s.user(t, "maintainer")
	viewer := s.user(t, "viewer")
	maintainerB := s.user(t, "maintainer-b")

	// The rules, as the master applies them.
	rules := s.labObj(t, viewer, "alert", "rule", "list").items()
	var ruleNames []string
	for _, r := range rules {
		ruleNames = append(ruleNames, r.str("name"))
	}
	mustEqual(t, "the rules, in order", strings.Join(ruleNames, " "),
		"worker_disconnected node_down cluster_unavailable service_down host_key_changed disk memory cpu volume_missing container_restarting run_failed job_not_started deployment_failed custom_check reminder_due")
	mustEqual(t, "service_down's duration, scaled", find(rules, "name", "service_down").str("for_seconds"), "18")
	mustEqual(t, "disk's critical threshold", toObjs(find(rules, "name", "disk").get("thresholds"))[1].str("above"), "95")

	// 7. The viewer watches the changes while a service breaks.
	watch := s.startStream(t, call{user: viewer, args: []string{"alert", "watch", "-o", "json", "--debug"}, want: 130},
		"/api/v1/alerts/stream")

	// 1. A service that exits fires service_down, about the service.
	s.waitRemovedNetworks(t)
	s.labObj(t, maintainer, "stack", "apply", "-f", stacksDir+"alerting/compose.yaml", "--message", "alerting 1")
	s.lab2(t, maintainer, 0, "deploy", "alerting", "--follow")
	s.labObj(t, maintainer, "stack", "apply", "-f", stacksDir+"alerting-broken/compose.yaml", "--stack", "alerting",
		"--message", "alerting 2")
	s.lab2(t, maintainer, 1, "deploy", "alerting", "--follow")
	down := s.waitAlert(t, viewer, 2*time.Minute, "service_down of alerting_app firing",
		about("service_down", "alerting_app", "firing"), "--state", "firing")
	mustEqual(t, "service_down's target", down.str("target.type"), "service")
	mustEqual(t, "service_down's severity", down.str("severity"), "critical")
	mustContain(t, "service_down's summary", down.str("summary"), "Service alerting_app: 0 of 1 tasks run")
	// The deploy that broke it fired deployment_failed.
	failed := s.waitAlert(t, viewer, time.Minute, "deployment_failed of alerting", about("deployment_failed", "alerting", "firing"),
		"--rule", "deployment_failed")

	// 9. The web UI (UI-44): e2e's Alerts page lists the alerts that labctl
	// lists as firing, and e2e-b's doesn't; the service's drawer and the
	// deployment's page show theirs; and e2e's page is a 404 for e2e-b's
	// maintainer, who isn't a member of e2e.
	e2e, e2eB := s.id(t, "project", "e2e"), s.id(t, "project", "e2e-b")
	page := s.webBody(t, viewer, "/projects/"+e2e+"/alerts")
	for _, a := range s.labObj(t, viewer, "alert", "list", "--state", "firing", "--limit", "200").items() {
		mustContain(t, "e2e's Alerts page", page, `id="alert-`+a.str("id")+`"`)
	}
	if strings.Contains(s.webBody(t, maintainerB, "/projects/"+e2eB+"/alerts"), down.str("id")) {
		t.Errorf("e2e-b's Alerts page lists e2e's %s", down.str("id"))
	}
	mustContain(t, "the service's drawer", s.webBody(t, viewer, "/projects/"+e2e+"/services/"+down.str("target.id")),
		`id="target-alert-`+down.str("id")+`"`)
	mustContain(t, "the deployment's page", s.webBody(t, viewer, "/projects/"+e2e+"/deployments/"+failed.str("target.id")),
		`id="target-alert-`+failed.str("id")+`"`)
	if code := s.webPage(t, maintainerB, "/projects/"+e2e+"/alerts"); code != http.StatusNotFound {
		t.Errorf("e2e's Alerts page for e2e-b's maintainer: %d, want 404", code)
	}

	// 2. Fixed, the same alert resolves, with its history.
	s.lab2(t, maintainer, 0, "revision", "restore", "alerting", "1", "--deploy", "--follow")
	resolved := s.waitState(t, viewer, down.str("id"), "resolved", 2*time.Minute)
	mustEqual(t, "service_down's history", strings.Join(history(resolved), " "), "pending firing resolved")
	s.waitState(t, viewer, failed.str("id"), "resolved", time.Minute)

	// 7. The watch printed the alert's changes, in order.
	var changes []string
	waitFor(t, time.Minute, "the watch's changes of "+down.str("id"), func() (bool, string) {
		select {
		case line, ok := <-watch.lines:
			if !ok {
				t.Fatalf("labctl alert watch ended: %s", watch.stderr())
			}
			var c struct {
				Change string `json:"change"`
				Alert  obj    `json:"alert"`
			}
			if json.Unmarshal([]byte(line), &c) == nil && c.Alert.str("id") == down.str("id") {
				changes = append(changes, c.Change)
			}
		case <-time.After(time.Second):
		}
		return slices.Contains(changes, "resolved"), strings.Join(changes, " ")
	})
	mustEqual(t, "the watch's changes", strings.Join(changes, " "), "pending firing resolved")
	watch.interrupt()
	watch.wait(t, 30*time.Second)

	// 3. A healthy stack's deploy raises nothing: checked after the disk
	// alert below has fired, whose duration, 30 s, is longer than
	// service_down's.
	s.labObj(t, maintainer, "stack", "apply", "-f", stacksDir+"calm/compose.yaml", "--message", "calm 1")
	s.lab2(t, maintainer, 0, "deploy", "calm", "--follow")

	// 8. Who sees what: the viewer of e2e sees its alert, e2e-b's
	// maintainer doesn't, and is refused e2e's and the platform's; the admin
	// sees every project's.
	mustContain(t, "the viewer's list", strings.Join(names(s.labObj(t, viewer, "alert", "list").items(), "id"), " "),
		down.str("id"))
	for _, a := range s.labObj(t, maintainerB, "alert", "list").items() {
		if a.str("project_id") != s.id(t, "project", "e2e-b") {
			t.Errorf("e2e-b's maintainer sees %s of the project %s", a.str("id"), a.str("project_id"))
		}
	}
	s.labRefused(t, maintainerB, "permission_denied", "alert", "list", "--platform")
	// By its ID: labctl can't find e2e by its name for someone who doesn't
	// see it.
	s.labRefused(t, maintainerB, "project_not_found", "alert", "list", "--project", s.id(t, "project", "e2e"))
	s.labRefused(t, maintainerB, "alert_not_found", "alert", "get", down.str("id"))
	all := s.labObj(t, admin, "alert", "list", "--platform", "--limit", "200").items()
	if find(all, "id", down.str("id")) == nil {
		t.Errorf("the admin's platform list lacks %s", down.str("id"))
	}

	// 4. A stopped worker fires worker_disconnected, which resolves when it
	// reconnects.
	s.vm(t, 3, "systemctl", "stop", "mylab-worker")
	gone := s.waitAlert(t, viewer, 2*time.Minute, "worker_disconnected of vm-3 firing",
		about("worker_disconnected", "vm-3", "firing"), "--rule", "worker_disconnected")
	mustEqual(t, "worker_disconnected's target", gone.str("target.type"), "server")
	s.vm(t, 3, "systemctl", "start", "mylab-worker")
	s.waitState(t, viewer, gone.str("id"), "resolved", 2*time.Minute)

	// 5. A root filesystem over 85% fires a disk warning, which resolves
	// once the space is freed: vm-3's worker in a chroot on a small tmpfs.
	// It's a Swarm worker node, so that its Docker's absence meanwhile,
	// which the chroot hasn't, leaves the cluster to vm-1.
	undo := s.chrootWorker(t, 3)
	undone := false
	defer func() {
		if !undone {
			undo()
		}
	}()
	s.vm(t, 3, "fallocate", "-l", "57M", "/run/alerts-root/fill")
	disk := s.waitAlert(t, viewer, 2*time.Minute, "disk on vm-3 firing", about("disk", "vm-3", "firing"), "--rule", "disk")
	mustEqual(t, "the disk alert's severity", disk.str("severity"), "warning")
	mustContain(t, "the disk alert's summary", disk.str("summary"), "Disk / on vm-3 at ")
	for _, a := range s.labObj(t, maintainer, "alert", "list").items() {
		if strings.HasPrefix(a.str("target.name"), "calm") {
			t.Errorf("calm's deploy raised %s: %s", a.str("rule"), a.str("summary"))
		}
	}
	s.vm(t, 3, "rm", "-f", "/run/alerts-root/fill")
	s.waitState(t, viewer, disk.str("id"), "resolved", 2*time.Minute)
	undo()
	undone = true
	waitFor(t, 2*time.Minute, "vm-3's worker connected again", func() (bool, string) {
		w := s.labObj(t, maintainer, "worker", "list")
		for _, it := range w.items() {
			if it.str("server_name") == "vm-3" && it.str("status") == "active" && it.get("connected") == true {
				return true, ""
			}
		}
		return false, fmt.Sprint(w)
	})

	s.dataDisk(t, viewer, maintainer)

	// 6. A failed run fires run_failed at once; the next successful run of
	// the same playbook resolves it.
	s.labObj(t, maintainer, "playbook", "create", "alerting", "-f", "/e2e/playbooks/fail.yaml")
	s.lab2(t, maintainer, 1, "run", "alerting", "--server", "vm-1", "--follow")
	run := s.waitAlert(t, viewer, time.Minute, "run_failed of alerting", about("run_failed", "alerting", "firing"),
		"--rule", "run_failed")
	mustEqual(t, "run_failed's target", run.str("target.type"), "playbook_run")
	mustEqual(t, "run_failed's severity", run.str("severity"), "warning")
	s.labObj(t, maintainer, "playbook", "update", "alerting", "-f", "/e2e/playbooks/debug.yaml")
	s.lab2(t, maintainer, 0, "run", "alerting", "--server", "vm-1", "--follow")
	s.waitState(t, viewer, run.str("id"), "resolved", time.Minute)

	// The same in a Kubernetes project: a Deployment whose container exits
	// fires service_down, which its fix resolves; and a node that isn't
	// ready fires node_down.
	k8s := []string{"--project", "e2e-k8s"}
	s.run(t, call{user: admin, args: append([]string{"resource", "apply", "-f", alertingFile, "--deploy", "--follow"}, k8s...)})
	raw, err := os.ReadFile("testdata/k8s/alerting.yaml") //nolint:gosec // G304: the suite's own fixture.
	if err != nil {
		t.Fatal(err)
	}
	brokenPod := strings.Replace(string(raw), `command: [sleep, "86400"]`, `command: [sh, -c, "exit 1"]`, 1)
	// Its rollout fails, or completes, if the container ran for a moment
	// first: either way, its pod crashes from then on.
	s.run(t, call{user: admin, args: append([]string{"resource", "apply", "-f", "-", "--resource", "alerting", "--deploy",
		"--follow", "--timeout", "1m"}, k8s...), stdin: []byte(brokenPod), poll: true})
	workload := s.waitAlert(t, admin, 2*time.Minute, "service_down of shop/alerting firing",
		about("service_down", "shop/alerting", "firing"), append([]string{"--rule", "service_down"}, k8s...)...)
	mustEqual(t, "the workload's target", workload.str("target.type")+" "+workload.str("target.id"),
		"workload shop/deployment/alerting")
	s.run(t, call{user: admin, args: append([]string{"resource", "apply", "-f", alertingFile, "--resource", "alerting",
		"--deploy", "--follow"}, k8s...)})
	s.waitState(t, admin, workload.str("id"), "resolved", 2*time.Minute, k8s...)

	s.vm(t, 6, "systemctl", "stop", "k3s-agent")
	node := s.waitAlert(t, admin, 3*time.Minute, "node_down of vm-6 firing", about("node_down", "vm-6", "firing"),
		append([]string{"--rule", "node_down"}, k8s...)...)
	mustEqual(t, "node_down's target", node.str("target.type"), "node")
	s.vm(t, 6, "systemctl", "start", "k3s-agent")
	s.waitState(t, admin, node.str("id"), "resolved", 3*time.Minute, k8s...)

	// Clean up what the area deployed.
	for _, name := range []string{"alerting", "calm"} {
		s.lab2(t, maintainer, 0, "stack", "undeploy", name, "--confirm", name, "--follow")
		s.lab2(t, maintainer, 0, "stack", "delete", name)
	}
	s.lab2(t, maintainer, 0, "playbook", "delete", "alerting")
	s.run(t, call{user: admin, args: append([]string{"resource", "undeploy", "alerting", "--confirm", "alerting", "--follow"}, k8s...)})
	s.run(t, call{user: admin, args: append([]string{"resource", "delete", "alerting"}, k8s...)})
}
