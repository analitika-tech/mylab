package cijobs_test

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/analitika-tech/mylab/internal/master/apperr"
	"github.com/analitika-tech/mylab/internal/master/audit"
	"github.com/analitika-tech/mylab/internal/master/cijobs"
	"github.com/analitika-tech/mylab/internal/master/forge"
	"github.com/analitika-tech/mylab/internal/master/rbac"
	"github.com/analitika-tech/mylab/internal/master/testworld"
)

type published struct {
	mu   sync.Mutex
	runs []cijobs.Run
}

func (p *published) Updated(_ context.Context, r cijobs.Run) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.runs = append(p.runs, r)
	return nil
}

// env is a bare-metal project with a service whose clock stands still, and
// its log.
type env struct {
	t       *testing.T
	w       *testworld.World
	s       *cijobs.Service
	pub     *published
	ctx     context.Context
	project string
	now     time.Time
	log     *bytes.Buffer
}

func newEnv(t *testing.T) *env {
	t.Helper()
	w := testworld.New(t)
	owner := w.User(t)
	e := &env{t: t, w: w, pub: &published{}, now: time.Date(2026, 12, 30, 15, 0, 0, 0, time.UTC), log: &bytes.Buffer{}}
	e.project = w.ProjectOf(t, owner, "bare-metal")
	e.ctx = testworld.As(t.Context(), owner)
	e.s = cijobs.New(cijobs.Deps{
		DB: w.DB, RBAC: w.RBAC, Keyring: w.Keyring, Audit: w.Audit, Publisher: e.pub,
		PublicURL: &url.URL{Scheme: "https", Host: "mylab.example.com"}, Log: slog.New(slog.NewTextHandler(e.log, nil)),
	})
	e.s.SetNow(func() time.Time { return e.now })
	return e
}

func (e *env) connect(from, forgeURL string) (cijobs.Connection, string) {
	e.t.Helper()
	c, secret, err := e.s.Connect(e.ctx, e.project, cijobs.NewConnection{Forge: from, ForgeURL: forgeURL})
	if err != nil {
		e.t.Fatal(err)
	}
	return c, secret
}

func sign(secret string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	return hex.EncodeToString(mac.Sum(nil))
}

func githubDelivery(event, secret string, body []byte) forge.Delivery {
	return forge.Delivery{ContentType: "application/json", Body: body, Headers: map[string]string{
		forge.HeaderGitHubEvent: event, forge.HeaderHubSignature: "sha256=" + sign(secret, body),
	}}
}

// forgejoDelivery has the headers that Forgejo sends, GitHub's and Gitea's
// too.
func forgejoDelivery(event, secret string, body []byte) forge.Delivery {
	return forge.Delivery{ContentType: "application/json", Body: body, Headers: map[string]string{
		forge.HeaderForgejoEvent: event, forge.HeaderGiteaEvent: event, forge.HeaderGitHubEvent: event,
		forge.HeaderForgejoSig: sign(secret, body), forge.HeaderHubSignature: "sha256=" + sign(secret, body),
	}}
}

func (e *env) receive(id string, d forge.Delivery) string {
	e.t.Helper()
	out, err := e.s.Receive(context.Background(), id, d)
	if err != nil {
		e.t.Fatalf("receive %s: %v", d.Headers[forge.HeaderGitHubEvent], err)
	}
	return out
}

type recorded struct {
	Event string          `json:"event"`
	Body  json.RawMessage `json:"body"`
}

func forgejoRun(t *testing.T, name string) []recorded {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "forgejo", name+".json")) //nolint:gosec // G304: a test's file.
	if err != nil {
		t.Fatal(err)
	}
	var out []recorded
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func (e *env) runs(f cijobs.Filter) []cijobs.Run {
	e.t.Helper()
	runs, err := e.s.Runs(e.ctx, e.project, f, "", 200)
	if err != nil {
		e.t.Fatal(err)
	}
	return runs
}

func (e *env) run() cijobs.Run {
	e.t.Helper()
	runs := e.runs(cijobs.Filter{})
	if len(runs) != 1 {
		e.t.Fatalf("%d runs, want 1", len(runs))
	}
	return runs[0]
}

func (e *env) jobs(runID string) []cijobs.Job {
	e.t.Helper()
	jobs, err := e.s.Jobs(e.ctx, e.project, runID, cijobs.JobKey{}, 200)
	if err != nil {
		e.t.Fatal(err)
	}
	return jobs
}

func state(j cijobs.Job) string {
	s := fmt.Sprintf("%s#%d %s", j.Name, j.Attempt, j.Status)
	if j.Result != "" {
		s += " " + j.Result
	}
	if j.Superseded {
		s += " superseded"
	}
	return s
}

func states(jobs []cijobs.Job) []string {
	out := make([]string, len(jobs))
	for i, j := range jobs {
		out[i] = state(j)
	}
	slices.Sort(out)
	return out
}

var forgejoEnds = map[string]struct {
	run  string
	jobs []string
}{
	"matrix_and_rerun": {"acme/shop ci.yml main push #2 completed success 5/5", []string{
		"deploy#1 completed success superseded", "deploy#2 completed success", "lint#1 completed success superseded",
		"lint#2 completed success", "test a#1 completed success superseded", "test a#2 completed success",
		"test b#1 completed success superseded", "test b#2 completed success", "test c#1 completed success superseded",
		"test c#2 completed success",
	}},
	// The third attempt reran the job that failed, and the one that needs it.
	// The other one's second waits for a runner that doesn't exist.
	"failure_and_reruns": {"acme/shop flaky.yml main push #3 running  2/3", []string{
		"after#1 completed skipped superseded", "after#2 completed skipped superseded", "after#3 completed skipped",
		"fail#1 completed failure superseded", "fail#2 completed failure superseded", "fail#3 completed failure",
		"nobody#1 completed skipped superseded", "nobody#2 waiting",
	}},
	"cancelled": {"acme/shop slow.yml main workflow_dispatch #1 completed cancelled 2/2", []string{
		"slow#1 completed cancelled", "waiting#1 completed cancelled",
	}},
	"pull_request": {"acme/shop pr.yml #1 pull_request #1 completed success 1/1", []string{
		"check <script>alert(1)</script>#1 completed success",
	}},
}

func summary(r cijobs.Run) string {
	return fmt.Sprintf("%s %s %s %s #%d %s %s %d/%d", r.Repository, r.Workflow, r.Branch, r.Event, r.Attempt, r.Status, r.Result,
		r.JobsDone, r.JobsTotal)
}

// Forgejo's own deliveries, as it sent them, each twice, and in any order,
// come to the same run and jobs.
func TestForgejoDeliveries(t *testing.T) {
	for name, want := range forgejoEnds {
		for _, order := range []string{"as sent", "twice", "shuffled 1", "shuffled 2", "backwards"} {
			t.Run(name+"/"+order, func(t *testing.T) {
				e := newEnv(t)
				c, secret := e.connect(forge.Forgejo, "https://forgejo.example.com/")
				list := forgejoRun(t, name)
				switch order {
				case "twice":
					list = append(list, list...)
				case "backwards":
					slices.Reverse(list)
				case "shuffled 1", "shuffled 2":
					r := rand.New(rand.NewPCG(uint64(len(order)), uint64(order[len(order)-1]))) //nolint:gosec // G404: an order, no secret.
					r.Shuffle(len(list), func(i, j int) { list[i], list[j] = list[j], list[i] })
				}
				for _, d := range list {
					e.now = e.now.Add(time.Second)
					want := cijobs.Ignored
					if strings.HasPrefix(d.Event, "workflow_job_") {
						want = cijobs.Accepted
					}
					if got := e.receive(c.ID, forgejoDelivery(d.Event, secret, d.Body)); got != want {
						t.Fatalf("%s: %s, want %s", d.Event, got, want)
					}
				}
				run := e.run()
				if got := summary(run); got != want.run {
					t.Errorf("run %q, want %q", got, want.run)
				}
				if got := states(e.jobs(run.ID)); !slices.Equal(got, want.jobs) {
					t.Errorf("jobs\n%q, want\n%q", got, want.jobs)
				}
				if run.URL == "" || !strings.HasPrefix(run.URL, "https://forgejo.example.com/acme/shop/actions/runs/") || !run.TimesApproximate {
					t.Errorf("run %+v", run)
				}
				for _, j := range e.jobs(run.ID) {
					if j.Runner != "" || len(j.Steps) != 0 || !j.TimesApproximate || len(j.Labels) == 0 ||
						!j.StartedAt.IsZero() && !j.EndedAt.IsZero() && j.EndedAt.Before(j.StartedAt) {
						t.Errorf("job %+v", j)
					}
				}
			})
		}
	}
}

// A run's states as its deliveries come, one after the other.
func TestForgejoLive(t *testing.T) {
	e := newEnv(t)
	c, secret := e.connect(forge.Forgejo, "https://forgejo.example.com")
	var got []string
	for i, d := range forgejoRun(t, "matrix_and_rerun") {
		e.now = e.now.Add(time.Second)
		if e.receive(c.ID, forgejoDelivery(d.Event, secret, d.Body)) == cijobs.Ignored {
			continue
		}
		r := e.run()
		s := fmt.Sprintf("#%d %s %s", r.Attempt, r.Status, r.Result)
		if len(got) == 0 || got[len(got)-1] != s {
			got = append(got, s)
		}
		if i < 6 && r.JobsTotal != i {
			t.Errorf("after %d deliveries, %d jobs", i+1, r.JobsTotal)
		}
	}
	// Its first job done, the run waits for a runner again as the forge
	// has it, but it goes on.
	if want := []string{"#1 waiting ", "#1 running ", "#1 completed success", "#2 waiting ", "#2 running ", "#2 completed success"}; !slices.Equal(got, want) {
		t.Errorf("states %q, want %q", got, want)
	}
	r := e.run()
	if r.StartedAt.IsZero() || r.EndedAt.Sub(r.StartedAt) <= 0 || r.EndedAt.Sub(r.StartedAt) > time.Minute {
		t.Errorf("the second attempt's times: %v to %v", r.StartedAt, r.EndedAt)
	}
	if n := len(e.pub.runs); n == 0 || summary(e.pub.runs[n-1]) != summary(r) {
		t.Errorf("published %d, the last %+v", n, e.pub.runs[max(n-1, 0)])
	}
}

func example(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "github", name+".json")) //nolint:gosec // G304: a test's file.
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// GitHub's published examples of one job, queued to completed.
func TestGitHubExamples(t *testing.T) {
	e := newEnv(t)
	c, secret := e.connect(forge.GitHub, "")
	if c.ForgeURL != "https://github.com" || c.Name != "GitHub" {
		t.Errorf("connection %+v", c)
	}
	if got := e.receive(c.ID, githubDelivery("ping", secret, example(t, "ping_with-organization"))); got != cijobs.Ignored {
		t.Errorf("ping: %s", got)
	}
	if c, err := e.s.Connection(e.ctx, e.project, c.ID); err != nil || c.LastEvent != "ping" || !c.LastDeliveryAt.Equal(e.now) || !c.LastJobAt.IsZero() {
		t.Errorf("after the ping: %+v, %v", c, err)
	}
	for _, step := range []struct{ example, run, job, runner string }{
		{"workflow_job_queued", "waiting  0/1", "waiting", ""},
		{"workflow_job_in_progress", "running  0/1", "running", "GitHub Actions 5"},
		{"workflow_job_completed.success.with-organization", "completed success 1/1", "completed success", "GitHub Actions 5"},
		// Late: nothing goes back.
		{"workflow_job_in_progress", "completed success 1/1", "completed success", "GitHub Actions 5"},
		{"workflow_job_completed.failure.with-organization", "completed success 1/1", "completed success", "GitHub Actions 5"},
	} {
		// The examples are of three jobs with one ID.
		if got := e.receive(c.ID, githubDelivery("workflow_job", secret, example(t, step.example))); got != cijobs.Accepted {
			t.Fatalf("%s: %s", step.example, got)
		}
		r := e.run()
		if got, want := summary(r), "Codertocat/Hello-World CodeQL main  #1 "+step.run; got != want {
			t.Errorf("%s: run %q, want %q", step.example, got, want)
		}
		j := e.jobs(r.ID)[0]
		if !strings.HasSuffix(state(j), "#1 "+step.job) || j.Runner != step.runner || j.TimesApproximate || !slices.Equal(j.Labels, []string{"ubuntu-latest"}) {
			t.Errorf("%s: job %+v", step.example, j)
		}
	}
	r := e.run()
	j := e.jobs(r.ID)[0]
	if len(j.Steps) == 0 || j.Steps[0].Name != "Set up job" || j.Steps[0].Result != cijobs.Success || j.Steps[0].EndedAt.IsZero() {
		t.Errorf("steps %+v", j.Steps)
	}
	if r.URL != "https://github.com/Codertocat/Hello-World/actions/runs/2202229078" || r.TimesApproximate {
		t.Errorf("run %+v", r)
	}
	// A job that waits for an approval is on no runner.
	e.receive(c.ID, githubDelivery("workflow_job", secret, example(t, "workflow_job_waiting")))
	r = e.runs(cijobs.Filter{Repository: "LINEVILLE"})[0]
	if j := e.jobs(r.ID)[0]; j.Status != cijobs.Blocked || j.Runner != "" || !j.StartedAt.IsZero() || j.QueuedAt.IsZero() ||
		!slices.Equal(j.Labels, []string{"self-hosted", "k8s"}) || r.Status != cijobs.Waiting {
		t.Errorf("waiting: %+v in %+v", j, r)
	}
	// A run's event says what started it, and names its workflow by its file.
	e.receive(c.ID, githubDelivery("workflow_run", secret, example(t, "workflow_run_requested")))
	e.receive(c.ID, githubDelivery("workflow_run", secret, example(t, "workflow_run_completed")))
	e.receive(c.ID, githubDelivery("workflow_run", secret, example(t, "workflow_run_requested.with-conclusion")))
	if got, want := summary(e.runs(cijobs.Filter{Repository: "octo-org"})[0]), "octo-org/octo-repo test.yml master repository_dispatch #1 completed success 0/0"; got != want {
		t.Errorf("run %q, want %q", got, want)
	}
}

// githubJob is a workflow_job's payload, made as the examples are.
func githubJob(run, id, attempt int, name, status, conclusion string) []byte {
	job := map[string]any{
		"id": id, "run_id": run, "run_attempt": attempt, "workflow_name": "CI", "head_branch": "main", "name": name,
		"status": status, "conclusion": nil, "labels": []string{"self-hosted"}, "created_at": "2026-12-30T14:00:00Z",
		"started_at": "2026-12-30T14:00:05Z", "completed_at": nil, "steps": []any{},
		"html_url": fmt.Sprintf("https://github.com/acme/shop/actions/runs/%d/job/%d", run, id),
	}
	if status != "queued" {
		job["runner_id"], job["runner_name"] = 7, "runner-7"
	}
	if status == "completed" {
		job["conclusion"], job["completed_at"] = conclusion, "2026-12-30T14:01:05Z"
	}
	return mustJSON(map[string]any{"action": status, "workflow_job": job,
		"repository": map[string]any{"full_name": "acme/shop", "html_url": "https://github.com/acme/shop"}})
}

func githubRun(run, attempt int, status, conclusion string) []byte {
	return mustJSON(map[string]any{"action": status, "workflow_run": map[string]any{
		"id": run, "name": "CI", "head_branch": "main", "event": "push", "run_attempt": attempt, "status": status, "conclusion": conclusion,
		"updated_at": "2026-12-30T14:09:00Z", "html_url": fmt.Sprintf("https://github.com/acme/shop/actions/runs/%d", run),
	}, "repository": map[string]any{"full_name": "acme/shop", "html_url": "https://github.com/acme/shop"}})
}

func mustJSON(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}

// GitHub tells of a job that needs others once they have ended: with the
// run's own events, the run goes on between them. A rerun of the failed
// jobs keeps the others' results.
func TestGitHubRun(t *testing.T) {
	e := newEnv(t)
	c, secret := e.connect(forge.GitHub, "")
	for i, d := range []struct {
		event string
		body  []byte
		want  string
	}{
		{"workflow_job", githubJob(1, 10, 1, "lint", "queued", ""), " #1 waiting  0/1"},
		{"workflow_run", githubRun(1, 1, "in_progress", ""), "push #1 running  0/1"},
		{"workflow_job", githubJob(1, 10, 1, "lint", "in_progress", ""), "push #1 running  0/1"},
		{"workflow_job", githubJob(1, 10, 1, "lint", "completed", "success"), "push #1 running  1/1"},
		{"workflow_job", githubJob(1, 11, 1, "test", "queued", ""), "push #1 running  1/2"},
		{"workflow_job", githubJob(1, 11, 1, "test", "completed", "failure"), "push #1 running  2/2"},
		{"workflow_run", githubRun(1, 1, "completed", "failure"), "push #1 completed failure 2/2"},
		{"workflow_job", githubJob(1, 21, 2, "test", "queued", ""), "push #2 waiting  1/2"},
		{"workflow_run", githubRun(1, 1, "completed", "failure"), "push #2 waiting  1/2"},
		{"workflow_run", githubRun(1, 2, "in_progress", ""), "push #2 running  1/2"},
		{"workflow_job", githubJob(1, 21, 2, "test", "completed", "timed_out"), "push #2 running  2/2"},
		// The workflow lets this job fail.
		{"workflow_run", githubRun(1, 2, "completed", "success"), "push #2 completed success 2/2"},
	} {
		e.receive(c.ID, githubDelivery(d.event, secret, d.body))
		if got, want := summary(e.run()), "acme/shop CI main "+d.want; got != want {
			t.Fatalf("delivery %d: %q, want %q", i, got, want)
		}
	}
	r := e.run()
	if got, want := states(e.jobs(r.ID)), []string{"lint#1 completed success", "test#1 completed failure superseded", "test#2 completed timed_out"}; !slices.Equal(got, want) {
		t.Errorf("jobs %q, want %q", got, want)
	}
	if got := r.EndedAt.Sub(r.StartedAt); got != time.Minute || r.TimesApproximate {
		t.Errorf("the run took %v", got)
	}
	// Jobs come a page at a time, the superseded ones last.
	var names []string
	for after := (cijobs.JobKey{}); ; {
		page, err := e.s.Jobs(e.ctx, e.project, r.ID, after, 1)
		if err != nil {
			t.Fatal(err)
		}
		if len(page) == 0 {
			break
		}
		names = append(names, state(page[0]))
		after = cijobs.JobKey{Superseded: page[0].Superseded, ID: page[0].ID}
	}
	if want := []string{"lint#1 completed success", "test#2 completed timed_out", "test#1 completed failure superseded"}; !slices.Equal(names, want) {
		t.Errorf("pages %q, want %q", names, want)
	}
}

// refusal returns the code of the error with which the delivery is refused.
func (e *env) refusal(id string, d forge.Delivery) *apperr.Error {
	e.t.Helper()
	_, err := e.s.Receive(context.Background(), id, d)
	ae, ok := errors.AsType[*apperr.Error](err)
	if !ok {
		e.t.Fatalf("receive: %v, want a refusal", err)
	}
	return ae
}

func TestRefusals(t *testing.T) {
	e := newEnv(t)
	gh, secret := e.connect(forge.GitHub, "")
	fj, fjSecret := e.connect(forge.Forgejo, "https://forgejo.example.com")
	body := githubJob(1, 10, 1, "lint", "queued", "")
	unsigned := githubDelivery("workflow_job", secret, body)
	delete(unsigned.Headers, forge.HeaderHubSignature)
	changed := githubDelivery("workflow_job", secret, body)
	changed.Body = githubJob(1, 10, 1, "evil", "queued", "")
	gitlab := forge.Delivery{ContentType: "application/json", Body: body, Headers: map[string]string{
		forge.HeaderGitLabEvent: "Job Hook", forge.HeaderGitLabToken: secret,
	}}
	form := forge.Delivery{ContentType: "application/x-www-form-urlencoded", Body: []byte("payload=" + url.QueryEscape(string(body)))}
	form.Headers = map[string]string{forge.HeaderGitHubEvent: "workflow_job", forge.HeaderHubSignature: "sha256=" + sign(secret, form.Body)}
	const missing = "01951c2e-7a8b-7c3d-9e4f-5a6b7c8d9e0f"
	problem := func(id string) string {
		c, err := e.s.Connection(e.ctx, e.project, id)
		if err != nil {
			t.Fatal(err)
		}
		return c.LastProblem
	}
	for _, tt := range []struct {
		name, id string
		d        forge.Delivery
		code     string
		problem  string
	}{
		{"unknown connection", missing, githubDelivery("workflow_job", secret, body), "bad_signature", ""},
		{"no signature", gh.ID, unsigned, "bad_signature", cijobs.ProblemMissingSignature},
		{"another secret", gh.ID, githubDelivery("workflow_job", fjSecret, body), "bad_signature", cijobs.ProblemBadSignature},
		{"another body", gh.ID, changed, "bad_signature", cijobs.ProblemBadSignature},
		{"a token in place of a signature", gh.ID, gitlab, "bad_signature", cijobs.ProblemMissingSignature},
		{"another forge", gh.ID, forgejoDelivery("workflow_job_running", secret, body), "wrong_forge", cijobs.ProblemWrongForge},
		{"another forge", fj.ID, githubDelivery("workflow_job", fjSecret, body), "wrong_forge", cijobs.ProblemWrongForge},
		{"not JSON", gh.ID, githubDelivery("workflow_job", secret, []byte("{")), "invalid_payload", cijobs.ProblemInvalidPayload},
		{"no job", gh.ID, githubDelivery("workflow_job", secret, []byte("{}")), "invalid_payload", cijobs.ProblemInvalidPayload},
		{"no job", fj.ID, forgejoDelivery("workflow_job_running", fjSecret, []byte("{}")), "invalid_payload", cijobs.ProblemInvalidPayload},
	} {
		got := e.refusal(tt.id, tt.d)
		if got.Code != tt.code {
			t.Errorf("%s: %s, want %s", tt.name, got.Code, tt.code)
		}
		if tt.code == "bad_signature" && !errors.Is(got, cijobs.ErrRefused) {
			t.Errorf("%s: %v isn't the answer to an unknown connection", tt.name, got)
		}
		if tt.problem != "" && problem(tt.id) != tt.problem {
			t.Errorf("%s: the connection's problem is %q, want %q", tt.name, problem(tt.id), tt.problem)
		}
	}
	if runs := e.runs(cijobs.Filter{}); len(runs) != 0 {
		t.Errorf("refused deliveries made %d runs", len(runs))
	}
	// A form is read too, which is GitHub's default.
	if got := e.receive(gh.ID, form); got != cijobs.Accepted {
		t.Errorf("a form: %s", got)
	}
	if s := e.log.String(); s != "" {
		t.Errorf("logged %q", s)
	}
	// With a new secret, the old one's deliveries are refused, and the new
	// one's accepted.
	_, renewed, err := e.s.ReplaceSecret(e.ctx, e.project, gh.ID)
	if err != nil || renewed == secret {
		t.Fatalf("replace the secret: %v", err)
	}
	if problem(gh.ID) != "" {
		t.Error("a new secret keeps the old one's problem")
	}
	if got := e.refusal(gh.ID, githubDelivery("workflow_job", secret, body)); got.Code != "bad_signature" {
		t.Errorf("the old secret: %v", got)
	}
	e.receive(gh.ID, githubDelivery("workflow_job", renewed, body))
}

func TestDeliveryLimit(t *testing.T) {
	limit := cijobs.DeliveryLimit
	cijobs.DeliveryLimit.Count = 3
	defer func() { cijobs.DeliveryLimit = limit }()
	e := newEnv(t)
	c, secret := e.connect(forge.GitHub, "")
	// The ones that the forge didn't sign don't use it up.
	for range 10 {
		_ = e.refusal(c.ID, githubDelivery("ping", "wrong", []byte("{}")))
	}
	for range 3 {
		e.receive(c.ID, githubDelivery("ping", secret, []byte("{}")))
	}
	if got := e.refusal(c.ID, githubDelivery("ping", secret, []byte("{}"))); got.Code != "rate_limited" || got.RetryAfter <= 0 {
		t.Errorf("the fourth: %+v", got)
	}
}

// What comes from a forge is bounded, and links go only to the forge.
func TestUntrustedText(t *testing.T) {
	const forgeURL = "https://git.example.com/forge"
	for raw, ok := range map[string]bool{
		"https://git.example.com/forge/acme/shop/actions/runs/1": true,
		"http://git.example.com/forge/acme":                      true,
		"https://GIT.example.com/forge/acme":                     true,
		"https://git.example.com/forge":                          true,
		"https://git.example.com/forged/acme":                    false,
		"https://git.example.com/other":                          false,
		"https://git.example.com/forge/../other":                 false,
		"https://git.example.com/forge/%2e%2e/other":             false,
		"https://git.example.com:8443/forge/acme":                false,
		"https://git.example.com.evil.example/forge/acme":        false,
		"https://git.example.com@evil.example/forge/acme":        false,
		"https://user@git.example.com/forge/acme":                false,
		"javascript:alert(1)//git.example.com/forge":             false,
		"//git.example.com/forge/acme":                           false,
		"/forge/acme":                                            false, "": false,
		"https://git.example.com/forge/" + strings.Repeat("a", 2048): false,
	} {
		if got := cijobs.Link(raw, forgeURL); (got != "") != ok {
			t.Errorf("link %.80q: %q, want ok=%v", raw, got, ok)
		}
	}
	if got := cijobs.Text(" a\x1b[31mb\u202ec\nd\x00 ", 20); got != "a [31mb c d" {
		t.Errorf("text %q", got)
	}
	if got := cijobs.Text(strings.Repeat("ž", 300), 255); len([]rune(got)) != 255 || !strings.HasSuffix(got, "…") {
		t.Errorf("text of %d characters", len([]rune(got)))
	}

	e := newEnv(t)
	c, secret := e.connect(forge.GitHub, "")
	long := strings.Repeat("x", 100_000)
	labels, steps := make([]string, 1000), make([]map[string]any, 5000)
	for i := range labels {
		labels[i] = long[:200]
	}
	for i := range steps {
		steps[i] = map[string]any{"number": i, "name": long[:300], "status": "completed", "conclusion": "success"}
	}
	e.receive(c.ID, githubDelivery("workflow_job", secret, mustJSON(map[string]any{
		"workflow_job": map[string]any{"id": 1, "run_id": 1, "name": long, "workflow_name": long, "head_branch": long, "labels": labels,
			"steps": steps, "runner_id": 1, "runner_name": long, "status": "completed", "conclusion": "a new one",
			"started_at": "0001-01-01T00:00:00Z", "html_url": "https://evil.example/x"},
		"repository": map[string]any{"full_name": long, "html_url": "javascript:alert(1)"},
	})))
	r := e.run()
	j := e.jobs(r.ID)[0]
	if len(j.Labels) != 50 || len(j.Steps) != 200 || j.URL != "" || r.URL != "" || j.Result != cijobs.Other || !j.StartedAt.IsZero() ||
		len([]rune(j.Name)) != 255 || len([]rune(r.Repository)) != 255 {
		t.Errorf("job %.300v in %.300v", j, r)
	}
}

// A run whose end never comes is unknown after a day, until something does,
// and is deleted after 30.
func TestLostAndOldRuns(t *testing.T) {
	e := newEnv(t)
	c, secret := e.connect(forge.GitHub, "")
	e.receive(c.ID, githubDelivery("workflow_job", secret, githubJob(1, 10, 1, "lint", "in_progress", "")))
	e.receive(c.ID, githubDelivery("workflow_job", secret, githubJob(2, 20, 1, "lint", "completed", "success")))
	sweep := func(want int) {
		t.Helper()
		if n, err := e.s.Sweep(t.Context()); err != nil || n != want {
			t.Fatalf("swept %d, %v, want %d", n, err, want)
		}
	}
	e.now = e.now.Add(cijobs.LostAfter - time.Minute)
	sweep(0)
	e.now = e.now.Add(2 * time.Minute)
	published := len(e.pub.runs)
	sweep(1)
	sweep(0)
	if len(e.pub.runs) != published+1 || e.pub.runs[published].Status != cijobs.Unknown {
		t.Errorf("published %+v", e.pub.runs[published:])
	}
	lost := e.runs(cijobs.Filter{Status: cijobs.Unknown})
	if len(lost) != 1 || lost[0].JobsDone != 0 || e.jobs(lost[0].ID)[0].Status != cijobs.Unknown {
		t.Fatalf("lost %+v", lost)
	}
	e.receive(c.ID, githubDelivery("workflow_job", secret, githubJob(1, 10, 1, "lint", "completed", "failure")))
	if r, err := e.s.Run(e.ctx, e.project, lost[0].ID); err != nil || r.Status != cijobs.Completed || r.Result != cijobs.Failure {
		t.Errorf("after its end came: %+v, %v", r, err)
	}
	prune := func(want int64) {
		t.Helper()
		if n, err := e.s.Prune(t.Context()); err != nil || n != want {
			t.Fatalf("deleted %d, %v, want %d", n, err, want)
		}
	}
	e.now = e.now.Add(cijobs.Retention - time.Hour)
	prune(1)
	e.now = e.now.Add(2 * time.Hour)
	prune(1)
	if n := len(e.runs(cijobs.Filter{})); n != 0 {
		t.Errorf("%d runs are left", n)
	}
	if _, err := e.s.Jobs(e.ctx, e.project, lost[0].ID, cijobs.JobKey{}, 10); !errors.Is(err, cijobs.ErrRunNotFound) {
		t.Errorf("the jobs of a deleted run: %v", err)
	}
}

// Everything is the project's own, and changing a connection needs
// git_bindings.manage.
func TestConnections(t *testing.T) {
	e := newEnv(t)
	c, secret := e.connect(forge.GitHub, "")
	if len(secret) != 64 || e.s.WebhookURL(c.ID) != "https://mylab.example.com/api/v1/ci-jobs/hooks/"+c.ID {
		t.Errorf("secret of %d characters, %s", len(secret), e.s.WebhookURL(c.ID))
	}
	e.receive(c.ID, githubDelivery("workflow_job", secret, githubJob(1, 10, 1, "lint", "queued", "")))
	run := e.run()

	code := func(err error) string {
		if ae, ok := errors.AsType[*apperr.Error](err); ok {
			return ae.Code
		}
		return fmt.Sprint(err)
	}
	for _, tt := range []struct {
		nc   cijobs.NewConnection
		code string
	}{
		{cijobs.NewConnection{Forge: forge.GitHub}, "ci_connection_name_taken"},
		{cijobs.NewConnection{Forge: forge.Forgejo}, "validation_failed"},
		{cijobs.NewConnection{Forge: forge.GitLab, ForgeURL: "https://gitlab.example.com"}, "validation_failed"},
		{cijobs.NewConnection{Forge: forge.Forgejo, ForgeURL: "javascript:alert(1)"}, "validation_failed"},
		{cijobs.NewConnection{Forge: forge.Forgejo, ForgeURL: "https://a:b@forgejo.example.com"}, "validation_failed"}, //nolint:gosec // G101: an example.
		{cijobs.NewConnection{Forge: forge.GitHub, Name: "a\nb"}, "validation_failed"},
	} {
		if _, _, err := e.s.Connect(e.ctx, e.project, tt.nc); code(err) != tt.code {
			t.Errorf("connect %+v: %v, want %s", tt.nc, err, tt.code)
		}
	}
	name, forgeURL := "Work", "https://ghe.example.com/"
	if c, err := e.s.UpdateConnection(e.ctx, e.project, c.ID, cijobs.Update{Name: &name, ForgeURL: &forgeURL}); err != nil || c.Name != "Work" || c.ForgeURL != "https://ghe.example.com" {
		t.Errorf("update: %+v, %v", c, err)
	}

	// A viewer reads, and changes nothing.
	viewer, outsider := e.w.User(t), e.w.User(t)
	e.w.Bind(t, e.project, viewer, rbac.ViewerRole)
	other := e.w.ProjectOf(t, outsider, "bare-metal")
	as := testworld.As(t.Context(), viewer)
	if runs, err := e.s.Runs(as, e.project, cijobs.Filter{}, "", 10); err != nil || len(runs) != 1 {
		t.Errorf("a viewer's runs: %v, %v", runs, err)
	}
	if list, err := e.s.Connections(as, e.project, "", 10); err != nil || len(list) != 1 {
		t.Errorf("a viewer's connections: %v, %v", list, err)
	}
	_, _, connectErr := e.s.Connect(as, e.project, cijobs.NewConnection{Forge: forge.GitHub, Name: "x"})
	_, updateErr := e.s.UpdateConnection(as, e.project, c.ID, cijobs.Update{Name: &name})
	_, _, secretErr := e.s.ReplaceSecret(as, e.project, c.ID)
	for what, err := range map[string]error{"connect": connectErr, "update": updateErr, "replace the secret": secretErr,
		"disconnect": e.s.Disconnect(as, e.project, c.ID)} {
		if code(err) != "permission_denied" {
			t.Errorf("a viewer may %s: %v", what, err)
		}
	}
	// Another project has neither the connection nor its runs.
	as = testworld.As(t.Context(), outsider)
	if _, err := e.s.Run(as, other, run.ID); !errors.Is(err, cijobs.ErrRunNotFound) {
		t.Errorf("another project's run: %v", err)
	}
	if _, err := e.s.Connection(as, other, c.ID); !errors.Is(err, cijobs.ErrConnectionNotFound) {
		t.Errorf("another project's connection: %v", err)
	}
	if err := e.s.Disconnect(as, other, c.ID); !errors.Is(err, cijobs.ErrConnectionNotFound) {
		t.Errorf("delete another project's connection: %v", err)
	}
	if _, _, err := e.s.ReplaceSecret(as, other, c.ID); !errors.Is(err, cijobs.ErrConnectionNotFound) {
		t.Errorf("replace another project's secret: %v", err)
	}

	if _, _, err := e.s.ReplaceSecret(e.ctx, e.project, c.ID); err != nil {
		t.Fatal(err)
	}
	if err := e.s.Disconnect(e.ctx, e.project, c.ID); err != nil {
		t.Fatal(err)
	}
	if n := len(e.runs(cijobs.Filter{})); n != 0 {
		t.Errorf("%d runs outlive their connection", n)
	}
	list, err := e.w.Audit.List(t.Context(), audit.Filter{ProjectID: e.project, ActionPrefix: "ci_connection."}, "", 200)
	if err != nil {
		t.Fatal(err)
	}
	var actions []string
	for _, ev := range list {
		actions = append(actions, string(ev.Action))
		if b := mustJSON(ev.Details); bytes.Contains(b, []byte(secret)) {
			t.Errorf("%s has the secret", ev.Action)
		}
	}
	slices.Sort(actions)
	if want := []string{"ci_connection.created", "ci_connection.deleted", "ci_connection.secret_replaced", "ci_connection.updated"}; !slices.Equal(actions, want) {
		t.Errorf("audited %q, want %q", actions, want)
	}
}

// Deliveries that come at the same time make one run and one job each.
func TestConcurrentDeliveries(t *testing.T) {
	e := newEnv(t)
	c, secret := e.connect(forge.GitHub, "")
	var wg sync.WaitGroup
	for i := range 40 {
		wg.Go(func() {
			status, conclusion := []string{"queued", "in_progress", "completed", "completed"}[i%4], "success"
			if _, err := e.s.Receive(context.Background(), c.ID, githubDelivery("workflow_job", secret, githubJob(1, 10+i%5, 1, fmt.Sprint("job ", i%5), status, conclusion))); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if got := summary(e.run()); got != "acme/shop CI main  #1 completed success 5/5" {
		t.Errorf("run %q", got)
	}
}
