package deployments_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/analitika-tech/myLab/internal/master/audit"
	"github.com/analitika-tech/myLab/internal/master/deployments"
	"github.com/analitika-tech/myLab/internal/master/orchestrator"
	"github.com/analitika-tech/myLab/internal/master/stacks"
	"github.com/analitika-tech/myLab/protocol"
)

// A workload's refresh (K8S-09) is its resource's deployment, with the
// action refresh and the workload, whose request has the credentials of
// its images' registries, never in its output; while the resource's deploy
// runs, it waits, and a second refresh of the workload joins it.
func TestRefreshWorkload(t *testing.T) {
	e := newKubeEnv(t)
	release := make(chan struct{})
	e.kube.mu.Lock()
	e.kube.apply = func(ctx context.Context, req protocol.KubeApplyRequest, run orchestrator.Run) (orchestrator.Result, error) {
		<-release
		return applyOK(ctx, req, run)
	}
	e.kube.refresh = func(_ context.Context, req protocol.KubeRefreshRequest, run orchestrator.Run) (orchestrator.Result, error) {
		run.Dispatched(orchestrator.Target{WorkerID: workerOf(run), ServerName: "vm-5"})
		_, _ = run.Output.Write([]byte("Deployment shop/whoami: whoami pinned\n"))
		return orchestrator.Result{KubeRefreshed: protocol.KubeRefreshEnd{Changed: true}}, nil
	}
	e.kube.mu.Unlock()
	deploy, err := e.s.DeployResource(e.ctx, e.project, e.resource.ID, deployments.NewDeployment{})
	if err != nil {
		t.Fatal(err)
	}
	wr := deployments.WorkloadRefresh{ResourceID: e.resource.ID, ResourceName: e.resource.Name, Namespace: "shop",
		Kind: "deployment", Name: "whoami", Images: []string{"registry:5000/whoami:v1.12.0"}, Trigger: deployments.TriggerAPI}
	for range 2 {
		r, err := e.s.RefreshWorkload(e.ctx, e.project, wr)
		if err != nil || r.Outcome != deployments.OutcomeQueued || r.Deployment.ID != "" {
			t.Fatalf("a refresh during the deploy = %+v, %v", r, err)
		}
	}
	close(release)
	e.wait(deploy.ID)

	var refresh deployments.Deployment
	deadline := time.Now().Add(10 * time.Second)
	for refresh.ID == "" && time.Now().Before(deadline) {
		list, err := e.s.ListResource(e.ctx, e.project, e.resource.ID, deployments.Filter{Action: stacks.ActionRefresh}, "", 10)
		if err != nil {
			t.Fatal(err)
		}
		if len(list) > 1 {
			t.Fatalf("the refreshes are %+v: the second didn't join the first", list)
		}
		if len(list) == 1 {
			refresh = list[0]
		}
		time.Sleep(20 * time.Millisecond)
	}
	refresh = e.wait(refresh.ID)
	if refresh.Status != stacks.StatusSucceeded || refresh.WorkloadNamespace != "shop" || refresh.WorkloadKind != "deployment" ||
		refresh.WorkloadName != "whoami" || refresh.ServiceName != "" || refresh.RevisionNumber != 0 {
		t.Errorf("the refresh is %+v", refresh)
	}
	text := e.text(refresh.ID)
	if !strings.Contains(text, "[mylab] refreshing the deployment shop/whoami of the resource whoami") ||
		strings.Contains(text, registryPassword) {
		t.Errorf("the refresh's output is:\n%s", text)
	}
	e.kube.mu.Lock()
	req := e.kube.refreshes[0]
	e.kube.mu.Unlock()
	if req.ResourceID != e.resource.ID || req.Kind != "deployment" || req.Namespace != "shop" || req.Name != "whoami" ||
		len(req.Registries) != 1 || req.Registries[0].Host != "registry:5000" || !req.Registries[0].Insecure ||
		req.Registries[0].Password != registryPassword {
		t.Errorf("the worker's request is %+v", req)
	}
	started := e.lastAudit(audit.DeploymentStarted)
	if !strings.Contains(string(started.Details), `"action":"refresh"`) || !strings.Contains(string(started.Details), `"name":"whoami"`) {
		t.Errorf("the audit's details are %s", started.Details)
	}

	// Without an active deploy, it starts at once.
	r, err := e.s.RefreshWorkload(e.ctx, e.project, wr)
	if err != nil || r.Outcome != deployments.OutcomeStarted || r.Deployment.WorkloadName != "whoami" {
		t.Fatalf("a refresh = %+v, %v", r, err)
	}
	e.wait(r.Deployment.ID)
}

// A workload's restart (DEP-12) is its resource's deployment, with the
// action restart and the workload, whose request has no credentials: while
// the resource's deploy runs, it waits, beside a refresh of the same
// workload, which it doesn't join; a second restart joins it. A webhook
// never restarts.
func TestRestartWorkload(t *testing.T) {
	e := newKubeEnv(t)
	release := make(chan struct{})
	e.kube.mu.Lock()
	e.kube.apply = func(ctx context.Context, req protocol.KubeApplyRequest, run orchestrator.Run) (orchestrator.Result, error) {
		<-release
		return applyOK(ctx, req, run)
	}
	e.kube.mu.Unlock()
	deploy, err := e.s.DeployResource(e.ctx, e.project, e.resource.ID, deployments.NewDeployment{})
	if err != nil {
		t.Fatal(err)
	}
	wr := deployments.WorkloadRefresh{ResourceID: e.resource.ID, ResourceName: e.resource.Name, Namespace: "shop",
		Kind: "deployment", Name: "whoami", Trigger: deployments.TriggerCLI}
	for range 2 {
		r, err := e.s.RestartWorkload(e.ctx, e.project, wr)
		if err != nil || r.Outcome != deployments.OutcomeQueued || r.Deployment.ID != "" {
			t.Fatalf("a restart during the deploy = %+v, %v", r, err)
		}
	}
	refresh := wr
	refresh.Images = []string{"registry:5000/whoami:v1.12.0"}
	if r, err := e.s.RefreshWorkload(e.ctx, e.project, refresh); err != nil || r.Outcome != deployments.OutcomeQueued {
		t.Fatalf("a refresh during the deploy = %+v, %v", r, err)
	}
	close(release)
	e.wait(deploy.ID)

	var restart deployments.Deployment
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		list, err := e.s.ListResource(e.ctx, e.project, e.resource.ID, deployments.Filter{}, "", 10)
		if err != nil {
			t.Fatal(err)
		}
		var restarts, refreshes []deployments.Deployment
		for _, d := range list {
			switch d.Action {
			case stacks.ActionRestart:
				restarts = append(restarts, d)
			case stacks.ActionRefresh:
				refreshes = append(refreshes, d)
			}
		}
		if len(restarts) > 1 {
			t.Fatalf("the restarts are %+v: the second didn't join the first", restarts)
		}
		if len(restarts) == 1 && len(refreshes) == 1 && refreshes[0].Finished() {
			restart = restarts[0]
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if restart.ID == "" {
		t.Fatal("the restart and the refresh didn't both run")
	}
	restart = e.wait(restart.ID)
	if restart.Status != stacks.StatusSucceeded || restart.WorkloadNamespace != "shop" || restart.WorkloadKind != "deployment" ||
		restart.WorkloadName != "whoami" || restart.Trigger != deployments.TriggerCLI {
		t.Errorf("the restart is %+v", restart)
	}
	if text := e.text(restart.ID); !strings.Contains(text, "[mylab] restarting the deployment shop/whoami of the resource whoami: its pods start again") {
		t.Errorf("the restart's output is:\n%s", text)
	}
	e.kube.mu.Lock()
	reqs := e.kube.restarts
	e.kube.mu.Unlock()
	if len(reqs) != 1 || reqs[0].ResourceID != e.resource.ID || reqs[0].Kind != "deployment" || reqs[0].Name != "whoami" {
		t.Errorf("the worker's requests are %+v", reqs)
	}

	wr.Trigger = deployments.TriggerWebhook
	if _, err := e.s.RestartWorkload(e.ctx, e.project, wr); err == nil {
		t.Error("a webhook's restart started")
	}
}
