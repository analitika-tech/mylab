package web

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
)

// Restart (DEP-12) is in a service's drawer for those who may deploy, but
// not for a service scaled to 0; its page says how Swarm replaces the
// tasks, then the restart goes to its deployment, or back to the drawer
// when it waits; a 409 nothing_to_restart stays on the page.
func TestRestartService(t *testing.T) {
	api := newFakeAPI().withAdmin()
	lab, cluster := withWebhooksLab(api)
	svc := cluster.services[0]
	svc.updateConfig = map[string]any{"parallelism": 1, "delay": "2s", "failure_action": "pause", "monitor": "5s",
		"max_failure_ratio": 0, "order": "start-first"}
	hello := lab.stacks[0]
	drawer := servicesURL(lab) + "/" + svc.id
	admin := signedInAs(t, api, adminEmail)

	checkHTML(t, "GET the drawer", admin.get(drawer), `<a href="`+drawer+`/restart" class="link">Restart</a>`)
	rec := admin.get(drawer + "/restart")
	checkPage(t, "GET Restart", rec, http.StatusOK, "Restart service", "hello_web", "hello",
		"Order start-first, 1 at a time, delay 2s", "as docker service update --force does")
	checkHTML(t, "GET Restart", rec, `<form method="post" action="`+drawer+`/restart"`,
		`<button type="submit" class="btn btn-primary" data-busy="Restarting…">Restart</button>`)
	key := between(rec.Body.String(), `name="idempotency_key" value="`, `"`)

	rec = admin.post(drawer+"/restart", map[string]string{"idempotency_key": key})
	d := lab.deployments[len(lab.deployments)-1]
	if d.action != actionRestart || d.service != "hello_web" || d.stack != hello {
		t.Fatalf("POST Restart: the deployment %+v, want a restart of hello_web", d)
	}
	checkRedirect(t, "POST Restart", rec, deploymentURL(lab, d.id))
	calls := callsOf(api, http.MethodPost, "/projects/"+lab.id+"/services/hello_web/restart")
	if len(calls) != 1 || calls[0].header.Get("Idempotency-Key") != key {
		t.Errorf("POST Restart: calls %+v, want one with the page's key", calls)
	}
	rec = admin.get(deploymentURL(lab, d.id))
	checkPage(t, "GET the restart", rec, http.StatusOK, "Restart started.", "Restart of", "Restart hello_web.",
		"Started again, and changed in nothing else.")
	if strings.Contains(rec.Body.String(), "Variables used") {
		t.Error("GET the restart: Variables used, want none")
	}

	// While it's active, another waits, and the drawer says so.
	rec = admin.post(drawer+"/restart", map[string]string{"idempotency_key": newIdempotencyKey()})
	checkRedirect(t, "POST Restart while one is active", rec, drawer)
	checkPage(t, "GET the drawer after a queued restart", admin.get(drawer), http.StatusOK, "Restart queued.",
		"It waits for the stack's active deployment to end")

	// A service scaled to 0 has no Restart, and the API refuses it.
	d.status = runSucceeded
	svc.desired = 0
	if body := admin.get(drawer).Body.String(); strings.Contains(body, `class="link">Restart</a>`) {
		t.Error("GET the drawer of a service scaled to 0: Restart, want none")
	}
	checkPage(t, "POST Restart of a service scaled to 0", admin.post(drawer+"/restart",
		map[string]string{"idempotency_key": newIdempotencyKey()}), http.StatusConflict, "Not restarted.",
		"It runs nothing to restart")

	// Without deployments.create, there's no Restart, and its page is a 403.
	svc.desired = 2
	hooks := signedInAs(t, api, hookerEmail)
	if body := hooks.get(drawer).Body.String(); strings.Contains(body, `class="link">Restart</a>`) {
		t.Error("GET the drawer, as a webhook manager: Restart, want none")
	}
	checkPage(t, "GET Restart, as a webhook manager", hooks.get(drawer+"/restart"), http.StatusForbidden, restartNotAllowed)
	checkPage(t, "POST Restart, as a webhook manager", hooks.post(drawer+"/restart", nil), http.StatusForbidden, restartNotAllowed)
}

// A restart shows in its stack's deployments as Restart and its service,
// and the filter has it; it leaves Redeploy as it was.
func TestRestartDeployments(t *testing.T) {
	api := newFakeAPI().withAdmin()
	lab, _ := withWebhooksLab(api)
	hello := lab.stacks[0]
	admin := signedInAs(t, api, adminEmail)
	api.addDeployment(lab, hello, actionDeploy, runSucceeded, "")
	r := api.addDeployment(lab, hello, actionRestart, runSucceeded, "", "[mylab] restarting hello_web\n")
	r.service, r.trigger = "hello_web", "cli"

	list := stackURL(lab, hello) + "/deployments"
	checkHTML(t, "GET the deployments", admin.get(list), `<a href="`+deploymentURL(lab, r.id)+`" class="link">Restart hello_web</a>`,
		`<option value="restart">Restart</option>`)
	rec := admin.get(list + "?" + url.Values{"action": {"restart"}}.Encode())
	if rows := tableRows(rec); len(rows) != 1 || !strings.Contains(rows[0], "Restart hello_web") {
		t.Errorf("GET the restarts: rows %q, want the restart", rows)
	}
	checkPage(t, "GET the stack after a restart", admin.get(stackURL(lab, hello)), http.StatusOK, "Redeploy", "Restart hello_web")
}

// A workload's Restart: in its drawer, its page, then a restart, which
// goes to its deployment, named after the workload.
func TestRestartWorkload(t *testing.T) {
	api := newFakeAPI().withAdmin()
	shop, _, _, _ := withKubeClusterLab(api)
	admin := signedInAs(t, api, adminEmail)
	workload := kubeNSURL(shop, "shop") + "/workloads/deployment/whoami"

	checkHTML(t, "GET the drawer", admin.get(workload), `<a href="`+workload+`/restart" class="link">Restart</a>`)
	rec := admin.get(workload + "/restart")
	checkPage(t, "GET Restart", rec, http.StatusOK, "Restart workload", "Deployment shop/whoami",
		"as kubectl rollout restart does")
	key := between(rec.Body.String(), `<input type="hidden" name="idempotency_key" value="`, `"`)
	rec = admin.postValues(workload+"/restart", url.Values{"idempotency_key": {key}})
	d := shop.deployments[len(shop.deployments)-1]
	if d.action != actionRestart {
		t.Fatalf("POST Restart: the deployment %+v, want a restart", d)
	}
	checkRedirect(t, "POST Restart", rec, "/projects/"+shop.id+"/deployments/"+d.id)
	if got := callsOf(api, http.MethodPost, "/projects/"+shop.id+"/cluster/namespaces/shop/workloads/deployment/whoami/restart"); len(got) != 1 ||
		got[0].header.Get("Idempotency-Key") != key {
		t.Errorf("POST Restart: the API got %+v", got)
	}
	checkPage(t, "GET the restart", admin.get("/projects/"+shop.id+"/deployments/"+d.id), http.StatusOK, "Restart started.",
		"Restart Deployment shop/whoami", "Workload")
	checkPage(t, "POST Restart of CoreDNS", admin.postValues(kubeNSURL(shop, "kube-system")+"/workloads/deployment/coredns/restart",
		url.Values{}), http.StatusUnprocessableEntity, "Not restarted.", "No resource of the project deployed the workload.")
}
