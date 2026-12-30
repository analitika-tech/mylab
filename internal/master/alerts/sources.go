package alerts

import (
	"context"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/analitika-tech/mylab/internal/master/apperr"
	"github.com/analitika-tech/mylab/internal/master/deployments"
	"github.com/analitika-tech/mylab/internal/master/gateway"
	"github.com/analitika-tech/mylab/internal/master/inventory"
	"github.com/analitika-tech/mylab/internal/master/playbookruns"
	"github.com/analitika-tech/mylab/internal/master/projects"
	"github.com/analitika-tech/mylab/internal/master/stacks"
	"github.com/analitika-tech/mylab/internal/master/store"
	"github.com/analitika-tech/mylab/internal/master/store/queries"
	"github.com/analitika-tech/mylab/protocol"
)

// ruleTarget is a rule's alerts about the targets of a type, which an
// evaluation may be complete for, or not.
type ruleTarget struct {
	rule, targetType string
}

// applyWatch evaluates the attention rules of a project that a watch read:
// only those whose items it read completely, so that a cluster that doesn't
// answer leaves its services' alerts as they are, rather than resolving
// them. It also resolves the alerts of the targets that are gone: the
// vitals of a server that's deleted or has no worker any more, and the
// failed runs and deployments of a playbook, stack or resource that's
// deleted.
func (s *Service) applyWatch(ctx context.Context, p projects.Project, inv inventory.Inventory, at time.Time) {
	names := map[string]string{}
	withWorker := map[string]bool{}
	for _, v := range inv.Servers.Items {
		names[v.ID] = v.Name
		withWorker[v.ID] = v.Worker != nil
	}
	if inv.Servers.OK() {
		s.eng.serverNames[p.ID] = names
	}
	obs, known := attentionOf(p, inv)
	s.reconcile(ctx, p.ID, obs, func(a *Alert) bool { return known[ruleTarget{a.Rule, a.Target.Type}] }, at)

	if inv.Servers.OK() && inv.ServerWorkers.OK() {
		active := map[string]bool{}
		if inv.Kube != nil {
			for _, w := range inv.Kube.Workers.Items {
				active[w.ID] = true
			}
		}
		s.resolveWhere(ctx, func(a *Alert) bool {
			if r, _ := ruleNamed(a.Rule); a.ProjectID != p.ID || r.Source != Vitals {
				return false
			}
			switch a.Target.Type {
			case TargetServer:
				return !withWorker[a.Target.ID]
			case TargetWorker:
				return !active[a.Target.ID]
			}
			return false
		})
	}
	s.resolveGoneGroups(ctx, p.ID)
}

// attentionOf returns the observations of the attention rules in what a
// watch read of the project, and the rules and targets that they're
// complete for. A project of a type without a cluster (P44) has no nodes,
// services or workloads to have alerts of.
func attentionOf(p projects.Project, inv inventory.Inventory) ([]observation, map[ruleTarget]bool) {
	kube := p.ClusterType == projects.Kubernetes
	serversOK := inv.Servers.OK()
	known := map[ruleTarget]bool{
		{RuleHostKeyChanged, TargetServer}:      serversOK,
		{RuleWorkerDisconnected, TargetServer}:  serversOK && inv.ServerWorkers.OK(),
		{RuleClusterUnavailable, TargetCluster}: true,
	}
	if kube && inv.Kube != nil {
		nodesOK := inv.Kube.Nodes.OK()
		known[ruleTarget{RuleNodeDown, TargetServer}] = serversOK && nodesOK && !inv.Kube.Nodes.Truncated && !inv.Kube.Connected
		known[ruleTarget{RuleNodeDown, TargetNode}] = nodesOK
		known[ruleTarget{RuleServiceDown, TargetWorkload}] = inv.Kube.Trees.OK()
	} else if p.ClusterType == projects.Swarm {
		known[ruleTarget{RuleNodeDown, TargetServer}] = serversOK && inv.ServerNodes.OK() && !inv.Nodes.Truncated
		known[ruleTarget{RuleNodeDown, TargetNode}] = inv.Nodes.OK()
		known[ruleTarget{RuleServiceDown, TargetService}] = inv.Services.OK()
	}
	servers := map[string]inventory.Server{}
	for _, v := range inv.Servers.Items {
		servers[v.ID] = v
	}
	var obs []observation
	add := func(rule string, t Target, summary string, value *float64) {
		obs = append(obs, observation{rule: rule, severity: Critical, target: t, summary: summary, value: value})
	}
	for _, it := range inv.Attention.Items {
		var t Target
		if it.Resource != nil {
			t = Target{Type: it.Resource.Type, ID: it.Resource.ID, Name: it.Resource.Name}
		}
		switch it.Code {
		case inventory.HostKeyChanged:
			v := servers[t.ID]
			summary := "Server " + t.Name + " presented another host key"
			if v.PendingHostKey != nil {
				summary += ", " + v.PendingHostKey.Fingerprint
			}
			add(RuleHostKeyChanged, t, summary, nil)
		case inventory.WorkerDisconnected:
			add(RuleWorkerDisconnected, t, "The worker of server "+t.Name+" isn't connected", nil)
		case inventory.NodeMissing:
			add(RuleNodeDown, t, "Server "+t.Name+" isn't a node of the cluster", nil)
		case inventory.NodeNotReady:
			if summary, ok := nodeDown(kube, inv, t); ok {
				add(RuleNodeDown, t, summary, nil)
			}
		case inventory.ClusterUnavailable:
			if summary, ok := clusterDown(inv); ok {
				add(RuleClusterUnavailable, Target{Type: TargetCluster, ID: p.ID, Name: p.Name}, summary, nil)
			}
		case inventory.ServiceUnhealthy:
			for _, v := range inv.Services.Items {
				if v.ID == t.ID && v.Running < v.Desired {
					add(RuleServiceDown, t, fmt.Sprintf("Service %s: %d of %d tasks run", v.Name, v.Running, v.Desired),
						new(float64(v.Running)))
				}
			}
		case inventory.WorkloadNotReady:
			if o, ok := workloadDown(inv, t); ok {
				obs = append(obs, o)
			}
		}
	}
	return obs, known
}

// nodeDown returns the summary of a node that isn't ready, and whether it's
// down: a Swarm node that's ready, but drained or paused, isn't, since
// someone chose that.
func nodeDown(kube bool, inv inventory.Inventory, t Target) (string, bool) {
	if kube {
		return "Node " + t.Name + " isn't ready", true
	}
	for _, n := range inv.Nodes.Items {
		if n.ID == t.ID {
			if n.State == "ready" {
				return "", false
			}
			return "Node " + t.Name + " is " + n.State, true
		}
	}
	return "", false
}

// clusterDown returns the summary of a cluster that doesn't answer, and
// whether it's down: one that was never formed isn't, nor one of a project
// without workers, which has no cluster yet.
func clusterDown(inv inventory.Inventory) (string, bool) {
	workers := 0
	for _, v := range inv.Servers.Items {
		if v.Worker != nil {
			workers++
		}
	}
	parts := []inventory.Part{inv.Cluster, inv.ServerNodes, inv.Services.Part}
	if inv.Kube != nil {
		workers += len(inv.Kube.Workers.Items)
		parts = []inventory.Part{inv.Kube.Health, inv.Kube.Nodes.Part, inv.Kube.Namespaces.Part}
	}
	if inv.Unformed || workers == 0 {
		return "", false
	}
	for _, p := range parts {
		if p.Status == inventory.Unavailable && p.Failure != nil {
			return "The cluster doesn't answer: " + p.Failure.Code, true
		}
	}
	return "The cluster doesn't answer", true
}

// workloadDown returns the observation of a Kubernetes workload with fewer
// pods ready than it desires. One that has them all, while some of its
// pods fail, as in a rollout that doesn't come up, isn't: its deployment
// fails.
func workloadDown(inv inventory.Inventory, t Target) (observation, bool) {
	namespace, name, _ := strings.Cut(t.Name, "/")
	kind, _, _ := strings.Cut(t.ID, "/")
	for _, tree := range inv.Kube.Trees.Items {
		if tree.Namespace != namespace {
			continue
		}
		for _, w := range tree.Workloads {
			if strings.ToLower(w.Kind) != kind || w.Name != name || w.Ready >= w.Desired {
				continue
			}
			return observation{
				rule: RuleServiceDown, severity: Critical,
				// A workload's ID in the inventory is kind/name, which two
				// namespaces may share.
				target:  Target{Type: TargetWorkload, ID: namespace + "/" + t.ID, Name: t.Name},
				summary: fmt.Sprintf("%s %s: %d of %d ready", w.Kind, t.Name, w.Ready, w.Desired),
				value:   new(float64(w.Ready)),
			}, true
		}
	}
	return observation{}, false
}

// vitalsReport is a worker's report, with its connection.
type vitalsReport struct {
	info gateway.Info
	v    gateway.Vitals
}

// ObserveVitals is the gateway's observer of the workers' vitals: it keeps
// the latest report of each worker for the loop, which checks it, and
// never waits.
func (s *Service) ObserveVitals(info gateway.Info, v gateway.Vitals) {
	s.eng.mu.Lock()
	s.eng.vitals[info.WorkerID] = vitalsReport{info: info, v: v}
	s.eng.mu.Unlock()
	s.signal()
}

// applyVitals checks a worker's report against the vitals rules, for its
// server, or for the worker itself when it has none, as inside a connected
// cluster.
func (s *Service) applyVitals(ctx context.Context, r vitalsReport) {
	t := s.vitalsTarget(ctx, r.info)
	obs, known := vitalsOf(t, r.v.Report)
	at := r.v.ReceivedAt
	if at.IsZero() {
		at = s.now()
	}
	s.reconcile(ctx, r.info.ProjectID, obs, func(a *Alert) bool {
		return a.Target.Type == t.Type && a.Target.ID == t.ID && known[a.Rule]
	}, at)
}

// vitalsTarget returns the target of a worker's vitals: its server, named
// as the latest watch read it, or the worker, by its host's name.
func (s *Service) vitalsTarget(ctx context.Context, info gateway.Info) Target {
	if info.ServerID == "" {
		return Target{Type: TargetWorker, ID: info.WorkerID, Name: info.Facts.Hostname}
	}
	names := s.eng.serverNames[info.ProjectID]
	if name, ok := names[info.ServerID]; ok {
		return Target{Type: TargetServer, ID: info.ServerID, Name: name}
	}
	targets, err := s.Servers.ProjectTargets(ctx, info.ProjectID)
	if err != nil {
		s.Log.Warn("alerts: can't read the servers' names", "project_id", info.ProjectID, "error", err.Error())
	}
	names = map[string]string{}
	for _, v := range targets {
		names[v.ID] = v.Name
	}
	if err == nil {
		s.eng.serverNames[info.ProjectID] = names
	}
	return Target{Type: TargetServer, ID: info.ServerID, Name: names[info.ServerID]}
}

// vitalsOf returns the observations of the vitals rules in a report, and the
// rules that it's complete for: a collector that failed leaves its rule's
// alerts as they are.
func vitalsOf(t Target, r protocol.TelemetryReport) ([]observation, map[string]bool) {
	known := map[string]bool{}
	var obs []observation
	check := func(rule string, percent float64, subject, summary string) {
		rr, _ := ruleNamed(rule)
		sev, ok := rr.level(percent)
		if !ok {
			return
		}
		p := math.Round(percent*10) / 10
		obs = append(obs, observation{rule: rule, severity: sev, target: t, subject: subject,
			summary: fmt.Sprintf(summary, math.Round(percent)), value: &p})
	}
	if len(r.Filesystems) > 0 {
		known[RuleDisk] = true
		type space struct{ total, used, free uint64 }
		seen := map[space]bool{}
		for _, f := range r.Filesystems {
			// Docker's data root is often on the root filesystem: the same
			// space, one alert.
			sp := space{f.Total, f.Used, f.Free}
			if seen[sp] || f.Used+f.Free == 0 {
				continue
			}
			seen[sp] = true
			// As df's: a reserve that's neither used nor free doesn't count.
			check(RuleDisk, float64(f.Used)*100/float64(f.Used+f.Free), f.Path,
				"Disk "+f.Path+" on "+t.Name+" at %.0f%%")
		}
	}
	// A worker older than #204, or one without Docker, has none: their
	// alerts stay as they are.
	if r.MissingVolumes != nil {
		known[RuleVolumeMissing] = true
		for _, v := range r.MissingVolumes {
			obs = append(obs, observation{rule: RuleVolumeMissing, severity: Critical, target: t, subject: v.Name,
				summary: fmt.Sprintf("Volume %s of the stack %s on %s: its directory %s doesn't exist", v.Name, v.Stack,
					t.Name, v.Device)})
		}
	}
	// Null in every project but a bare-metal one, and while Docker doesn't
	// answer.
	if r.RestartingContainers != nil {
		known[RuleContainerRestarting] = true
		for _, c := range r.RestartingContainers {
			obs = append(obs, observation{rule: RuleContainerRestarting, severity: Warning, target: t, subject: c.ID,
				summary: fmt.Sprintf("Container %s on %s keeps restarting", c.Name, t.Name)})
		}
	}
	if r.Memory != nil && r.Memory.Total > 0 {
		known[RuleMemory] = true
		check(RuleMemory, float64(r.Memory.Used)*100/float64(r.Memory.Total), "", "Memory on "+t.Name+" at %.0f%%")
	}
	if r.CPU != nil {
		known[RuleCPU] = true
		check(RuleCPU, r.CPU.Percent, "", "CPU on "+t.Name+" at %.0f%%")
	}
	return obs, known
}

// RunPublisher returns next, which also hands the alerts each run that
// ended once its transaction commits: run_failed fires for a failed run,
// and a successful one resolves the alerts of its playbook's.
func (s *Service) RunPublisher(next playbookruns.Publisher) playbookruns.Publisher {
	return runPublisher{next: next, s: s}
}

type runPublisher struct {
	next playbookruns.Publisher
	s    *Service
}

func (p runPublisher) Updated(ctx context.Context, r playbookruns.Run) error {
	if err := p.next.Updated(ctx, r); err != nil {
		return err
	}
	if r.Status != playbookruns.Succeeded && r.Status != playbookruns.Failed {
		return nil
	}
	return store.AfterCommit(ctx, func() { p.s.enqueue(func(ctx context.Context) { p.s.runEnded(ctx, r) }) })
}

// playbookGroup is what a run's alerts resolve by: its playbook, or "" for
// a playbook that's deleted.
func playbookGroup(p playbookruns.PlaybookRef) string {
	switch {
	case p.ID != "":
		return "playbook:" + p.ID
	case p.PlatformID != "":
		return "platform_playbook:" + p.PlatformID
	case p.BuiltinKey != "":
		return "builtin:" + p.BuiltinKey
	}
	return ""
}

// runEnded fires run_failed for a failed run, or resolves its playbook's
// alerts for a successful one.
func (s *Service) runEnded(ctx context.Context, r playbookruns.Run) {
	group := playbookGroup(r.Playbook)
	if group == "" {
		return
	}
	if r.Status == playbookruns.Succeeded {
		s.resolveWhere(ctx, func(a *Alert) bool {
			return a.ProjectID == r.ProjectID && a.Rule == RuleRunFailed && a.group == group
		})
		return
	}
	summary := "Run of " + r.Playbook.Name + " failed"
	switch {
	case r.Error != nil && r.Error.Code == playbookruns.ErrorTimeout:
		summary = "Run of " + r.Playbook.Name + " timed out"
	case r.ExitCode != nil:
		summary += fmt.Sprintf(" with exit code %d", *r.ExitCode)
	case r.Error != nil:
		summary += ": " + r.Error.Code
	}
	s.fire(ctx, r.ProjectID, observation{rule: RuleRunFailed, severity: Warning,
		target: Target{Type: TargetPlaybookRun, ID: r.ID, Name: r.Playbook.Name}, summary: summary}, group)
}

// JobNotStarted fires job_not_started for the project's job, a due job that
// started no run, with the summary (RUN-10), unless it fires already: as
// jobs.Alerts, which never waits.
func (s *Service) JobNotStarted(projectID, jobID, jobName, summary string) {
	s.enqueue(func(ctx context.Context) {
		s.fire(ctx, projectID, observation{rule: RuleJobNotStarted, severity: Warning,
			target: Target{Type: TargetJob, ID: jobID, Name: jobName}, summary: summary}, "job:"+jobID)
	})
}

// JobResolved resolves the job_not_started of the project's job: it
// started a run, or someone paused, resumed, changed or deleted it.
func (s *Service) JobResolved(projectID, jobID string) {
	s.enqueue(func(ctx context.Context) {
		s.resolveWhere(ctx, func(a *Alert) bool {
			return a.ProjectID == projectID && a.Rule == RuleJobNotStarted && a.Target.Type == TargetJob &&
				a.Target.ID == jobID
		})
	})
}

// DeploymentPublisher returns next, which also hands the alerts each
// deployment that ended once its transaction commits: deployment_failed
// fires for a failed one, and a successful one resolves the alerts of its
// stack's or resource's.
func (s *Service) DeploymentPublisher(next deployments.Publisher) deployments.Publisher {
	return deploymentPublisher{next: next, s: s}
}

type deploymentPublisher struct {
	next deployments.Publisher
	s    *Service
}

func (p deploymentPublisher) Updated(ctx context.Context, d deployments.Deployment) error {
	if err := p.next.Updated(ctx, d); err != nil {
		return err
	}
	if d.Status != stacks.StatusSucceeded && d.Status != stacks.StatusFailed {
		return nil
	}
	return store.AfterCommit(ctx, func() { p.s.enqueue(func(ctx context.Context) { p.s.deploymentEnded(ctx, d) }) })
}

// deploymentEnded fires deployment_failed for a failed deployment, or
// resolves its stack's or resource's alerts for a successful one.
func (s *Service) deploymentEnded(ctx context.Context, d deployments.Deployment) {
	group, what, name := "stack:"+d.StackID, "stack", ""
	if d.StackID == "" {
		group, what = "resource:"+d.ResourceID, "resource"
	}
	if d.Status == stacks.StatusSucceeded {
		s.resolveWhere(ctx, func(a *Alert) bool {
			return a.ProjectID == d.ProjectID && a.Rule == RuleDeploymentFailed && a.group == group
		})
		return
	}
	var err error
	if d.StackID != "" {
		var byName map[string]string
		byName, err = s.Stacks.Names(ctx, d.ProjectID)
		for n, id := range byName {
			if id == d.StackID {
				name = n
			}
		}
	} else {
		var byID map[string]string
		byID, err = s.Resources.Names(ctx, d.ProjectID)
		name = byID[d.ResourceID]
	}
	if err != nil {
		s.Log.Warn("alerts: can't read a deployment's name", "deployment_id", d.ID, "error", err.Error())
	}
	summary := fmt.Sprintf("%s of %s %s failed", upper(d.Action), what, name)
	// A refresh's, or a restart's (DEP-12), names its service or workload.
	switch {
	case d.ServiceName != "":
		summary = upper(d.Action) + " of service " + d.ServiceName + " failed"
	case d.WorkloadName != "":
		summary = upper(d.Action) + " of " + d.WorkloadKind + " " + d.WorkloadNamespace + "/" + d.WorkloadName + " failed"
	}
	s.fire(ctx, d.ProjectID, observation{rule: RuleDeploymentFailed, severity: Critical,
		target: Target{Type: TargetDeployment, ID: d.ID, Name: name}, summary: summary}, group)
}

// upper returns s with its first letter in upper case.
func upper(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

// resolveGoneGroups resolves the project's alerts of failed runs and
// deployments whose playbook, stack or resource is deleted, whose next
// success can't come, and of jobs that are deleted.
func (s *Service) resolveGoneGroups(ctx context.Context, projectID string) {
	groups := map[string]bool{}
	for _, a := range s.eng.active {
		if r, _ := ruleNamed(a.Rule); a.ProjectID == projectID && r.Source == Event && a.group != "" {
			groups[a.group] = true
		}
	}
	if len(groups) == 0 {
		return
	}
	gone := map[string]bool{}
	for g := range groups {
		exists, err := s.groupExists(ctx, projectID, g)
		if err != nil {
			s.Log.Warn("alerts: can't check what an alert resolves by", "project_id", projectID, "group", g,
				"error", err.Error())
			return
		}
		gone[g] = !exists
	}
	s.resolveWhere(ctx, func(a *Alert) bool { return a.ProjectID == projectID && gone[a.group] })
}

// groupExists reports whether what alerts resolve by still exists.
func (s *Service) groupExists(ctx context.Context, projectID, group string) (bool, error) {
	kind, id, _ := strings.Cut(group, ":")
	switch kind {
	case "stack":
		names, err := s.Stacks.Names(ctx, projectID)
		for _, v := range names {
			if v == id {
				return true, err
			}
		}
		return false, err
	case "resource":
		names, err := s.Resources.Names(ctx, projectID)
		_, ok := names[id]
		return ok, err
	case "playbook":
		_, err := s.Playbooks.ForRun(ctx, projectID, id)
		if apperr.Is(err, apperr.NotFound) {
			return false, nil
		}
		return err == nil, err
	case "platform_playbook":
		_, err := s.PlatformPlaybooks.ForRun(ctx, id)
		if apperr.Is(err, apperr.NotFound) {
			return false, nil
		}
		return err == nil, err
	case "job":
		return s.DB.Read().JobExists(ctx, queries.JobExistsParams{ProjectID: projectID, ID: id})
	}
	return true, nil
}
