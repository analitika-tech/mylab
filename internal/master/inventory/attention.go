package inventory

import (
	"fmt"
	"slices"
	"strings"

	"github.com/analitika-tech/mylab/internal/master/deployments"
	"github.com/analitika-tech/mylab/internal/master/monitoring"
	"github.com/analitika-tech/mylab/internal/master/notes"
	"github.com/analitika-tech/mylab/internal/master/orchestrator"
	"github.com/analitika-tech/mylab/internal/master/playbookruns"
	"github.com/analitika-tech/mylab/internal/master/projects"
	"github.com/analitika-tech/mylab/internal/master/rbac"
	"github.com/analitika-tech/mylab/internal/master/servers"
	"github.com/analitika-tech/mylab/internal/master/stacks"
	"github.com/analitika-tech/mylab/internal/platform/buildinfo"
	"github.com/analitika-tech/mylab/protocol"
)

// Code is what an attention item is about.
type Code string

// The codes of the attention items, in the order in which they're listed:
// from the servers up to the services.
const (
	NoServers             Code = "no_servers"
	HostKeyChanged        Code = "host_key_changed"
	WorkerMissing         Code = "worker_missing"
	WorkerDisconnected    Code = "worker_disconnected"
	WorkerOutdated        Code = "worker_outdated"
	ClusterUnavailable    Code = "cluster_unavailable"
	NodeMissing           Code = "node_missing"
	NodeNotReady          Code = "node_not_ready"
	VariablesMissing      Code = "variables_missing"
	StackNotDeployed      Code = "stack_not_deployed"
	StackRunningUnmanaged Code = "stack_running_unmanaged"
	StackOutdated         Code = "stack_outdated"
	DeploymentFailed      Code = "deployment_failed"
	ServiceUnhealthy      Code = "service_unhealthy"
	RunInProgress         Code = "run_in_progress"
	DeploymentInProgress  Code = "deployment_in_progress"
	// ReminderDue is a note of the project whose date, with its alert on,
	// is within its lead time, or has passed (NOTE-02).
	ReminderDue Code = "reminder_due"
)

// The codes of a Kubernetes project's attention items, by the permissions
// of what they're derived from, which a stack's deployments' would be of
// the stacks' instead (K8S-10).
var kubeNeeds = map[Code][]rbac.Permission{
	DeploymentFailed:     {rbac.ResourcesRead, rbac.DeploymentsRead},
	DeploymentInProgress: {rbac.ResourcesRead, rbac.DeploymentsRead},
}

// CodeInfo is an attention code, and what its items are derived from.
type CodeInfo struct {
	Code Code
	// Needs are the permissions of what its items are derived from: without
	// one of them, the caller gets none of its items.
	Needs []rbac.Permission
}

// Codes returns the attention codes, in their order, of every project
// type: a project's are those of its own, which CodesOf returns.
func Codes() []CodeInfo {
	return []CodeInfo{
		{NoServers, []rbac.Permission{rbac.ServersRead}},
		{HostKeyChanged, []rbac.Permission{rbac.ServersRead}},
		{WorkerMissing, []rbac.Permission{rbac.ServersRead, rbac.WorkersRead}},
		{WorkerDisconnected, []rbac.Permission{rbac.ServersRead, rbac.WorkersRead}},
		{WorkerOutdated, []rbac.Permission{rbac.ServersRead, rbac.WorkersRead}},
		{WorkerCredentialsMissing, []rbac.Permission{rbac.ServersRead, rbac.WorkersRead}},
		{ClusterUnavailable, []rbac.Permission{rbac.MonitoringRead}},
		{NodeMissing, []rbac.Permission{rbac.ServersRead, rbac.MonitoringRead}},
		{NodeNotReady, []rbac.Permission{rbac.MonitoringRead}},
		{MetricsUnavailable, []rbac.Permission{rbac.MonitoringRead}},
		{VariablesMissing, []rbac.Permission{rbac.StacksRead, rbac.VariablesRead}},
		{StackNotDeployed, []rbac.Permission{rbac.StacksRead, rbac.DeploymentsRead}},
		{StackRunningUnmanaged, []rbac.Permission{rbac.StacksRead, rbac.DeploymentsRead, rbac.MonitoringRead}},
		{StackOutdated, []rbac.Permission{rbac.StacksRead, rbac.DeploymentsRead}},
		{ResourceNotDeployed, []rbac.Permission{rbac.ResourcesRead, rbac.DeploymentsRead}},
		{ResourceRunningUnmanaged, []rbac.Permission{rbac.MonitoringRead}},
		{IngressClassMissing, []rbac.Permission{rbac.ResourcesRead, rbac.MonitoringRead}},
		{StorageClassMissing, []rbac.Permission{rbac.ResourcesRead, rbac.MonitoringRead}},
		{DeploymentFailed, []rbac.Permission{rbac.StacksRead, rbac.DeploymentsRead}},
		{ServiceUnhealthy, []rbac.Permission{rbac.MonitoringRead}},
		{WorkloadNotReady, []rbac.Permission{rbac.MonitoringRead}},
		{RunInProgress, []rbac.Permission{rbac.PlaybookRunsRead}},
		{DeploymentInProgress, []rbac.Permission{rbac.StacksRead, rbac.DeploymentsRead}},
		{ReminderDue, []rbac.Permission{rbac.NotesRead}},
	}
}

// swarmCodes are the codes of a Swarm project's alone, kubeCodes those of a
// Kubernetes project's alone (K8S-10), and clusterCodes those of both, which
// a project of a type without a cluster has none of (P44).
var (
	clusterCodes = []Code{ClusterUnavailable, NodeMissing, NodeNotReady, DeploymentFailed, DeploymentInProgress}
	swarmCodes   = []Code{VariablesMissing, StackNotDeployed, StackRunningUnmanaged, StackOutdated, ServiceUnhealthy}
	kubeCodes    = []Code{WorkerCredentialsMissing, MetricsUnavailable, ResourceNotDeployed, ResourceRunningUnmanaged,
		IngressClassMissing, StorageClassMissing, WorkloadNotReady}
)

// CodesOf returns the attention codes of a project of the cluster type, in
// their order, each with what its items are derived from there.
func CodesOf(ct projects.ClusterType) []CodeInfo {
	var out []CodeInfo
	var other []Code
	switch {
	case ct == projects.Kubernetes:
		other = swarmCodes
	case !ct.HasCluster():
		other = slices.Concat(swarmCodes, kubeCodes, clusterCodes)
	default:
		other = kubeCodes
	}
	for _, c := range Codes() {
		if needs, ok := kubeNeeds[c.Code]; ok && ct == projects.Kubernetes {
			c.Needs = needs
		}
		if !slices.Contains(other, c.Code) {
			out = append(out, c)
		}
	}
	return out
}

// Attention is what keeps the project from working or deploying, and what's
// in progress.
type Attention struct {
	List[Item]
	// Missing are the permissions that the caller lacks, in catalog order, of
	// what items are derived from: the items are partial unless it's empty.
	Missing []rbac.Permission
}

// Item is something that needs attention, or is in progress.
type Item struct {
	Code Code
	// Message says what it is. It never has anything that others wrote, such
	// as a name: Resource has that.
	Message string
	// Resource is what it's about, or nil for the project itself.
	Resource *Resource
	// Command is the labctl command that deals with it, or "", and
	// Permission what the command needs: of several, one that the caller
	// lacks, if any.
	Command    string
	Permission rbac.Permission
}

// Resource is what an item is about.
type Resource struct {
	// Type is server, node, stack, service, playbook_run, deployment or
	// note, or a Kubernetes project's resource, workload or object.
	Type string
	Named
}

// command returns the labctl command, for the project.
func (g *gathering) command(args string) string {
	return "labctl " + args + " --project " + g.project.ID
}

// needed returns, of the permissions that a command needs, the first that
// the caller lacks, or else the first.
func (g *gathering) needed(ps ...rbac.Permission) rbac.Permission {
	for _, p := range ps {
		if !g.holds(p) {
			return p
		}
	}
	return ps[0]
}

// attention returns the items, by code and then by name, those that the
// caller may see.
func (g *gathering) attention() Attention {
	var (
		items   []Item
		lacking = map[rbac.Permission]bool{}
	)
	all := slices.Concat(g.serverItems(), g.outdatedItems(), g.clusterItems(), g.stackItems(), g.serviceItems(), g.runItems(),
		g.reminderItems())
	if g.project.ClusterType == projects.Kubernetes {
		all = slices.Concat(all, g.kubeServerItems(), g.kubeClusterItems(), g.resourceItems(), g.classItems(),
			g.workloadItems())
	}
	for _, c := range CodesOf(g.project.ClusterType) {
		visible := true
		for _, p := range c.Needs {
			if !g.holds(p) {
				visible, lacking[p] = false, true
			}
		}
		for _, it := range all {
			if visible && it.Code == c.Code {
				items = append(items, it)
			}
		}
	}
	a := Attention{List: listOf(Part{Status: Available}, items, false), Missing: []rbac.Permission{}}
	for _, p := range rbac.InScope(rbac.ScopeProject) {
		if lacking[p] {
			a.Missing = append(a.Missing, p)
		}
	}
	return a
}

// serverItems returns the items about the servers and their workers.
func (g *gathering) serverItems() []Item {
	if !g.serversPart.OK() {
		return nil
	}
	if len(g.servers) == 0 {
		// A connected cluster needs no server (K8S-11).
		if g.connected() {
			return nil
		}
		create := "server create <name> --address <address> --ssh-user <user> --ssh-key <ssh-key>"
		switch {
		case g.project.ClusterType == projects.Database:
			create += " --cluster-role " + servers.ClusterRoleDatabase
		case g.project.ClusterType.HasCluster():
			create += " --cluster-role " + servers.ClusterRoleManager
		}
		return []Item{{
			Code:       NoServers,
			Message:    "The project has no server. Create an SSH key first, and put its public key on the server.",
			Command:    g.command(create),
			Permission: rbac.ServersCreate,
		}}
	}
	nodes := g.nodesByServer()
	var out []Item
	for _, v := range g.servers {
		// A server's name is a DNS label, which a shell takes as it is.
		about := &Resource{Type: "server", Named: Named{ID: v.ID, Name: v.Name}}
		if k := v.PendingHostKey; k != nil {
			out = append(out, Item{
				Code: HostKeyChanged,
				Message: "The server presented another host key than the pinned one, " + k.Fingerprint + ", so the master " +
					"doesn't connect to it. Accept it only if it's the server's own, as ssh-keygen -l prints it on the server.",
				Resource: about,
				// The fingerprint isn't filled in: giving it is the proof that
				// someone checked it on the server.
				Command:    g.command("server accept-host-key " + v.Name + " --fingerprint <fingerprint>"),
				Permission: rbac.ServersUpdate,
			})
		}
		if g.workersPart.OK() {
			w, ok := g.workers[v.ID]
			it := Item{
				Code: WorkerMissing, Message: "The server has no worker, which connects it to the master.", Resource: about,
				Command:    g.command("run worker-install --builtin --server " + v.Name + " --follow"),
				Permission: g.needed(rbac.PlaybookRunsExecute, rbac.JoinTokensManage),
			}
			if ok {
				it.Code = WorkerDisconnected
				it.Message = "The server's worker isn't connected: it's stopped, or it can't reach the master. Installing it again starts it."
			}
			if !ok || !w.Connected {
				out = append(out, it)
			}
		}
		// A list that was cut short may have the server's node. A database
		// server is in no cluster (RES-09).
		if g.nodesPart.OK() && !g.nodes.Truncated && nodes[v.ID] == nil && servers.InCluster(v.ClusterRole) {
			out = append(out, Item{
				Code: NodeMissing, Message: "The server isn't a node of the project's cluster.", Resource: about,
				Command: g.command("run swarm-cluster --builtin --follow"), Permission: rbac.PlaybookRunsExecute,
			})
		}
	}
	return out
}

// outdatedItems returns the item about the project's workers that are older
// than the master (INV-03), in SemVer's order, each by the version that it
// last connected with, and its server's name, which the master validated
// as a DNS label: one item for all. A version that isn't a release's, from
// development, is left out, the master's too. The gateway accepts any
// worker from MinWorkerVersion on, so one that's older than the master
// connects, and answers without what newer workers send.
func (g *gathering) outdatedItems() []Item {
	master := g.s.MasterVersion
	if !g.serversPart.OK() || !g.workersPart.OK() || !released(master) {
		return nil
	}
	var old []string
	for _, v := range g.servers {
		w, ok := g.workers[v.ID]
		if !ok || !released(w.WorkerVersion) {
			continue
		}
		if newer, err := buildinfo.AtLeast(w.WorkerVersion, master); err == nil && !newer {
			old = append(old, v.Name+" ("+w.WorkerVersion+")")
		}
	}
	if len(old) == 0 {
		return nil
	}
	which, are := "The workers of "+andList(old), "are"
	if len(old) == 1 {
		which, are = "The worker of "+old[0], "is"
	}
	return []Item{{
		Code: WorkerOutdated,
		Message: fmt.Sprintf("%s %s older than the master, %s: what newer workers send, such as the services' ports and "+
			"networks, may be unknown until worker-install installs the master's version.", which, are, master),
		Command:    g.command("run worker-install --builtin --follow"),
		Permission: g.needed(rbac.PlaybookRunsExecute, rbac.JoinTokensManage),
	}}
}

// andList joins the words with commas, and "and" before the last.
func andList(words []string) string {
	if len(words) < 2 {
		return strings.Join(words, "")
	}
	return strings.Join(words[:len(words)-1], ", ") + " and " + words[len(words)-1]
}

// clusterItems returns the items about the cluster and its nodes: none for
// a Kubernetes project, whose cluster isn't supported yet (K8S-01), which
// the inventory's parts say. A project whose servers are all database
// servers has no cluster to be unavailable, nor has one of a type without a
// cluster.
func (g *gathering) clusterItems() []Item {
	if g.project.ClusterType != projects.Swarm {
		return nil
	}
	var out []Item
	for _, p := range []Part{g.healthPart, g.nodesPart, g.clusterStacksPart, g.servicesPart} {
		if p.Status != Unavailable || g.withoutCluster() {
			continue
		}
		it := Item{Code: ClusterUnavailable, Message: "No manager of the cluster answers (" + p.Failure.Code + "), so what runs in it is unknown, and nothing can be deployed."}
		if g.neverFormed() {
			it.Message += " The managers' workers are connected, and their hosts aren't in a swarm yet."
			it.Command, it.Permission = g.command("run swarm-cluster --builtin --follow"), rbac.PlaybookRunsExecute
		}
		out = append(out, it)
		break
	}
	for _, n := range g.nodes.Items {
		if n.State == "ready" && n.Availability == "active" {
			continue
		}
		it := Item{
			Code: NodeNotReady, Resource: &Resource{Type: "node", Named: Named{ID: n.ID, Name: n.Hostname}},
			Message: "The node isn't active, so it gets no new tasks: docker node update on a manager changes that.",
		}
		if n.State != "ready" {
			it.Message = "The node isn't ready, so its tasks don't run."
			if n.Server != nil && g.serversPart.OK() {
				it.Command, it.Permission = g.command("server ping "+n.Server.Name), rbac.ServersRead
			}
		}
		out = append(out, it)
	}
	return out
}

// neverFormed reports whether a manager's worker is connected, and no
// connected one of the cluster's servers is in a swarm, as before the first
// run of swarm-cluster: the cluster doesn't answer because there's none. A
// worker on a host without Docker, installed first (WRK-08), is in none,
// and a database server's never counts (RES-09). It's false when the caller
// may not see the servers or the workers.
func (g *gathering) neverFormed() bool {
	if !g.serversPart.OK() || !g.workersPart.OK() {
		return false
	}
	managers := 0
	for _, v := range g.servers {
		w := g.workers[v.ID]
		if !w.Connected || !servers.InCluster(v.ClusterRole) {
			continue
		}
		if w.info.Facts.Swarm.State != "inactive" && w.info.Facts.Docker.State != protocol.DockerAbsent {
			return false
		}
		if v.ClusterRole == servers.ClusterRoleManager {
			managers++
		}
	}
	return managers > 0
}

// withoutCluster reports whether the project has no server for its cluster
// to be formed of: the caller may see the servers, the project has some,
// and they're all database servers, which are in no cluster (RES-09). A
// connected cluster's nodes are no servers' (K8S-11), so it never is.
func (g *gathering) withoutCluster() bool {
	if g.connected() || !g.serversPart.OK() || len(g.servers) == 0 {
		return false
	}
	return !slices.ContainsFunc(g.servers, func(v servers.Server) bool { return servers.InCluster(v.ClusterRole) })
}

// stackItems returns the items about the stacks' definitions and their
// deployments.
func (g *gathering) stackItems() []Item {
	if !g.stacksPart.OK() {
		return nil
	}
	var out []Item
	for _, st := range g.stacks {
		// A stack's name is lower-case letters, digits and hyphens.
		about := &Resource{Type: "stack", Named: Named{ID: st.ID, Name: st.Name}}
		if vs := g.missing[st.ID]; len(vs) > 0 {
			names, commands := make([]string, len(vs)), make([]string, len(vs))
			for i, v := range vs {
				names[i] = v.Name
				create := "variable create " + v.Name
				if v.Secret {
					create += " --secret"
				}
				commands[i] = g.command(create)
			}
			out = append(out, Item{
				Code: VariablesMissing, Resource: about,
				Message: fmt.Sprintf("Revision %d needs variables that neither the project nor the platform has, so it can't be deployed: %s.",
					st.Latest.Number, strings.Join(names, ", ")),
				Command: strings.Join(commands, " && "), Permission: rbac.VariablesCreate,
			})
		}
		if !g.deploymentsPart.OK() {
			continue
		}
		state := g.states[st.ID]
		// After a failed deploy of the latest revision, a deploy would take
		// it again: its deployment_failed suggests restoring the last
		// revision that deployed instead, and it isn't outdated (#243).
		last := lastDeployedAfterFailure(st, state)
		deploy := Item{Resource: about, Command: g.command("deploy " + st.Name + " --follow"), Permission: rbac.DeploymentsCreate}
		switch {
		case !state.Deployed:
			p := g.inCluster(st.Name)
			deploy.Code, deploy.Message = notDeployed(p, state)
			switch p {
			case running:
				// A deploy would take it over: the command is its preview,
				// which shows what the deploy would do (DEP-09).
				deploy.Command = g.command("stack diff " + st.Name)
			case unknown:
				// It may run: the list never suggests a deploy that would
				// take it over.
				deploy.Command, deploy.Permission = "", ""
			}
			out = append(out, g.withoutJobs(st.ID, deploy))
		case state.Revision != 0 && state.Revision != st.Latest.Number && last == 0:
			deploy.Code = StackOutdated
			deploy.Message = fmt.Sprintf("Revision %d is the latest, and revision %d is deployed.", st.Latest.Number, state.Revision)
			out = append(out, g.withoutJobs(st.ID, deploy))
		}
		d := state.Latest
		if d == nil {
			continue
		}
		output := "deployment output " + d.ID
		switch d.Status {
		case stacks.StatusFailed:
			it := Item{
				Code: DeploymentFailed, Resource: about, Message: "The latest deployment failed, a " + d.Action + ": its output says why.",
				Command: g.command(output), Permission: rbac.DeploymentsRead,
			}
			if jobs, ok := g.restoreJobs[st.ID]; ok && last != 0 {
				it = g.restoreItem(it, st, last, jobs)
			}
			out = append(out, it)
		case stacks.StatusQueued, stacks.StatusRunning:
			out = append(out, Item{
				Code: DeploymentInProgress, Resource: &Resource{Type: "deployment", Named: Named{ID: d.ID, Name: st.Name}},
				Message: "A deployment of the stack is " + d.Status + ", a " + d.Action + ": another is refused until it ends.",
				Command: g.command(output + " --follow"), Permission: rbac.DeploymentsRead,
			})
		}
	}
	return out
}

// lastDeployedAfterFailure returns the number of the last revision that
// deployed of a stack whose latest deployment is a deploy of its latest
// revision that failed, after a deploy of an older revision succeeded; or 0,
// for any other stack, and when that revision is unknown (#243). The failed
// revision stays the latest, which a deploy takes, by a person or a push to
// git, until a restore or a new revision replaces it. Nothing says that the
// last revision that deployed still runs: a failed update that stops a task
// first, Swarm's default, has stopped some of it (#254).
func lastDeployedAfterFailure(st stacks.Stack, state deployments.State) int64 {
	d := state.Latest
	if d == nil || d.Action != stacks.ActionDeploy || d.Status != stacks.StatusFailed || d.RevisionNumber != st.Latest.Number ||
		state.Revision == 0 || state.Revision == st.Latest.Number {
		return 0
	}
	return state.Revision
}

// restoreItem returns the item about a stack's failed deploy of its latest
// revision, it, as the last revision that deployed, last, makes it (#243,
// #254): "Revision N failed to deploy; revision M is the last that
// deployed."; the command that restores revision M, which saves it as the
// latest revision and deploys it, so that the next deploy doesn't take the
// failed one again, and its output's command in its message. When revision
// M has job services, jobs, which a deploy runs again, it suggests no
// restore (INV-02), and keeps the output's command.
func (g *gathering) restoreItem(it Item, st stacks.Stack, last int64, jobs []string) Item {
	what := fmt.Sprintf("Revision %d failed to deploy; revision %d is the last that deployed.", st.Latest.Number, last)
	if len(jobs) > 0 {
		it.Message = fmt.Sprintf("%s The failed deploy's output says why. Revision %d has job services, which a deploy runs "+
			"again, so no restore is suggested.", what, last)
		return it
	}
	it.Message = fmt.Sprintf("%s %s says why. The next deploy takes revision %d again, unless a restore of revision %d "+
		"makes it the latest.", what, it.Command, st.Latest.Number, last)
	it.Command = g.command(fmt.Sprintf("revision restore %s %d --deploy --follow", st.Name, last))
	it.Permission = g.needed(rbac.StacksUpdate, rbac.DeploymentsCreate)
	return it
}

// notDeployed returns the code and the message of a saved stack that
// myLab didn't deploy, or removed (INV-02), by what the cluster says of a
// stack of its name: one that runs there wasn't deployed from myLab, and
// one that the caller may not read, or the cluster didn't answer, may run
// there.
func notDeployed(p presence, state deployments.State) (Code, string) {
	switch p {
	case running:
		if state.Removed {
			return StackRunningUnmanaged, "It runs in the cluster, but myLab removed it: something else deployed it since."
		}
		return StackRunningUnmanaged, "It runs in the cluster, but was never deployed from myLab."
	case unknown:
		if state.Removed {
			return StackNotDeployed, "myLab removed it, and the cluster couldn't be read to tell whether it runs."
		}
		return StackNotDeployed, "It was never deployed from myLab, and the cluster couldn't be read to tell whether it runs."
	}
	return StackNotDeployed, "The stack isn't deployed: it never was, or it was removed."
}

// presence is whether the cluster has a stack.
type presence int

const (
	absent presence = iota
	running
	unknown
)

// inCluster returns whether the cluster has a stack of the name with
// services: unknown when the caller may not read the cluster's stacks, the
// cluster didn't answer, or its answer was cut short without the name.
func (g *gathering) inCluster(name string) presence {
	if !g.clusterStacksPart.OK() {
		return unknown
	}
	for _, s := range g.clusterStacks.Items {
		if s.Name == name {
			if s.Services > 0 {
				return running
			}
			// Only networks, configs or secrets are left of it.
			return absent
		}
	}
	if g.clusterStacks.Truncated {
		return unknown
	}
	return absent
}

// withoutJobs returns the item about deploying the stack without its
// command when the stack's latest revision has job services (INV-02),
// which a deploy runs again, even those whose spec doesn't change: its
// message says why.
func (g *gathering) withoutJobs(stackID string, it Item) Item {
	if len(g.jobs[stackID]) == 0 {
		return it
	}
	it.Command, it.Permission = "", ""
	it.Message += " Its latest revision has job services, which a deploy runs again, so no command is suggested."
	return it
}

// serviceItems returns the items about the services in the cluster.
func (g *gathering) serviceItems() []Item {
	var out []Item
	for _, v := range g.services.Items {
		if v.Health != monitoring.HealthDown && v.Health != monitoring.HealthDegraded {
			continue
		}
		it := Item{
			Code: ServiceUnhealthy, Resource: &Resource{Type: "service", Named: Named{ID: v.ID, Name: v.Name}},
			Message: fmt.Sprintf("The service is %s: %d of %d tasks run.", v.Health, v.Running, v.Desired),
		}
		// A paused update makes it degraded, whatever runs (#245).
		if monitoring.UpdatePaused(v.Update) {
			what := "update"
			if v.Update.State == "rollback_paused" {
				what = "rollback"
			}
			it.Message = fmt.Sprintf("The service is %s: %d of %d tasks run, and its %s is paused.", v.Health, v.Running,
				v.Desired, what)
		}
		// The ID is the cluster's: nothing else goes into a command.
		if orchestrator.ValidServiceID(v.ID) {
			it.Command, it.Permission = g.command("service tasks "+v.ID), rbac.MonitoringRead
		}
		out = append(out, it)
	}
	return out
}

// runItems returns the item about the run in progress.
func (g *gathering) runItems() []Item {
	var out []Item
	for _, r := range g.runs {
		if r.Status != playbookruns.Queued && r.Status != playbookruns.Running {
			continue
		}
		out = append(out, Item{
			Code: RunInProgress, Resource: &Resource{Type: "playbook_run", Named: Named{ID: r.ID, Name: r.Playbook.Name}},
			Message: "A playbook run is " + string(r.Status) + ": another run of the same playbook is refused until it ends.",
			Command: g.command("playbook-run output " + r.ID + " --follow"), Permission: rbac.PlaybookRunsRead,
		})
	}
	return out
}

// reminderItems returns the items about the notes whose dates are due: in
// their lead time, or past (NOTE-02).
func (g *gathering) reminderItems() []Item {
	out := make([]Item, 0, len(g.reminders))
	now := g.s.now()
	for _, r := range g.reminders {
		lead, overdue, ok := r.Stage(now)
		if !ok {
			continue
		}
		date := r.DueAt.UTC().Format("2006-01-02 15:04 UTC")
		message := "The note is due on " + date + ", within its lead time of " + notes.FormatLead(lead) + "."
		if overdue {
			message = "The note is overdue: it was due on " + date + "."
		}
		out = append(out, Item{
			Code: ReminderDue, Resource: &Resource{Type: "note", Named: Named{ID: r.NoteID, Name: r.Title}}, Message: message,
			Command: g.command("note done " + r.NoteID + " --comment <comment>"), Permission: rbac.NotesManage,
		})
	}
	return out
}
