package web

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

const (
	hookerEmail = "hook@lab.test"
	hooker      = "hooker"
)

func webhooksURL(p *fakeProject) string { return "/projects/" + p.id + "/webhooks" }

// withWebhooksLab is the monitoring lab, with a user who may manage
// webhooks, and see the cluster, but not deploy.
func withWebhooksLab(api *fakeAPI) (*fakeProject, *fakeCluster) {
	lab, cluster := withMonitoringLab(api)
	api.addUser(hookerEmail, "Hugo Hooker", "")
	api.addRole(hooker, "project", []string{"project.read", "monitoring.read", "webhooks.manage"})
	lab.roles[hookerEmail] = []string{hooker}
	return lab, cluster
}

// The drawer's Webhook section is for holders of webhooks.manage, with
// Create for those who may deploy too, and a note for the others; so is
// the Webhooks nav item. Pull latest image is for those who may deploy.
func TestServiceWebhookSection(t *testing.T) {
	api := newFakeAPI().withAdmin()
	lab, cluster := withWebhooksLab(api)
	svc := cluster.services[0]
	drawer := servicesURL(lab) + "/" + svc.id

	rec := signedInAs(t, api, adminEmail).get(drawer)
	checkPage(t, "GET the drawer", rec, http.StatusOK, "Webhook", "The service has no webhook.")
	checkHTML(t, "GET the drawer", rec,
		`<section id="service-webhook" aria-labelledby="service-webhook-title"`,
		`<form method="post" action="`+drawer+`/webhook"><button type="submit" class="btn btn-primary">Create webhook</button></form>`,
		`<a href="`+drawer+`/refresh" class="link">Pull latest image</a>`,
		`<a href="`+webhooksURL(lab)+`" class="sidenav-link">`)

	// Without deployments.create: no Create, a note why, and no Pull latest
	// image; the nav has Webhooks.
	rec = signedInAs(t, api, hookerEmail).get(drawer)
	checkPage(t, "GET the drawer, as a webhook manager", rec, http.StatusOK, "The service has no webhook.",
		"Creating or rotating a webhook requires the permission deployments.create too")
	checkHTML(t, "GET the drawer, as a webhook manager", rec, `<a href="`+webhooksURL(lab)+`" class="sidenav-link">`)
	if body := rec.Body.String(); strings.Contains(body, ">Create webhook</button>") || strings.Contains(body, `class="link">Pull latest image</a>`) {
		t.Error("GET the drawer, as a webhook manager: Create webhook or Pull latest image, want neither")
	}

	// Without webhooks.manage: no section, no nav item, and the webhook
	// isn't asked for.
	before := len(api.callsTo(serviceWebhookAPIPath(lab.id, svc.name)))
	rec = signedInAs(t, api, monitorEmail).get(drawer)
	checkPage(t, "GET the drawer, as a monitor", rec, http.StatusOK, "hello_web")
	if body := rec.Body.String(); strings.Contains(body, "service-webhook") || strings.Contains(body, webhooksURL(lab)) ||
		strings.Contains(body, `class="link">Pull latest image</a>`) {
		t.Error("GET the drawer, as a monitor: a Webhook section, the nav's Webhooks or Pull latest image, want none")
	}
	if after := len(api.callsTo(serviceWebhookAPIPath(lab.id, svc.name))); after != before {
		t.Errorf("GET the drawer, as a monitor: %d calls of the webhook, want none", after-before)
	}

	// A webhook shows who created it and when, when it was last used, and
	// how that went, with why it was ignored.
	hook := api.addWebhook(lab, svc.name, hookerEmail)
	used := time.Now().Add(-3 * time.Minute)
	hook.lastUsed, hook.outcome, hook.reason = &used, outcomeIgnored, "harbor pushed library/nginx:1, and the service's image is registry:5000/whoami:latest"
	rec = signedInAs(t, api, adminEmail).get(drawer)
	checkPage(t, "GET the drawer with a webhook", rec, http.StatusOK, "Hugo Hooker,", "Last used", "Ignored",
		"Harbor pushed library/nginx:1, and the service's image is registry:5000/whoami:latest.")
	checkHTML(t, "GET the drawer with a webhook", rec,
		`<a href="`+drawer+`/webhook/rotate" class="btn btn-secondary">Rotate webhook</a>`,
		`<a href="`+webhooksURL(lab)+`/hello_web/revoke?service_id=`+svc.id+`" class="btn btn-danger-ghost">Revoke webhook</a>`)
	if body := rec.Body.String(); strings.Contains(body, "mlh_") || strings.Contains(body, ">Create webhook</button>") {
		t.Error("GET the drawer with a webhook: its token, or Create, want neither")
	}
	rec = signedInAs(t, api, hookerEmail).get(drawer)
	checkPage(t, "GET the drawer with a webhook, as its creator", rec, http.StatusOK, "You,")
	if strings.Contains(rec.Body.String(), "Rotate webhook") {
		t.Error("GET the drawer with a webhook, as a webhook manager: Rotate, want none")
	}

	// The forms aren't theirs who may not use them.
	hooks := signedInAs(t, api, hookerEmail)
	checkPage(t, "POST a webhook, as a webhook manager", hooks.post(drawer+"/webhook", nil), http.StatusForbidden, webhookNotAllowed)
	checkPage(t, "GET Rotate, as a webhook manager", hooks.get(drawer+"/webhook/rotate"), http.StatusForbidden, webhookNotAllowed)
	checkPage(t, "GET Pull latest image, as a webhook manager", hooks.get(drawer+"/refresh"), http.StatusForbidden, refreshNotAllowed)
	monitors := signedInAs(t, api, monitorEmail)
	checkPage(t, "GET the webhooks, as a monitor", monitors.get(webhooksURL(lab)), http.StatusForbidden, webhooksNotAllowed)
	checkPage(t, "GET Revoke, as a monitor", monitors.get(webhooksURL(lab)+"/hello_web/revoke"), http.StatusForbidden, webhooksNotAllowed)
}

// Create shows the URL once, in the drawer that the post goes to, from a
// sealed cookie, with how to set it up; a reload doesn't show it again,
// and a post of a page that showed no webhook doesn't rotate the one that
// has been created since.
func TestCreateWebhook(t *testing.T) {
	api := newFakeAPI().withAdmin()
	lab, cluster := withWebhooksLab(api)
	svc := cluster.services[0]
	drawer := servicesURL(lab) + "/" + svc.id
	admin := signedInAs(t, api, adminEmail)

	rec := admin.post(drawer+"/webhook", nil)
	checkRedirect(t, "POST a webhook", rec, drawer+"#service-webhook")
	hook := lab.webhook(svc.name)
	if hook == nil {
		t.Fatal("POST a webhook: none created")
	}
	cookie := admin.cookies[newWebhookCookie]
	if cookie == "" || strings.Contains(cookie, "mlh_") || strings.Contains(rec.Header().Get("Location"), "mlh_") {
		t.Fatalf("POST a webhook: cookie %q, Location %q; want the URL sealed in the cookie only", cookie, rec.Header().Get("Location"))
	}
	if sc := rec.Header().Get("Set-Cookie"); !strings.Contains(sc, "HttpOnly") || !strings.Contains(sc, "Max-Age=60") {
		t.Errorf("POST a webhook: Set-Cookie %q, want HttpOnly, for a minute", sc)
	}

	rec = admin.get(drawer)
	checkPage(t, "GET the drawer after Create", rec, http.StatusOK, "Webhook created.", "no page shows it again",
		"Artifact pushed", "Registry packages", "Leave its Secret empty.", "You,", "Never")
	checkHTML(t, "GET the drawer after Create", rec, "In the repository's Webhooks, paste the URL.",
		`<code id="webhook-curl" class="font-mono text-code-02 break-all">curl -fsS -X POST "$MYLAB_WEBHOOK_URL"</code>`,
		`<dd id="new-webhook-url" class="font-mono text-code-02 break-all">`+hook.url+`</dd>`,
		`<copy-button for="new-webhook-url"`, `<copy-button for="webhook-curl"`)
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("GET the drawer after Create: Cache-Control %q, want no-store", rec.Header().Get("Cache-Control"))
	}
	if body := admin.get(drawer).Body.String(); strings.Contains(body, hook.url) || strings.Contains(body, "Webhook created.") {
		t.Error("GET the drawer again: the URL, want it shown once")
	}

	// A stale page's Create, posted after the webhook was created, rotates nothing.
	rec = admin.post(drawer+"/webhook", nil)
	checkRedirect(t, "POST Create again", rec, drawer+"#service-webhook")
	if lab.webhook(svc.name) != hook {
		t.Error("POST Create again: the webhook was rotated, want it kept")
	}
	if body := admin.get(drawer).Body.String(); !strings.Contains(body, "The webhook changed.") || strings.Contains(body, "mlh_") {
		t.Errorf("GET the drawer after Create again: want the notice, without a URL: %.300s", body)
	}

	// A forged cookie shows nothing; nor does another service's drawer.
	legacy := servicesURL(lab) + "/" + cluster.services[len(cluster.services)-1].id
	forged := signedInAs(t, api, adminEmail)
	forged.cookies[newWebhookCookie] = "bWxoX2ZvcmdlZA"
	if body := forged.get(drawer).Body.String(); strings.Contains(body, "Webhook rotated.") || strings.Contains(body, "mlh_") {
		t.Error("GET the drawer with a forged cookie: a URL, want none")
	}
	checkRedirect(t, "POST Rotate", admin.post(drawer+"/webhook", map[string]string{"expected": hook.id}), drawer+"#service-webhook")
	if body := admin.get(legacy).Body.String(); strings.Contains(body, "Webhook rotated.") || strings.Contains(body, "mlh_") {
		t.Error("GET another service's drawer after Rotate: a URL, want none")
	}

	// A service that isn't of a stack of the project can't have one: the
	// drawer says why, at the post's status.
	rec = admin.post(legacy+"/webhook", nil)
	checkPage(t, "POST a webhook of a service without a stack", rec, http.StatusNotFound, "Webhook not created.",
		"The cluster has no service legacy_cron in a stack of the project.")
}

// Rotate warns first, then shows the new URL once; the old one is gone.
func TestRotateWebhook(t *testing.T) {
	api := newFakeAPI().withAdmin()
	lab, cluster := withWebhooksLab(api)
	svc := cluster.services[0]
	drawer := servicesURL(lab) + "/" + svc.id
	admin := signedInAs(t, api, adminEmail)

	rec := admin.get(drawer + "/webhook/rotate")
	checkPage(t, "GET Rotate without a webhook", rec, http.StatusOK, "The service has no webhook to rotate.")

	old := api.addWebhook(lab, svc.name, adminEmail)
	rec = admin.get(drawer + "/webhook/rotate")
	checkPage(t, "GET Rotate", rec, http.StatusOK, "The current URL stops working at once.", "gets 404 until it has the new one", "hello_web")
	checkHTML(t, "GET Rotate", rec, `<form method="post" action="`+drawer+`/webhook"`,
		`<input type="hidden" name="expected" value="`+old.id+`">`, `<button type="submit" class="btn btn-primary">Rotate webhook</button>`)

	rec = admin.post(drawer+"/webhook", map[string]string{"expected": old.id})
	checkRedirect(t, "POST Rotate", rec, drawer+"#service-webhook")
	rotated := lab.webhook(svc.name)
	if rotated == old {
		t.Fatal("POST Rotate: not rotated")
	}
	rec = admin.get(drawer)
	checkPage(t, "GET the drawer after Rotate", rec, http.StatusOK, "Webhook rotated.", "Its old URL stopped working")
	if body := rec.Body.String(); !strings.Contains(body, rotated.url) || strings.Contains(body, old.url) {
		t.Error("GET the drawer after Rotate: want the new URL, and not the old one")
	}

	// Its page, posted again, rotates nothing.
	checkRedirect(t, "POST Rotate again", admin.post(drawer+"/webhook", map[string]string{"expected": old.id}), drawer+"#service-webhook")
	if lab.webhook(svc.name) != rotated {
		t.Error("POST Rotate again: rotated again, want it kept")
	}
}

// Revoke confirms first, from the drawer or the list, and goes back there.
func TestRevokeWebhook(t *testing.T) {
	api := newFakeAPI().withAdmin()
	lab, cluster := withWebhooksLab(api)
	svc := cluster.services[0]
	drawer := servicesURL(lab) + "/" + svc.id
	hooks := signedInAs(t, api, hookerEmail)
	api.addWebhook(lab, svc.name, adminEmail)

	page := webhooksURL(lab) + "/hello_web/revoke"
	rec := hooks.get(page + "?service_id=" + svc.id)
	checkPage(t, "GET Revoke from the drawer", rec, http.StatusOK, "Revoke webhook", "gets 404", "hello_web")
	checkHTML(t, "GET Revoke from the drawer", rec, `<form method="post" action="`+page+`"`,
		`<input type="hidden" name="service_id" value="`+svc.id+`">`, `<a href="`+drawer+`#service-webhook" class="btn btn-secondary">Cancel</a>`)

	rec = hooks.post(page, map[string]string{"service_id": svc.id})
	checkRedirect(t, "POST Revoke from the drawer", rec, drawer+"#service-webhook")
	if lab.webhook(svc.name) != nil {
		t.Fatal("POST Revoke: not revoked")
	}
	checkPage(t, "GET the drawer after Revoke", hooks.get(drawer), http.StatusOK, "Webhook revoked.", "The service has no webhook.")

	// From the list, back to the list; one that's gone says so.
	api.addWebhook(lab, svc.name, adminEmail)
	checkRedirect(t, "POST Revoke from the list", hooks.post(page, nil), webhooksURL(lab))
	checkHTML(t, "GET Revoke of none", hooks.get(page), "It's revoked already: the service has no webhook.")
	checkRedirect(t, "POST Revoke of none", hooks.post(page, nil), webhooksURL(lab))
	checkPage(t, "GET the list after Revoke of none", hooks.get(webhooksURL(lab)), http.StatusOK, "It's revoked already.", "No webhooks.")
}

// The Webhooks page lists the project's webhooks, each linking to its
// service's drawer, or saying the cluster no longer has it.
func TestWebhookList(t *testing.T) {
	api := newFakeAPI().withAdmin()
	lab, cluster := withWebhooksLab(api)
	svc := cluster.services[0]
	hooks := signedInAs(t, api, hookerEmail)

	checkPage(t, "GET the webhooks, without one", hooks.get(webhooksURL(lab)), http.StatusOK, "No webhooks.")

	api.addWebhook(lab, svc.name, adminEmail)
	gone := api.addWebhook(lab, "hello_old", hookerEmail)
	used := time.Now().Add(-2 * time.Hour)
	gone.lastUsed, gone.outcome, gone.reason = &used, outcomeIgnored, "service_not_found"
	rec := hooks.get(webhooksURL(lab))
	checkPage(t, "GET the webhooks", rec, http.StatusOK, "Webhooks", "Not in the cluster", "Ignored",
		"The cluster had no service of the name in a stack of the project.", "Never")
	checkHTML(t, "GET the webhooks", rec, `<title>Webhooks · Lab · mylab</title>`,
		`<a href="`+webhooksURL(lab)+`" class="sidenav-link" aria-current="page">`,
		`<a href="`+servicesURL(lab)+`/`+svc.id+`" class="link font-mono text-code-02 wrap-anywhere">hello_web</a>`,
		`<span class="font-mono text-code-02 wrap-anywhere">hello_old</span>`,
		`<a href="`+webhooksURL(lab)+`/hello_old/revoke" class="btn btn-sm btn-danger-ghost">`)
	rows := tableRows(rec)
	if len(rows) != 2 || !strings.Contains(rows[0], "hello_old") || !strings.Contains(rows[0], "You,") ||
		!strings.Contains(rows[1], "User u-admin@lab") {
		t.Errorf("GET the webhooks: rows %q, want hello_old's, by You, then hello_web's, by a user it can't name", rows)
	}

	// While the cluster can't answer, the list says so, and links nowhere.
	cluster.fail = clusterNoManager
	rec = hooks.get(webhooksURL(lab))
	checkHTML(t, "GET the webhooks, while the cluster is down", rec, "The cluster can't answer now")
	if strings.Contains(rec.Body.String(), servicesURL(lab)+"/"+svc.id) {
		t.Error("GET the webhooks, while the cluster is down: a link to the drawer, want none")
	}
}

// Pull latest image confirms first, then refreshes the service, with an
// idempotency key, and goes to its deployment, or back to the drawer when
// it waits.
func TestPullLatestImage(t *testing.T) {
	api := newFakeAPI().withAdmin()
	lab, cluster := withWebhooksLab(api)
	svc := cluster.services[0]
	hello := lab.stacks[0]
	drawer := servicesURL(lab) + "/" + svc.id
	admin := signedInAs(t, api, adminEmail)

	rec := admin.get(drawer + "/refresh")
	checkPage(t, "GET Pull latest image", rec, http.StatusOK, "Pull latest image", "hello_web", "registry:5000/whoami:latest", "hello",
		"When the registry has a new image under the tag")
	checkHTML(t, "GET Pull latest image", rec, `<form method="post" action="`+drawer+`/refresh"`,
		`<button type="submit" class="btn btn-primary" data-busy="Pulling…">Pull latest image</button>`)
	key := between(rec.Body.String(), `name="idempotency_key" value="`, `"`)

	rec = admin.post(drawer+"/refresh", map[string]string{"idempotency_key": key})
	d := lab.deployments[len(lab.deployments)-1]
	if d.action != actionRefresh || d.service != "hello_web" || d.stack != hello {
		t.Fatalf("POST Pull latest image: the deployment %+v, want a refresh of hello_web", d)
	}
	checkRedirect(t, "POST Pull latest image", rec, deploymentURL(lab, d.id))
	calls := callsOf(api, http.MethodPost, "/projects/"+lab.id+"/services/hello_web/refresh")
	if len(calls) != 1 || calls[0].header.Get("Idempotency-Key") != key {
		t.Errorf("POST Pull latest image: calls %+v, want one with the page's key", calls)
	}

	// Its deployment's page says it's a refresh of the service, by the API.
	rec = admin.get(deploymentURL(lab, d.id))
	checkPage(t, "GET the refresh", rec, http.StatusOK, "Refresh started.", "Refresh of", "Refresh hello_web.", "Trigger", "API",
		"Updated to the image that its tag named then.")
	if strings.Contains(rec.Body.String(), "Variables used") {
		t.Error("GET the refresh: Variables used, want none")
	}

	// While it's active, another waits, and the drawer says so.
	rec = admin.post(drawer+"/refresh", map[string]string{"idempotency_key": newIdempotencyKey()})
	checkRedirect(t, "POST Pull latest image while one is active", rec, drawer)
	checkPage(t, "GET the drawer after a queued refresh", admin.get(drawer), http.StatusOK, "Refresh queued.",
		"It waits for the stack's active deployment to end")

	// A cluster that can't answer goes back to the drawer, which says why.
	cluster.fail = clusterNoManager
	checkRedirect(t, "POST Pull latest image while the cluster is down",
		admin.post(drawer+"/refresh", map[string]string{"idempotency_key": newIdempotencyKey()}), drawer)
}

// A refresh shows in its stack's deployments as Refresh and its service,
// with its trigger, and the filter has it; it leaves Redeploy as it was.
func TestRefreshDeployments(t *testing.T) {
	api := newFakeAPI().withAdmin()
	lab, _ := withWebhooksLab(api)
	hello := lab.stacks[0]
	admin := signedInAs(t, api, adminEmail)
	api.addDeployment(lab, hello, actionDeploy, runSucceeded, "")
	r := api.addDeployment(lab, hello, actionRefresh, runSucceeded, "", "[mylab] refreshing hello_web\n")
	r.service, r.trigger = "hello_web", "webhook"

	list := stackURL(lab, hello) + "/deployments"
	rec := admin.get(list)
	checkHTML(t, "GET the deployments", rec, `<th scope="col">Trigger</th>`,
		`<a href="`+deploymentURL(lab, r.id)+`" class="link">Refresh hello_web</a>`,
		`<td class="whitespace-nowrap">Webhook</td>`, `<td class="whitespace-nowrap">API</td>`,
		`<option value="refresh">Refresh</option>`)
	rec = admin.get(list + "?" + url.Values{"action": {"refresh"}}.Encode())
	if rows := tableRows(rec); len(rows) != 1 || !strings.Contains(rows[0], "Refresh hello_web") {
		t.Errorf("GET the refreshes: rows %q, want the refresh", rows)
	}
	checkPage(t, "GET the refresh", admin.get(deploymentURL(lab, r.id)), http.StatusOK, "Refresh hello_web.", "Webhook")

	// The latest revision is deployed still: the stack's page offers
	// Redeploy, and shows the refresh as its latest deployment.
	rec = admin.get(stackURL(lab, hello))
	checkPage(t, "GET the stack after a refresh", rec, http.StatusOK, "Redeploy", "Refresh hello_web")
}
