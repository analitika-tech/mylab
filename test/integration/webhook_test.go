package integration_test

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/analitika-tech/myLab/internal/master/api"
	"github.com/analitika-tech/myLab/internal/master/deployments"
	"github.com/analitika-tech/myLab/internal/master/deployments/deploymentsapi"
	"github.com/analitika-tech/myLab/internal/master/orchestrator"
	"github.com/analitika-tech/myLab/internal/master/projects"
	"github.com/analitika-tech/myLab/internal/master/registries"
	"github.com/analitika-tech/myLab/internal/master/servers"
	"github.com/analitika-tech/myLab/internal/master/stacks"
	"github.com/analitika-tech/myLab/internal/master/stacks/plan"
	"github.com/analitika-tech/myLab/internal/master/streams"
	"github.com/analitika-tech/myLab/internal/master/testworld"
	"github.com/analitika-tech/myLab/internal/master/variables"
	"github.com/analitika-tech/myLab/internal/master/webhooks"
	"github.com/analitika-tech/myLab/internal/master/webhooks/webhooksapi"
)

// webhookLab is a lab whose master serves the webhooks and the
// deployments, with the project's stack rec, and whose worker's engine
// replays the dev lab's recorded services, rec_web among them, as a
// manager's, with the fake docker CLI.
func webhookLab(t *testing.T) *lab {
	t.Helper()
	l := newLabWith(t, func(l *lab, a *api.API) {
		log := slog.New(slog.DiscardHandler)
		w := l.w
		prj := projects.New(w.DB, w.RBAC, w.Keyring, w.Audit)
		regs := registries.New(w.DB, w.RBAC, w.Keyring, w.Audit)
		vars := variables.New(w.DB, w.RBAC, w.Keyring, w.Audit, prj, regs, l.keys)
		st := stacks.New(w.DB, w.RBAC, prj, vars, w.Audit, log, stacks.Config{Retention: time.Hour})
		orcs := orchestrator.New(orchestrator.NewSwarm(l.gw, servers.New(w.DB, w.RBAC, l.keys, w.Audit), log))
		l.deploys = deployments.New(deployments.Deps{
			DB: w.DB, RBAC: w.RBAC, Projects: prj, Stacks: st, MaskSets: vars, Planner: plan.New(vars, regs, 0),
			Orchestrators: orcs, Audit: w.Audit, Publisher: deploymentsapi.NewPublisher(l.broker), Log: log,
		})
		deploys := l.deploys
		t.Cleanup(func() { _ = deploys.Stop(t.Context()) })
		deploymentsapi.RegisterDeployments(a, l.deploys, streams.New(l.sessions, w.RBAC, nil, log))
		webhooksapi.RegisterWebhooks(a, webhooks.New(webhooks.Deps{
			DB: w.DB, RBAC: w.RBAC, Projects: prj, Stacks: st, Orchestrators: orcs, Deployments: l.deploys,
			Audit: w.Audit, PublicURL: &url.URL{Scheme: "https", Host: "mylab.example.com"}, Log: log,
		}))
		if l.stackID == "" {
			fixtures(l, vars, regs, st)
			s, _, err := st.Create(testworld.As(t.Context(), l.owner), l.project, stacks.NewStack{Name: "rec",
				Content: "services:\n  web:\n    image: registry:5000/whoami:v1.12.0\n"})
			if err != nil {
				t.Fatal(err)
			}
			l.stackID = s.ID
		}
	})
	if err := l.engine.Replay("../../internal/worker/swarm/swarmtest/testdata/lab"); err != nil {
		t.Fatal(err)
	}
	// The registry has rec_web's image as it runs.
	l.engine.SetDigest("registry:5000/whoami:v1.12.0", "sha256:fb8458a97e9695115b0367e5ecf2a1a72de48b306acccccd01455b46334d2300")
	cli, _ := fakeCLI(t, script{Lines: []string{"rec_web", "verify: Service converged"}})
	l.cli = cli
	l.startWorker()
	l.waitFor(5*time.Second, "connected", connected)
	return l
}

// post sends a POST to the API without a credential, and returns the
// status and the body.
func (l *lab) post(path string, header http.Header, body []byte) (int, []byte) {
	l.t.Helper()
	req, err := http.NewRequestWithContext(l.t.Context(), http.MethodPost, "http://"+l.addr+"/api/v1"+path,
		bytes.NewReader(body))
	if err != nil {
		l.t.Fatal(err)
	}
	for k, v := range header {
		req.Header[k] = v
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		l.t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, b
}

// A webhook's URL, created through the API, refreshes its service without
// a credential: the worker updates it to the label's image, and the
// refresh is a deployment of the stack. The token is in
// the creation's answer only: not in the master's log, a trigger's
// included, nor in later answers.
func TestWebhookEndToEnd(t *testing.T) {
	l := webhookLab(t)
	base := "/projects/" + l.project + "/services/rec_web"
	code, body := l.call(http.MethodPost, "/services/rec_web/webhook/token", nil)
	var created webhooksapi.CreatedWebhook
	if err := json.Unmarshal(body, &created); code != http.StatusCreated || err != nil {
		t.Fatalf("the creation = %d %s", code, body)
	}
	tok := created.URL[strings.LastIndexByte(created.URL, '/')+1:]
	if !strings.HasPrefix(created.URL, "https://mylab.example.com/api/v1"+base+"/webhook/mlh_") {
		t.Fatalf("the URL is %s", created.URL)
	}

	// No credential, an empty body.
	code, body = l.post(base+"/webhook/"+tok, nil, nil)
	var res webhooksapi.TriggerResult
	if err := json.Unmarshal(body, &res); code != http.StatusAccepted || err != nil || res.Outcome != "started" ||
		res.DeploymentID == nil {
		t.Fatalf("the trigger = %d %s", code, body)
	}
	var d deploymentsapi.Deployment
	deadline := time.Now().Add(10 * time.Second)
	for d.FinishedAt == nil {
		if time.Now().After(deadline) {
			t.Fatalf("the refresh didn't finish: %+v", d)
		}
		time.Sleep(50 * time.Millisecond)
		_, b := l.call(http.MethodGet, "/deployments/"+*res.DeploymentID, nil)
		d = deploymentsapi.Deployment{}
		_ = json.Unmarshal(b, &d)
	}
	if d.Status != "succeeded" || d.Action != "refresh" || d.ServiceName == nil || *d.ServiceName != "rec_web" ||
		d.Trigger != "webhook" || d.CreatedBy != nil || d.RevisionNumber != nil {
		t.Errorf("the refresh is %+v", d)
	}
	_, out := l.call(http.MethodGet, "/deployments/"+*res.DeploymentID+"/output?format=text", nil)
	if !strings.Contains(string(out), "rec_web: unchanged: registry:5000/whoami:v1.12.0 still names sha256:fb8458a9") {
		t.Errorf("the output is %s", out)
	}

	// A Harbor-shaped push of another image is ignored, with both images;
	// GitHub's form-encoded ping too.
	harbor := []byte(`{"type":"PUSH_ARTIFACT","occur_at":1680501893,"operator":"admin","event_data":{"resources":[` +
		`{"tag":"latest","resource_url":"registry:5000/busybox:latest"}]}}`)
	code, body = l.post(base+"/webhook/"+tok, http.Header{"Content-Type": {"application/json"}}, harbor)
	if res = (webhooksapi.TriggerResult{}); json.Unmarshal(body, &res) != nil || code != http.StatusAccepted ||
		res.Outcome != "ignored" || res.Reason == nil || !strings.Contains(*res.Reason, "registry:5000/busybox:latest") {
		t.Errorf("Harbor's push of another image = %d %s", code, body)
	}
	code, body = l.post(base+"/webhook/"+tok, http.Header{"X-Github-Event": {"ping"},
		"Content-Type": {"application/x-www-form-urlencoded"}}, []byte("payload=%7B%22zen%22%3A%22x%22%7D"))
	if res = (webhooksapi.TriggerResult{}); json.Unmarshal(body, &res) != nil || code != http.StatusAccepted || res.Outcome != "ignored" {
		t.Errorf("GitHub's ping = %d %s", code, body)
	}

	// A body over 1 MiB is a 413; an mlh_ bearer token is a 401, even on
	// the trigger.
	if code, body := l.post(base+"/webhook/"+tok, nil, bytes.Repeat([]byte("x"), webhooksapi.MaxTriggerBytes+1)); code !=
		http.StatusRequestEntityTooLarge {
		t.Errorf("a body of 1 MiB and a byte = %d %s", code, body)
	}
	bearer := http.Header{"Authorization": {"Bearer " + tok}}
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+l.addr+"/api/v1/projects/"+l.project+
		"/stacks/"+l.stackID+"/deployments", nil)
	req.Header = bearer
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("an mlh_ bearer token = %d", resp.StatusCode)
	}
	if code, _ := l.post(base+"/webhook/"+tok, bearer, nil); code != http.StatusUnauthorized {
		t.Errorf("an mlh_ bearer token on the trigger = %d", code)
	}

	// Later answers don't hold it, nor does the master's log.
	_, got := l.call(http.MethodGet, "/services/rec_web/webhook", nil)
	_, list := l.call(http.MethodGet, "/webhooks", nil)
	for what, b := range map[string]string{"the webhook": string(got), "the list": string(list), "the output": string(out),
		"the log": l.apiLog.String()} {
		if strings.Contains(b, tok) || strings.Contains(b, tok[4:]) {
			t.Errorf("%s holds the token", what)
		}
	}
	if !strings.Contains(l.apiLog.String(), `"route":"/api/v1/projects/{project_id}/services/{service_name}/webhook/{token}"`) {
		t.Errorf("the log has no trigger's line: %s", l.apiLog.String())
	}
}
