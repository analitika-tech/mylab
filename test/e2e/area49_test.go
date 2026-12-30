//go:build e2e

package e2e

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

// ciDelivery is a delivery of one of the forges to a CI connection's
// webhook, signed with the secret.
func ciDelivery(t *testing.T, connection obj, secret, event string, body any) apiCall {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(raw)
	sig := hex.EncodeToString(mac.Sum(nil))
	header := map[string]string{"X-GitHub-Event": event, "X-Hub-Signature-256": "sha256=" + sig}
	if connection.str("forge") == "forgejo" {
		header = map[string]string{"X-Forgejo-Event": event, "X-Forgejo-Signature": sig}
	}
	return apiCall{method: http.MethodPost, path: "/api/v1/ci-jobs/hooks/" + connection.str("id"), body: json.RawMessage(raw),
		header: header, want: http.StatusOK}
}

// ciJobBody is GitHub's workflow_job, as its published examples are.
func ciJobBody(run, job, attempt int, status, conclusion string) map[string]any {
	j := map[string]any{"id": job, "run_id": run, "run_attempt": attempt, "workflow_name": "CI", "head_branch": "main", "name": "test",
		"status": status, "conclusion": nil, "labels": []string{"self-hosted"}, "runner_name": "vm-7", "steps": []any{}, "created_at": "2026-12-30T14:00:00Z",
		"started_at": "2026-12-30T14:00:05Z", "html_url": fmt.Sprintf("https://github.com/e2e/shop/actions/runs/%d/job/%d", run, job)}
	if conclusion != "" {
		j["conclusion"], j["completed_at"] = conclusion, "2026-12-30T14:01:05Z"
	}
	return map[string]any{"workflow_job": j, "repository": map[string]any{"full_name": "e2e/shop", "html_url": "https://github.com/e2e/shop"}}
}

// areaCIJobs: a bare-metal project's CI jobs (P46), from the signed
// deliveries of GitHub's and Forgejo's webhooks, which the suite sends in
// their place: a run's jobs as they go, late, and rerun; the list's pages
// and filters; a refused delivery, which the connection explains; a new
// secret; and who may do what. Another type of project has none.
func areaCIJobs(t *testing.T, s *suite) {
	admin := s.user(t, "admin")
	const name = "e2e-ci-jobs"
	in := func(args ...string) []string { return append([]string{"ci-jobs"}, append(args, "--project", name)...) }
	project := s.labObj(t, admin, "project", "create", name, "--cluster-type", "bare-metal").str("id")
	s.labRefused(t, admin, "cluster_type_mismatch", "ci-jobs", "run", "list", "--project", "e2e")

	gh := s.labObj(t, admin, in("connection", "create", "--forge", "github")...)
	secret := gh.str("webhook_secret")
	s.secret("a CI connection's secret", secret)
	mustEqual(t, "the webhook's URL", gh.str("webhook_url"), masterURL+"/api/v1/ci-jobs/hooks/"+gh.str("id"))
	mustEqual(t, "a new connection's status", gh.str("status"), "waiting")
	s.labRefused(t, admin, "ci_connection_name_taken", in("connection", "create", "--forge", "github")...)
	fj := s.labObj(t, admin, in("connection", "create", "--forge", "forgejo", "--forge-url", "https://forgejo.example.com")...)
	fjSecret := fj.str("webhook_secret")
	s.secret("a CI connection's secret", fjSecret)

	// Three runs of GitHub's: one ends before it's told that it runs, one
	// fails and is rerun, and one waits.
	for _, b := range []map[string]any{
		ciJobBody(1, 10, 1, "completed", "success"), ciJobBody(1, 10, 1, "in_progress", ""),
		ciJobBody(2, 20, 1, "completed", "failure"), ciJobBody(2, 21, 2, "in_progress", ""), ciJobBody(3, 30, 1, "queued", ""),
	} {
		mustEqual(t, "a job's delivery", s.api(t, ciDelivery(t, gh, secret, "workflow_job", b)).obj(t).str("outcome"), "accepted")
	}
	mustEqual(t, "a ping's delivery", s.api(t, ciDelivery(t, gh, secret, "ping", map[string]any{})).obj(t).str("outcome"), "ignored")
	s.api(t, ciDelivery(t, fj, fjSecret, "workflow_job_running", map[string]any{"action": "job_status_changed",
		"job": map[string]any{"id": 5, "run_id": 1, "attempt": 1, "name": "build", "status": "running", "runs_on": []string{"docker"},
			"html_url": "https://forgejo.example.com/e2e/web/actions/runs/1/jobs/0/attempt/1"},
		"run": map[string]any{"id": 1, "workflow_id": "ci.yml", "prettyref": "main", "trigger_event": "push", "status": "running",
			"html_url": "https://forgejo.example.com/e2e/web/actions/runs/1", "repository": map[string]any{"full_name": "e2e/web"}}}))

	runs := s.labObj(t, admin, in("run", "list")...).items()
	mustEqual(t, "the runs", len(runs), 4)
	want := []string{"running", "waiting", "running", "completed"}
	for i, r := range runs {
		mustEqual(t, fmt.Sprintf("run %d's status", i), r.str("status"), want[i])
	}
	mustEqual(t, "the rerun's attempt", runs[2].str("attempt"), "2")
	page := s.get(t, admin, "/api/v1/projects/"+project+"/ci-jobs/runs?limit=3")
	mustEqual(t, "a page's runs", len(page.items()), 3)
	rest := s.get(t, admin, "/api/v1/projects/"+project+"/ci-jobs/runs?limit=3&cursor="+url.QueryEscape(page.str("next_cursor"))).items()
	mustEqual(t, "the last page's runs", len(rest), 1)
	mustEqual(t, "the last page's run", rest[0].str("id"), runs[3].str("id"))
	for flag, value := range map[string]string{"--result": "success", "--forge": "forgejo", "--repository": "WEB", "--status": "waiting"} {
		mustEqual(t, "the runs with "+flag, len(s.labObj(t, admin, in("run", "list", flag, value)...).items()), 1)
	}
	mustEqual(t, "a run", s.labObj(t, admin, in("run", "get", runs[2].str("id"))...).str("repository"), "e2e/shop")
	jobs := s.labObj(t, admin, in("run", "jobs", runs[2].str("id"))...).items()
	mustEqual(t, "the rerun's jobs", len(jobs), 2)
	mustEqual(t, "the replaced attempt", jobs[1].str("superseded")+" "+jobs[1].str("result"), "true failure")

	// A wrong secret, no secret, and an unknown connection get one answer,
	// and the connection says why.
	refused := ciDelivery(t, gh, "wrong", "workflow_job", ciJobBody(4, 40, 1, "queued", ""))
	refused.want, refused.code = http.StatusUnauthorized, "bad_signature"
	s.api(t, refused)
	refused.path = "/api/v1/ci-jobs/hooks/01951c2e-7a8b-7c3d-9e4f-5a6b7c8d9e0f"
	s.api(t, refused)
	mustEqual(t, "the connection's problem", s.labObj(t, admin, in("connection", "get", "GitHub")...).str("last_problem"), "bad_signature")

	// A viewer sees the runs and the connections, and changes none.
	viewer := s.user(t, "viewer")
	s.lab(t, admin, "member", "set", viewer.Email, "--role", "viewer", "--project", name)
	mustEqual(t, "a viewer's runs", len(s.labObj(t, viewer, in("run", "list")...).items()), 4)
	if out := s.lab(t, viewer, in("connection", "get", "GitHub", "-o", "json")...); strings.Contains(out, secret) {
		t.Error("the connection's answer has its secret")
	}
	for _, args := range [][]string{
		in("connection", "create", "--forge", "github", "--name", "viewers"), in("connection", "update", "GitHub", "--name", "viewers"),
		in("connection", "replace-secret", "GitHub"), in("connection", "delete", "GitHub"),
	} {
		s.labRefused(t, viewer, "permission_denied", args...)
	}

	// The old secret stops working at once.
	renewed := s.labObj(t, admin, in("connection", "replace-secret", "GitHub")...).str("webhook_secret")
	s.secret("a CI connection's secret", renewed)
	old := ciDelivery(t, gh, secret, "workflow_job", ciJobBody(3, 30, 1, "in_progress", ""))
	old.want, old.code = http.StatusUnauthorized, "bad_signature"
	s.api(t, old)
	s.api(t, ciDelivery(t, gh, renewed, "workflow_job", ciJobBody(3, 30, 1, "in_progress", "")))

	mustEqual(t, "the renamed connection", s.labObj(t, admin, in("connection", "update", "GitHub", "--name", "hub")...).str("name"), "hub")
	s.lab(t, admin, in("connection", "delete", "hub")...)
	mustEqual(t, "the connections left", len(s.labObj(t, admin, in("connection", "list")...).items()), 1)
	mustEqual(t, "the runs left", len(s.labObj(t, admin, in("run", "list")...).items()), 1)
	s.lab(t, admin, "project", "delete", name, "--confirm", name)
}
