package integration_test

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/analitika-tech/mylab/internal/master/api"
	"github.com/analitika-tech/mylab/internal/master/deployments"
	"github.com/analitika-tech/mylab/internal/master/deployments/deploymentsapi"
	"github.com/analitika-tech/mylab/internal/master/orchestrator"
	"github.com/analitika-tech/mylab/internal/master/projects"
	"github.com/analitika-tech/mylab/internal/master/projects/projectsapi"
	"github.com/analitika-tech/mylab/internal/master/registries"
	"github.com/analitika-tech/mylab/internal/master/servers"
	"github.com/analitika-tech/mylab/internal/master/stacks"
	"github.com/analitika-tech/mylab/internal/master/stacks/plan"
	"github.com/analitika-tech/mylab/internal/master/stacks/stacksapi"
	"github.com/analitika-tech/mylab/internal/master/streams"
	"github.com/analitika-tech/mylab/internal/master/testworld"
	"github.com/analitika-tech/mylab/internal/master/variables"
	"github.com/analitika-tech/mylab/internal/master/workers/workersapi"
	"github.com/analitika-tech/mylab/internal/platform/secret"
	"github.com/analitika-tech/mylab/internal/worker/swarm/swarmtest"
)

// The values that must never be stored, nor shown.
const (
	dbPassword       = "correct horse battery staple" //nolint:gosec // G101: a test's value.
	registryPassword = "registry-password-of-the-lab" //nolint:gosec // G101: a test's value.
)

// fakeDocker is the fake docker CLI's binary, which TestMain builds.
var fakeDocker string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "fakedocker")
	if err != nil {
		panic(err)
	}
	fakeDocker = filepath.Join(dir, "docker")
	//nolint:gosec,noctx // G204: go build of the fake, into the test's directory.
	if out, err := exec.Command("go", "build", "-o", fakeDocker, "../../internal/worker/swarm/testdata/fakedocker").CombinedOutput(); err != nil {
		panic(string(out))
	}
	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

// script is the fake docker's script.
type script struct {
	Version string   `json:"version"`
	Record  string   `json:"record"`
	Lines   []string `json:"lines"`
	Exit    int      `json:"exit"`
	Hang    bool     `json:"hang"`
}

// fakeCLI returns the path of a fake docker CLI that follows the script,
// and the directory where it records what it got.
func fakeCLI(t *testing.T, s script) (string, string) {
	t.Helper()
	bin, record := t.TempDir(), t.TempDir()
	data, err := os.ReadFile(fakeDocker) //nolint:gosec // G304: the fake that TestMain built.
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "docker"), data, 0o700); err != nil { //nolint:gosec // G306: an executable.
		t.Fatal(err)
	}
	s.Version, s.Record = "29.10.1", record
	raw, _ := json.Marshal(s)
	if err := os.WriteFile(filepath.Join(bin, "fake.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return filepath.Join(bin, "docker"), record
}

// stackFile is the file of the tests' stack.
const stackFile = `services:
  web:
    image: registry:5000/whoami:${TAG}
    configs: [app]
    secrets: [db_password]
configs:
  app:
    content: "greeting: hello\n"
secrets:
  db_password:
    environment: DB_PASSWORD
`

// deployLab is a lab whose master serves the stacks and their
// deployments, with a project that has the variables, the registry and the
// stack hello, and whose worker's engine is a swarm's manager, with the
// fake docker CLI.
func deployLab(t *testing.T, s script) (*lab, string, string) {
	t.Helper()
	l := newLabWith(t, func(l *lab, a *api.API) {
		log := slog.New(slog.DiscardHandler)
		w := l.w
		prj := projects.New(w.DB, w.RBAC, w.Keyring, w.Audit)
		regs := registries.New(w.DB, w.RBAC, w.Keyring, w.Audit)
		vars := variables.New(w.DB, w.RBAC, w.Keyring, w.Audit, prj, regs, l.keys)
		st := stacks.New(w.DB, w.RBAC, prj, vars, w.Audit, log, stacks.Config{Retention: time.Hour})
		l.deploys = deployments.New(deployments.Deps{
			DB: w.DB, RBAC: w.RBAC, Projects: prj, Stacks: st, MaskSets: vars, Planner: plan.New(vars, regs, 0),
			Orchestrators: orchestrator.New(orchestrator.NewSwarm(l.gw, servers.New(w.DB, w.RBAC, l.keys, w.Audit), log)),
			Audit:         w.Audit, Publisher: deploymentsapi.NewPublisher(l.broker), Log: log,
		})
		deploys := l.deploys
		t.Cleanup(func() { _ = deploys.Stop(t.Context()) })
		deploymentsapi.RegisterDeployments(a, l.deploys, streams.New(l.sessions, w.RBAC, nil, log))
		stacksapi.RegisterStacks(a, st, l.deploys)
		// labctl deploy reads the project's cluster type (K8S-06).
		projectsapi.RegisterProjects(a, prj)
		fixtures(l, vars, regs, st)
	})
	cli, record := fakeCLI(t, s)
	l.cli = cli
	l.engine.SetSwarm(swarmtest.Swarm{State: "active", NodeID: "node-1", ClusterID: "c1", ControlAvailable: true})
	l.startWorker()
	l.waitFor(5*time.Second, "connected", connected)
	return l, record, l.stackID
}

// fixtures creates, once, the project's variables, registry and stack.
func fixtures(l *lab, vars *variables.Service, regs *registries.Service, st *stacks.Service) {
	if l.stackID != "" {
		return
	}
	ctx := testworld.As(l.t.Context(), l.owner)
	for _, v := range []variables.NewVariable{
		{Name: "TAG", Value: secret.FromString("1.10")},
		{Name: "DB_PASSWORD", Secret: true, Value: secret.FromString(dbPassword)},
	} {
		if _, err := vars.Create(ctx, l.project, v); err != nil {
			l.t.Fatal(err)
		}
	}
	if _, err := regs.Create(ctx, l.project, registries.NewRegistry{
		Name: "lab", URL: "http://registry:5000", Username: "lab", Password: secret.FromString(registryPassword),
	}); err != nil {
		l.t.Fatal(err)
	}
	s, _, err := st.Create(ctx, l.project, stacks.NewStack{Name: "hello", Content: stackFile})
	if err != nil {
		l.t.Fatal(err)
	}
	l.stackID = s.ID
}

// call sends a request to the master's API as the project's owner, and
// returns the status and the body.
func (l *lab) call(method, path string, body any) (int, []byte) {
	l.t.Helper()
	resp := l.do(method, path, body)
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		l.t.Fatal(err)
	}
	return resp.StatusCode, b
}

func (l *lab) do(method, path string, body any) *http.Response {
	l.t.Helper()
	var r io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		r = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(l.t.Context(), method, "http://"+l.addr+"/api/v1/projects/"+l.project+path, r)
	if err != nil {
		l.t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+l.session)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		l.t.Fatal(err)
	}
	return resp
}

// deploy starts a deploy of the stack, and returns the deployment.
func (l *lab) deploy() deploymentsapi.Deployment {
	l.t.Helper()
	status, body := l.call(http.MethodPost, "/stacks/"+l.stackID+"/deployments", map[string]any{})
	var d deploymentsapi.Deployment
	if err := json.Unmarshal(body, &d); err != nil || status != http.StatusAccepted || d.Status != "queued" {
		l.t.Fatalf("POST deployments = %d, %s", status, body)
	}
	return d
}

// follow reads the deployment's output stream to its end, and returns the
// output events' text and the end's status.
func (l *lab) follow(id string) (string, string) {
	l.t.Helper()
	resp := l.do(http.MethodGet, "/deployments/"+id+"/output", nil)
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		l.t.Fatalf("GET output = %d", resp.StatusCode)
	}
	var text strings.Builder
	var name, status string
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 0, 1<<20), 1<<20)
	for sc.Scan() {
		line := sc.Text()
		switch {
		case strings.HasPrefix(line, "event: "):
			name = strings.TrimPrefix(line, "event: ")
		case strings.HasPrefix(line, "data: "):
			var d struct {
				Text   string `json:"text"`
				Status string `json:"status"`
			}
			if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &d); err != nil {
				l.t.Fatal(err)
			}
			switch name {
			case "output":
				text.WriteString(d.Text)
			case "end":
				status = d.Status
			}
		}
	}
	return text.String(), status
}

// get returns the deployment.
func (l *lab) get(id string) deploymentsapi.Deployment {
	l.t.Helper()
	status, body := l.call(http.MethodGet, "/deployments/"+id, nil)
	var d deploymentsapi.Deployment
	if err := json.Unmarshal(body, &d); err != nil || status != http.StatusOK {
		l.t.Fatalf("GET deployment = %d, %s", status, body)
	}
	return d
}

// A deploy goes through the API, the planner and the gateway to the
// manager's worker, which creates the objects and runs docker stack
// deploy; the stream's output is ?format=text's, masked, and the database
// never holds the secrets.
func TestDeployEndToEnd(t *testing.T) {
	l, record, _ := deployLab(t, script{Lines: []string{
		"Creating service hello_web", "the password is " + dbPassword, "signing in with " + registryPassword,
	}})
	d := l.deploy()
	text, status := l.follow(d.ID)
	if status != "succeeded" {
		t.Fatalf("the deployment ended %s, with %q", status, text)
	}
	_, plain := l.call(http.MethodGet, "/deployments/"+d.ID+"/output?format=text", nil)
	if string(plain) != text {
		t.Errorf("?format=text is %q, the stream's output %q", plain, text)
	}
	got := l.get(d.ID)
	if got.WorkerID == nil || *got.WorkerID != l.workerID || got.RevisionNumber == nil || *got.RevisionNumber != 1 ||
		got.StartedAt == nil || len(got.VariablesUsed) != 2 {
		t.Errorf("the deployment is %+v", got)
	}
	for _, want := range []string{"[mylab] deploying revision 1 of the stack hello\n", "[mylab] on the server vm-1",
		"Creating service hello_web\n", "the password is [masked:DB_PASSWORD]\n", "signing in with [masked:registry]\n"} {
		if !strings.Contains(text, want) {
			t.Errorf("the output doesn't have %q: %q", want, text)
		}
	}
	var stdin string
	b, err := os.ReadFile(filepath.Join(record, "stdin.json")) //nolint:gosec // G304: the fake's record.
	if err != nil || json.Unmarshal(b, &stdin) != nil || !strings.Contains(stdin, "external: true") ||
		strings.Contains(stdin, "environment: DB_PASSWORD") {
		t.Errorf("docker stack deploy got %q, %v", stdin, err)
	}
	configs, secrets := l.engine.Objects("config"), l.engine.Objects("secret")
	if len(configs) != 1 || !strings.HasPrefix(configs[0].Name, "hello_app_") || len(secrets) != 1 ||
		string(secrets[0].Data) != dbPassword || secrets[0].Labels["mylab.managed"] != "true" {
		t.Errorf("the engine has %+v and %+v", configs, secrets)
	}
	searchDB(t, l, dbPassword, registryPassword)
}

// searchDB fails the test when the database, every page of a backup of
// it, holds one of the secrets, in plain text.
func searchDB(t *testing.T, l *lab, secrets ...string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "backup.db")
	if err := l.w.DB.Backup(t.Context(), path); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(path) //nolint:gosec // G304: the test's own file.
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(b, []byte("Creating service hello_web")) {
		t.Fatalf("the backup of %d bytes doesn't hold the output", len(b))
	}
	for _, s := range secrets {
		if bytes.Contains(b, []byte(s)) {
			t.Errorf("the database holds the secret %q", s)
		}
	}
}

// A worker that stops during a deploy fails it with worker_disconnected,
// in its output's last line; without it, a deploy is a 503.
func TestWorkerStopsDuringDeploy(t *testing.T) {
	l, record, _ := deployLab(t, script{Lines: []string{"Creating service hello_web"}, Hang: true})
	d := l.deploy()
	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, err := os.Stat(filepath.Join(record, "pid.json")); err == nil && l.get(d.ID).Status == "running" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the deploy didn't start")
		}
		time.Sleep(20 * time.Millisecond)
	}
	l.stopWorker()
	text, status := l.follow(d.ID)
	if status != "failed" || !strings.Contains(text, "\n[mylab] failed: worker_disconnected: ") ||
		!strings.HasSuffix(text, "before trying again\n") {
		t.Errorf("the deployment ended %s, with %q", status, text)
	}
	l.waitFor(5*time.Second, "disconnected", func(w workersapi.Worker) bool { return !w.Connected })
	code, body := l.call(http.MethodPost, "/stacks/"+l.stackID+"/deployments", map[string]any{})
	if code != http.StatusServiceUnavailable || !strings.Contains(string(body), "cluster_unavailable") {
		t.Errorf("a deploy without the worker = %d, %s", code, body)
	}
}

// A removal through the API removes what has the stack's label, waiting
// while a network still has endpoints, and leaves an external network and
// an unlabelled secret; the stack may then be deleted, which it may not
// before.
func TestUndeployEndToEnd(t *testing.T) {
	l, _, _ := deployLab(t, script{Lines: []string{"Creating service hello_web"}})
	d := l.deploy()
	if _, status := l.follow(d.ID); status != "succeeded" {
		t.Fatalf("the deploy ended %s", status)
	}
	// What docker stack deploy created, which the fake doesn't.
	hello := map[string]string{"com.docker.stack.namespace": "hello"}
	l.engine.AddObject(swarmtest.Object{Kind: "service", Name: "hello_web", Labels: hello})
	l.engine.AddObject(swarmtest.Object{Kind: "network", Name: "hello_default", Labels: hello})
	l.engine.AddObject(swarmtest.Object{Kind: "network", Name: "proxy"})
	l.engine.AddObject(swarmtest.Object{Kind: "secret", Name: "shared_tls"})
	l.engine.FailRemovals("hello_default", 3)

	if code, _ := l.call(http.MethodDelete, "/stacks/"+l.stackID, nil); code != http.StatusConflict {
		t.Errorf("deleting the deployed stack = %d", code)
	}
	code, body := l.call(http.MethodPost, "/stacks/"+l.stackID+"/undeploy", map[string]any{"confirm": "hullo"})
	if code != http.StatusUnprocessableEntity || !strings.Contains(string(body), "confirmation_mismatch") {
		t.Errorf("a wrong confirmation = %d, %s", code, body)
	}
	code, body = l.call(http.MethodPost, "/stacks/"+l.stackID+"/undeploy", map[string]any{"confirm": "hello"})
	var r deploymentsapi.Deployment
	if err := json.Unmarshal(body, &r); err != nil || code != http.StatusAccepted || r.Action != "remove" ||
		r.RevisionNumber != nil || r.TimeoutSeconds != 300 {
		t.Fatalf("POST undeploy = %d, %s", code, body)
	}
	text, status := l.follow(r.ID)
	if status != "succeeded" || !strings.Contains(text, "Waiting for the network hello_default to be free") ||
		!strings.Contains(text, "Removed the stack hello: volumes stay") {
		t.Errorf("the removal ended %s, with %q", status, text)
	}
	for kind, want := range map[string]string{"service": "", "network": "proxy", "config": "", "secret": "shared_tls"} {
		var got []string
		for _, o := range l.engine.Objects(kind) {
			got = append(got, o.Name)
		}
		if strings.Join(got, ",") != want {
			t.Errorf("the %ss left are %v, want %q", kind, got, want)
		}
	}
	if code, body := l.call(http.MethodDelete, "/stacks/"+l.stackID, nil); code != http.StatusNoContent {
		t.Errorf("deleting the removed stack = %d, %s", code, body)
	}
}
