package inventory_test

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/analitika-tech/myLab/internal/master/inventory"
	"github.com/analitika-tech/myLab/internal/master/orchestrator"
	"github.com/analitika-tech/myLab/internal/master/rbac"
	"github.com/analitika-tech/myLab/internal/master/stacks"
)

// The messages of a saved stack that myLab didn't deploy (INV-02).
const (
	runsNever     = "It runs in the cluster, but was never deployed from myLab."
	runsRemoved   = "It runs in the cluster, but myLab removed it: something else deployed it since."
	unreadNever   = "It was never deployed from myLab, and the cluster couldn't be read to tell whether it runs."
	unreadRemoved = "myLab removed it, and the cluster couldn't be read to tell whether it runs."
	notDeployed   = "The stack isn't deployed: it never was, or it was removed."
	jobsNote      = " Its latest revision has job services, which a deploy runs again, so no command is suggested."
)

// item returns the attention item of the code about the stack, or fails.
func item(t *testing.T, inv inventory.Inventory, code inventory.Code, stack string) inventory.Item {
	t.Helper()
	for _, it := range inv.Attention.Items {
		if it.Code == code && it.Resource != nil && it.Resource.Name == stack {
			return it
		}
	}
	t.Fatalf("no %s item about %s: %+v", code, stack, inv.Attention.Items)
	return inventory.Item{}
}

// A saved stack that runs in the cluster, but that myLab didn't deploy, is
// stack_running_unmanaged, never stack_not_deployed, with the preview of a
// deploy as its command (DEP-09). One that isn't in the cluster, or of which only
// networks are left, is stack_not_deployed, as before. When the cluster
// couldn't be read, or the caller may not read it, stack_not_deployed
// doesn't say that the stack isn't running, and suggests no deploy, which
// would take over one that runs.
func TestRunningUnmanaged(t *testing.T) {
	const spotdl = "services:\n  web:\n    image: registry:5000/whoami\n"
	deploy := func(e *env, name string) string { return "labctl deploy " + name + " --follow --project " + e.project }
	// A stack that runs: the preview of a deploy (DEP-09).
	diff := func(e *env, name string) string { return "labctl stack diff " + name + " --project " + e.project }
	for name, c := range map[string]struct {
		// spoil sets the state up, and returns the stack's name, and the
		// caller's context.
		spoil   func(e *env) (string, context.Context)
		code    inventory.Code
		message string
		command func(e *env, stack string) string
	}{
		"never deployed, and runs": {
			spoil: func(e *env) (string, context.Context) {
				e.addStack("spotdl", spotdl)
				e.cluster.stacks = append(e.cluster.stacks, orchestrator.Stack{Name: "spotdl", Services: 1, Running: 1, Desired: 1})
				return "spotdl", e.ctx
			},
			code: inventory.StackRunningUnmanaged, message: runsNever, command: diff,
		},
		"removed by myLab, and runs again": {
			spoil: func(e *env) (string, context.Context) {
				e.deployment(e.stack, stacks.ActionRemove, 0, stacks.StatusSucceeded)
				return "hello", e.ctx
			},
			code: inventory.StackRunningUnmanaged, message: runsRemoved, command: diff,
		},
		"a job that ended still has its service": {
			spoil: func(e *env) (string, context.Context) {
				e.addStack("spotdl", spotdl)
				e.cluster.stacks = append(e.cluster.stacks, orchestrator.Stack{Name: "spotdl", Services: 1})
				return "spotdl", e.ctx
			},
			code: inventory.StackRunningUnmanaged, message: runsNever, command: diff,
		},
		"not in the cluster": {
			spoil: func(e *env) (string, context.Context) {
				e.addStack("spotdl", spotdl)
				return "spotdl", e.ctx
			},
			code: inventory.StackNotDeployed, message: notDeployed, command: deploy,
		},
		"only its network is left": {
			spoil: func(e *env) (string, context.Context) {
				e.addStack("spotdl", spotdl)
				e.cluster.stacks = append(e.cluster.stacks, orchestrator.Stack{Name: "spotdl", Networks: 1})
				return "spotdl", e.ctx
			},
			code: inventory.StackNotDeployed, message: notDeployed, command: deploy,
		},
		"the cluster doesn't answer": {
			spoil: func(e *env) (string, context.Context) {
				e.addStack("spotdl", spotdl)
				e.cluster.err = orchestrator.ErrClusterUnavailable
				return "spotdl", e.ctx
			},
			code: inventory.StackNotDeployed, message: unreadNever,
		},
		"removed by myLab, and the cluster doesn't answer": {
			spoil: func(e *env) (string, context.Context) {
				e.deployment(e.stack, stacks.ActionRemove, 0, stacks.StatusSucceeded)
				e.cluster.err = orchestrator.ErrClusterUnavailable
				return "hello", e.ctx
			},
			code: inventory.StackNotDeployed, message: unreadRemoved,
		},
		"the cluster's answer was cut short without it": {
			spoil: func(e *env) (string, context.Context) {
				e.addStack("spotdl", spotdl)
				e.cluster.stacksCut = true
				return "spotdl", e.ctx
			},
			code: inventory.StackNotDeployed, message: unreadNever,
		},
		"a caller who may not read the cluster": {
			spoil: func(e *env) (string, context.Context) {
				e.addStack("spotdl", spotdl)
				e.cluster.stacks = append(e.cluster.stacks, orchestrator.Stack{Name: "spotdl", Services: 1, Running: 1, Desired: 1})
				return "spotdl", e.without(rbac.MonitoringRead)
			},
			code: inventory.StackNotDeployed, message: unreadNever,
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			stack, ctx := c.spoil(e)
			inv := e.get(ctx)
			it := item(t, inv, c.code, stack)
			want := ""
			if c.command != nil {
				want = c.command(e, stack)
			}
			if it.Message != c.message || it.Command != want || (want == "") != (it.Permission == "") {
				t.Errorf("the item is %+v, want the message %q and the command %q", it, c.message, want)
			}
			other := inventory.StackNotDeployed
			if c.code == other {
				other = inventory.StackRunningUnmanaged
			}
			for _, it := range inv.Attention.Items {
				if it.Code == other && it.Resource != nil && it.Resource.Name == stack {
					t.Errorf("the stack is %s too: %+v", other, it)
				}
			}
			if c.message == unreadNever || c.message == unreadRemoved {
				if strings.Contains(it.Message, "isn't deployed") || strings.Contains(it.Message, "isn't running") {
					t.Errorf("the message says that the stack isn't running: %q", it.Message)
				}
			}
			if _, md := render(t, inv); !strings.Contains(md, "| "+string(c.code)+" | ") || !strings.Contains(md, c.message) {
				t.Errorf("the document doesn't have the item:\n%s", md)
			}
		})
	}
}

// A stack whose latest revision has a job service, replicated-job or
// global-job, alone or beside other services, gets no command in an item
// that would deploy it, since a deploy runs its jobs again: no item of the
// Attention list suggests one that runs a job. Its other items keep theirs.
func TestJobsGetNoCommand(t *testing.T) {
	const (
		job    = "services:\n  import:\n    image: registry:5000/whoami\n    deploy:\n      mode: replicated-job\n"
		global = "services:\n  sweep:\n    image: registry:5000/whoami\n    deploy:\n      mode: global-job\n"
		mixed  = "services:\n  web:\n    image: registry:5000/whoami\n  migrate:\n    image: registry:5000/whoami\n" +
			"    deploy:\n      mode: replicated-job\n"
	)
	e := newEnv(t)
	// Never deployed, and not in the cluster.
	e.addStack("importer", job)
	// Never deployed, and in the cluster.
	e.addStack("sweeper", global)
	e.cluster.stacks = append(e.cluster.stacks, orchestrator.Stack{Name: "sweeper", Services: 1})
	// Deployed at revision 1, which had no job, and outdated by revision 2,
	// which has one, and whose latest deployment, a refresh, failed.
	e.addStack("app", "services:\n  web:\n    image: registry:5000/whoami\n")
	e.deployment(e.stackID("app"), stacks.ActionDeploy, 1, stacks.StatusSucceeded)
	if _, err := e.stacks.AddRevision(e.ctx, e.project, e.stackID("app"), stacks.NewRevision{Content: mixed}); err != nil {
		t.Fatal(err)
	}
	e.deployment(e.stackID("app"), stacks.ActionRefresh, 0, stacks.StatusFailed)
	// Deployed at revision 1, which has a job, and whose deploy of revision
	// 2 failed: restoring revision 1 would run its job again (#243).
	e.addStack("batch", mixed)
	e.deployment(e.stackID("batch"), stacks.ActionDeploy, 1, stacks.StatusSucceeded)
	if _, err := e.stacks.AddRevision(e.ctx, e.project, e.stackID("batch"), stacks.NewRevision{
		Content: "services:\n  web:\n    image: registry:5000/whoami:2\n"}); err != nil {
		t.Fatal(err)
	}
	e.deployment(e.stackID("batch"), stacks.ActionDeploy, 2, stacks.StatusFailed)
	inv := e.get(e.ctx)
	for _, c := range []struct {
		code  inventory.Code
		stack string
	}{
		{inventory.StackNotDeployed, "importer"}, {inventory.StackRunningUnmanaged, "sweeper"}, {inventory.StackOutdated, "app"},
	} {
		it := item(t, inv, c.code, c.stack)
		if it.Command != "" || it.Permission != "" || !strings.HasSuffix(it.Message, jobsNote) {
			t.Errorf("the item is %+v", it)
		}
	}
	for _, it := range inv.Attention.Items {
		if strings.Contains(it.Command, "labctl deploy ") || strings.Contains(it.Command, "--deploy") {
			t.Errorf("an item suggests a deploy: %+v", it)
		}
	}
	// The failed deployment's output is still worth reading.
	for _, stack := range []string{"app", "batch"} {
		if it := item(t, inv, inventory.DeploymentFailed, stack); !strings.HasPrefix(it.Command, "labctl deployment output ") {
			t.Errorf("the failed deployment's item is %+v", it)
		}
	}
	if it := item(t, inv, inventory.DeploymentFailed, "batch"); !strings.HasSuffix(it.Message,
		"Revision 1 has job services, which a deploy runs again, so no restore is suggested.") {
		t.Errorf("batch's failed deployment's item is %+v", it)
	}
	if got := codes(inv.Attention); !slices.Contains(got, inventory.StackOutdated) {
		t.Errorf("the items are %v", got)
	}
}
