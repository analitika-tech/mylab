package deployments_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/analitika-tech/myLab/internal/master/audit"
	"github.com/analitika-tech/myLab/internal/master/deployments"
	"github.com/analitika-tech/myLab/internal/master/orchestrator"
	"github.com/analitika-tech/myLab/internal/master/stacks"
)

// gitDeploys returns the stack's deployments that a git binding started.
func (e *env) gitDeploys() []deployments.Deployment {
	e.t.Helper()
	list, err := e.s.List(e.ctx, e.project, e.stack.ID, deployments.Filter{}, "", 100)
	if err != nil {
		e.t.Fatal(err)
	}
	var out []deployments.Deployment
	for _, d := range list {
		if d.Trigger == deployments.TriggerGitOps {
			out = append(out, d)
		}
	}
	return out
}

// A git binding's deploy (GIT-03) deploys the stack's latest revision, with
// the trigger gitops, on behalf of the binding's user, by system. It
// replaces no deployment: it waits for the stack's active one, and a
// second one of the stack joins it.
func TestDeployFromGit(t *testing.T) {
	e := newEnv(t)
	theWorker.Store("id", e.target.WorkerID)
	release := make(chan struct{})
	e.orc.deploy = func(ctx context.Context, payload json.RawMessage, run orchestrator.Run) (orchestrator.Result, error) {
		select {
		case <-release:
		case <-ctx.Done():
			return orchestrator.Result{}, ctx.Err()
		}
		return succeed(ctx, payload, run)
	}
	busy, err := e.s.Create(e.ctx, e.project, e.stack.ID, deployments.NewDeployment{})
	if err != nil {
		t.Fatal(err)
	}
	g := deployments.GitDeploy{
		StackID: e.stack.ID, BindingID: "binding", UserID: e.owner.ID, Path: "projects/web/hello/compose.yaml",
		Commit: "9fceb02d0ae598e95dc970b74767f19372d61af8", Subject: "Hello again",
	}
	// The sync's context has no request.
	sync := context.Background()
	for range 2 {
		r, err := e.s.DeployFromGit(sync, e.project, g)
		if err != nil || r.Outcome != deployments.OutcomeQueued || r.Deployment.ID != "" {
			t.Fatalf("a binding's deploy while another runs = %+v, %v", r, err)
		}
	}
	if d, _ := e.s.Get(e.ctx, e.project, busy.ID); d.Finished() || d.CancelledBy != "" {
		t.Errorf("a binding's deploy replaced the active one: %+v", d)
	}
	close(release)
	e.wait(busy.ID)

	var d deployments.Deployment
	deadline := time.Now().Add(10 * time.Second)
	for {
		if list := e.gitDeploys(); len(list) > 0 {
			d = e.wait(list[0].ID)
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the binding's deploy never started")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if d.Status != stacks.StatusSucceeded || d.CreatedBy != e.owner.ID || d.RevisionNumber != 1 {
		t.Errorf("the binding's deployment = %+v", d)
	}
	if text := e.text(d.ID); !strings.Contains(text,
		"[mylab] auto-deploy of projects/web/hello/compose.yaml at the commit 9fceb02d0ae5: Hello again\n") {
		t.Errorf("the binding's deployment's output = %q", text)
	}
	time.Sleep(50 * time.Millisecond)
	if list := e.gitDeploys(); len(list) != 1 {
		t.Errorf("the binding's deploys = %d, want 1: the second joined the first", len(list))
	}
	events, err := e.w.Audit.List(e.ctx, audit.Filter{ProjectID: e.project, TargetID: d.ID}, "", 10)
	if err != nil {
		t.Fatal(err)
	}
	var started *audit.Entry
	for i, ev := range events {
		if ev.Action == audit.DeploymentStarted {
			started = &events[i]
		}
	}
	if started == nil || started.Actor.Type != audit.System.Type || !strings.Contains(string(started.Details), `"binding_id":"binding"`) ||
		!strings.Contains(string(started.Details), `"trigger":"gitops"`) {
		t.Errorf("the binding's deployment.started = %+v", started)
	}

	// With nothing active, it starts at once; a check that refuses keeps
	// it from starting.
	r, err := e.s.DeployFromGit(sync, e.project, g)
	if err != nil || r.Outcome != deployments.OutcomeStarted || r.Deployment.Trigger != deployments.TriggerGitOps {
		t.Fatalf("a binding's deploy = %+v, %v", r, err)
	}
	e.wait(r.Deployment.ID)
	refused := errors.New("no longer")
	g.Check = func(context.Context) error { return refused }
	if _, err := e.s.DeployFromGit(sync, e.project, g); !errors.Is(err, refused) {
		t.Errorf("a binding's deploy whose check refuses = %v", err)
	}
	if list := e.gitDeploys(); len(list) != 2 {
		t.Errorf("the binding's deploys = %d, want 2", len(list))
	}
}
