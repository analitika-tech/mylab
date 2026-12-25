package web

import (
	"html"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

// unsafeWarning is one of DEP-13's warnings, as a worker words it.
const unsafeWarning = "the service hello_web updates stop-first: a failed update takes one of its 2 replicas away. " +
	"Set update_config's order: start-first, which starts each new task before its old one stops"

// A stack's page links to its deploy's preview (UI-58), which shows each
// service's action, restart and changes, the networks, configs and
// secrets, and the warnings, as labctl stack diff does, with the form that
// deploys the revision that it previewed; a preview that changes nothing
// says so; one that the API refuses says why, and shows no services; and
// only a holder of deployments.create may see it.
func TestPreviewStack(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab, hello := withDeploymentsLab(api)
	stack := stackURL(lab, hello)
	page := stack + "/preview"
	admin := signedInAs(t, api, adminEmail)

	// The stack's page has Preview deploy beside the deploy.
	checkHTML(t, "GET the stack", admin.get(stack), `<div class="flex flex-wrap gap-px"><a href="`+page+`" class="btn btn-secondary">Preview deploy</a>`)

	hello.preview = map[string]any{
		"services": []map[string]any{{
			"name": "hello_web", "action": "update", "restart": "yes", "reasons": []string{"its image's tag names another digest now"},
			"changes": []map[string]any{
				{"field": "image", "before": []string{"nginx:1.27"}, "after": []string{"nginx:1.28"}},
				{"field": "environment_values", "before": []string{"A", "B"}, "after": []string{"B", "A"}},
			},
			"image": map[string]any{"image": "nginx:1.28", "tag_moved": true, "error": nil},
		}, {
			"name": "hello_old", "action": "remove", "restart": "no", "reasons": []string{}, "changes": []map[string]any{}, "image": nil,
		}, {
			"name": "hello_<cache>", "action": "create", "restart": "maybe", "reasons": []string{"its image's digest is unknown"},
			"changes": []map[string]any{{"field": "image", "before": []string{}, "after": []string{"redis:8"}}},
			"image":   map[string]any{"image": "redis:8", "tag_moved": false, "error": "the registry can't be reached"},
		}},
		"networks": []map[string]any{{"name": "hello_default", "action": "create", "reason": nil}},
		"configs":  []map[string]any{{"name": "hello_app_000000000001", "action": "keep", "reason": "a previous spec uses it"}},
		"warnings": []string{unsafeWarning},
	}
	rec := admin.get(page)
	checkPage(t, "GET the preview", rec, http.StatusOK, "What a deploy of revision 1, the latest, would do",
		"The service hello_web updates stop-first: a failed update takes one of its 2 replicas away. Set update_config's order: "+
			"start-first, which starts each new task before its old one stops.",
		"Restart: yes, its image's tag names another digest now.", "Its image's tag names another digest now than the one that runs.",
		"Restart: no.", "Restart: maybe, its image's digest is unknown.", "Its image's digest is unknown: The registry can't be reached.",
		"environment values (the order changes)", "hello_<cache>", "A previous spec uses it.")
	checkHTML(t, "GET the preview", rec, `<title>Preview of hello · Lab · mylab</title>`,
		`<h2 id="preview-warnings" class="text-heading-03">Warnings</h2>`,
		`<span class="font-mono text-code-02 wrap-anywhere">hello_web</span>`, "> Updated</span>", "> Removed</span>", "> Created</span>",
		`<span class="sr-only">Before: </span>nginx:1.27</td>`, `<span class="sr-only">After: </span>nginx:1.28</td>`,
		`<span class="sr-only">After: </span>redis:8</td>`, `<td class="font-mono text-code-02 wrap-anywhere">hello_default</td>`,
		`<form method="post" action="`+stack+`/deploy" class="panel space-y-4 p-4">`, `<input type="hidden" name="expected_revision" value="1">`)
	if body := rec.Body.String(); strings.Contains(body, "A deploy would change nothing") || strings.Contains(body, "Preview deploy") ||
		strings.Contains(body, "Before: </span>redis") {
		t.Error("GET the preview: nothing would change, Preview deploy, or a created service's before, want none")
	}
	body, call := postedJSON(t, api, http.MethodPost, stackAPIPath(lab.id, hello.id)+"/preview")
	if len(body) != 0 {
		t.Errorf("GET the preview: the API got %s, want the latest revision's", call.body)
	}

	// Deploy, from the preview, with its key and the revision that it
	// previewed.
	key := html.UnescapeString(between(rec.Body.String(), `name="idempotency_key" value="`, `"`))
	rec = admin.postValues(stack+"/deploy", url.Values{"idempotency_key": {key}, "expected_revision": {"1"}})
	if len(lab.deployments) != 1 {
		t.Fatalf("POST Deploy from the preview: %d deployments, want 1", len(lab.deployments))
	}
	checkRedirect(t, "POST Deploy from the preview", rec, deploymentURL(lab, lab.deployments[0].id))
	body, call = postedJSON(t, api, http.MethodPost, deploymentsAPIPath(lab.id, hello.id))
	if call.header.Get("Idempotency-Key") != key || body["expected_revision"] != float64(1) {
		t.Errorf("POST Deploy from the preview: the API got %s, with the key %q", call.body, call.header.Get("Idempotency-Key"))
	}
	lab.deployments[0].status = runSucceeded

	// Nothing would change.
	hello.preview = nil
	rec = admin.get(page)
	checkPage(t, "GET the preview of no change", rec, http.StatusOK, ". A deploy would change nothing.", "hello_web", "Restart: no.")
	if contains(rec, "Warnings") {
		t.Error("GET the preview of no change: Warnings, want none")
	}

	// The form deploys the revision that the preview previewed, which a
	// revision saved since makes stale.
	hello.addRevision(helloCompose+"# again\n", "", "api", 0)
	hello.preview = map[string]any{"revision_number": 1}
	checkHTML(t, "GET the preview of revision 1", admin.get(page), `<input type="hidden" name="expected_revision" value="1">`)
	hello.preview = nil

	// The API's refusals, with the form, and never a preview.
	lab.clusterDown = true
	rec = admin.get(page)
	checkPage(t, "GET the preview without a manager", rec, http.StatusServiceUnavailable, "No preview.", "No manager of the project")
	checkHTML(t, "GET the preview without a manager", rec, `<input type="hidden" name="expected_revision" value="2">`)
	if contains(rec, "hello_web") || contains(rec, "Observed") {
		t.Error("GET the preview without a manager: a preview, want none")
	}
	lab.clusterDown = false
	lab.previewTimeout = true
	checkPage(t, "GET the preview of a worker that doesn't answer", admin.get(page), http.StatusGatewayTimeout, "No preview.",
		"The worker didn't answer within 30 seconds. Try again: a preview changes nothing.")
	lab.previewTimeout = false
	hello.addRevision(helloCompose+"    environment:\n      TARGET: ${TARGET}\n", "", "api", 0)
	rec = admin.get(page)
	checkPage(t, "GET the preview without a variable", rec, http.StatusUnprocessableEntity, "No preview.", "Missing variables")
	checkHTML(t, "GET the preview without a variable", rec, `<a href="/projects/`+lab.id+`/variables/new?name=TARGET" class="link">Create variable`)

	// Neither the stack editor nor a reader may preview, without a call;
	// neither has Preview deploy.
	calls := len(callsOf(api, http.MethodPost, stackAPIPath(lab.id, hello.id)+"/preview"))
	for _, email := range []string{deployerEmail, stackReaderEmail} {
		b := signedInAs(t, api, email)
		checkPage(t, "GET the preview, as "+email, b.get(page), http.StatusForbidden, previewStackNotAllowed)
		if contains(b.get(stack), "Preview deploy") {
			t.Errorf("GET the stack, as %s: Preview deploy, want none", email)
		}
	}
	if n := len(callsOf(api, http.MethodPost, stackAPIPath(lab.id, hello.id)+"/preview")); n != calls {
		t.Errorf("GET the preview, as the editor and the reader: %d calls of the API, want none", n-calls)
	}
}
