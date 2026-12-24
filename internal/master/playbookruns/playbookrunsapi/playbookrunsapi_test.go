package playbookrunsapi_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/analitika-tech/myLab/internal/master/api"
	"github.com/analitika-tech/myLab/internal/master/auth"
	"github.com/analitika-tech/myLab/internal/master/builtins"
	"github.com/analitika-tech/myLab/internal/master/events"
	"github.com/analitika-tech/myLab/internal/master/events/eventsapi"
	"github.com/analitika-tech/myLab/internal/master/idempotency"
	"github.com/analitika-tech/myLab/internal/master/output"
	"github.com/analitika-tech/myLab/internal/master/password"
	"github.com/analitika-tech/myLab/internal/master/platformplaybooks"
	"github.com/analitika-tech/myLab/internal/master/playbookruns"
	"github.com/analitika-tech/myLab/internal/master/playbookruns/playbookrunsapi"
	"github.com/analitika-tech/myLab/internal/master/playbooks"
	"github.com/analitika-tech/myLab/internal/master/projects"
	"github.com/analitika-tech/myLab/internal/master/rbac"
	"github.com/analitika-tech/myLab/internal/master/registries"
	"github.com/analitika-tech/myLab/internal/master/runner"
	"github.com/analitika-tech/myLab/internal/master/servers"
	"github.com/analitika-tech/myLab/internal/master/servers/sshtest"
	"github.com/analitika-tech/myLab/internal/master/sshkeys"
	"github.com/analitika-tech/myLab/internal/master/store/queries"
	"github.com/analitika-tech/myLab/internal/master/streams"
	"github.com/analitika-tech/myLab/internal/master/testworld"
	"github.com/analitika-tech/myLab/internal/master/token"
	"github.com/analitika-tech/myLab/internal/master/variables"
	"github.com/analitika-tech/myLab/internal/platform/secret"
)

// The origin that the tests allow.
const testOrigin = "https://lab.example.com"

// executor is the runner of the tests: each run waits until the test ends
// it, or until it's cancelled.
type executor struct {
	runs chan *run
}

// run is a run that the executor executes: the test writes its output, and
// ends it with an exit code.
type run struct {
	out  io.Writer
	exit chan int
	done chan struct{}
}

func (e *executor) Check() error { return nil }

func (e *executor) Run(ctx context.Context, job runner.Job, out io.Writer) runner.Result {
	r := &run{out: out, exit: make(chan int, 1), done: make(chan struct{})}
	defer close(r.done)
	job.Started()
	e.runs <- r
	select {
	case code := <-r.exit:
		return runner.Result{ExitCode: code}
	case <-ctx.Done():
		return runner.Result{ExitCode: -1, Cancelled: true}
	}
}

// server is the API of the runs, and of the events, on an HTTP server, with
// a project that has a server, the playbook ping and a secret variable,
// whose owner calls the API.
type server struct {
	*httptest.Server
	t    *testing.T
	w    *testworld.World
	runs *playbookruns.Service
	exec *executor
	// platform are the platform playbooks.
	platform *platformplaybooks.Service
	// tok is the owner's session token, p the project's ID, and pb the
	// playbook's.
	tok, p, pb string
}

// ping is the tests' playbook.
const ping = "- hosts: all\n  tasks:\n    - ansible.builtin.ping:\n"

// dbPassword is the value of the secret variable DB_PASSWORD.
const dbPassword = "correct-horse-battery"

func newServer(t *testing.T) *server {
	t.Helper()
	w := testworld.New(t)
	log := slog.New(slog.DiscardHandler)
	sessions := auth.New(w.DB, w.Users, w.Audit, password.NewHasher(), log,
		auth.Config{IdleTimeout: time.Hour, MaxAge: 24 * time.Hour})
	keys := sshkeys.New(w.DB, w.RBAC, w.Keyring, w.Audit)
	srv := servers.New(w.DB, w.RBAC, keys, w.Audit)
	prj := projects.New(w.DB, w.RBAC, w.Keyring, w.Audit)
	vars := variables.New(w.DB, w.RBAC, w.Keyring, w.Audit, prj, registries.New(w.DB, w.RBAC, w.Keyring, w.Audit), keys)
	pbs := playbooks.New(w.DB, w.RBAC, vars, w.Audit)
	broker := events.New()
	guards := streams.New(sessions, w.RBAC, []string{testOrigin}, log)
	exec := &executor{runs: make(chan *run, 16)}
	platform := platformplaybooks.New(w.DB, w.RBAC, w.Audit)
	runs := playbookruns.New(playbookruns.Deps{
		DB: w.DB, RBAC: w.RBAC, Projects: prj, Playbooks: pbs, PlatformPlaybooks: platform, Servers: srv, SSHKeys: keys, Variables: vars,
		Audit: w.Audit, Builtins: builtins.Default(), Executor: exec, Publisher: playbookrunsapi.NewPublisher(broker), Log: log,
	}, playbookruns.Config{MaxDuration: time.Hour, Retention: time.Hour})
	a := api.New(api.Config{
		Idempotency:    idempotency.NewStore(w.DB),
		Authenticators: map[string]api.Authenticator{string(token.Session): sessions},
	}, log)
	playbookrunsapi.RegisterPlaybookRuns(a, runs, guards)
	eventsapi.RegisterEvents(a, broker, guards, w.RBAC)
	s := &server{Server: httptest.NewServer(a), t: t, w: w, runs: runs, exec: exec, platform: platform}
	t.Cleanup(func() {
		s.CloseClientConnections()
		s.Close()
		if err := runs.Stop(context.Background()); err != nil {
			t.Error(err)
		}
	})

	owner := w.User(t)
	ctx := testworld.As(t.Context(), owner)
	s.p = w.Project(t, owner)
	err := w.DB.WriteTx(t.Context(), func(ctx context.Context, q *queries.Queries) error {
		v, _, err := sessions.CreateSession(ctx, q, owner.ID, auth.MethodPassword)
		s.tok = string(v.Reveal())
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	k, err := keys.Create(ctx, s.p, sshkeys.NewKey{Name: "deploy", Generate: true})
	if err != nil {
		t.Fatal(err)
	}
	pub, _, _, _, err := ssh.ParseAuthorizedKey([]byte(k.PublicKey))
	if err != nil {
		t.Fatal(err)
	}
	h := sshtest.Start(t)
	h.Authorize("root", pub)
	if _, err := srv.Create(ctx, s.p, servers.NewServer{
		Name:       "vm-1",
		Connection: servers.Connection{Address: h.Address(), Port: h.Port(), SSHUser: "root", SSHKeyID: k.ID},
	}); err != nil {
		t.Fatal(err)
	}
	pb, err := pbs.Create(ctx, s.p, playbooks.NewPlaybook{Name: "Ping", Content: ping})
	if err != nil {
		t.Fatal(err)
	}
	s.pb = pb.ID
	if _, err := vars.Create(ctx, s.p, variables.NewVariable{
		Name: "DB_PASSWORD", Secret: true, Value: secret.FromString(dbPassword),
	}); err != nil {
		t.Fatal(err)
	}
	return s
}

// do sends a request as the owner, with the JSON body, if any, and the
// headers, given as names and values, and returns the response.
func (s *server) do(method, path string, body any, headers ...string) *http.Response {
	s.t.Helper()
	var r io.Reader
	if body != nil {
		r = bytes.NewReader(must(json.Marshal(body)))
	}
	req, err := http.NewRequestWithContext(s.t.Context(), method, s.URL+path, r)
	if err != nil {
		s.t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+s.tok)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		s.t.Fatal(err)
	}
	return resp
}

// call sends a request as do does, and returns the status, the header and
// the body.
func (s *server) call(method, path string, body any, headers ...string) (int, http.Header, []byte) {
	s.t.Helper()
	resp := s.do(method, path, body, headers...)
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		s.t.Fatal(err)
	}
	return resp.StatusCode, resp.Header, b
}

// path returns the path of the project's runs, then the rest.
func (s *server) path(rest string) string {
	return "/api/v1/projects/" + s.p + "/playbook-runs" + rest
}

// nextRun returns the run that the executor executes next.
func (s *server) nextRun() *run {
	s.t.Helper()
	select {
	case r := <-s.exec.runs:
		return r
	case <-time.After(10 * time.Second):
		s.t.Fatal("the executor got no run")
		return nil
	}
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

// event is a server-sent event.
type event struct {
	id, name, data string
}

// readEvents reads the events of a stream until it ends, or until stop
// returns true for the last one read, and returns them, without the
// comments and the retry field.
func readEvents(body io.Reader, stop func(event) bool) ([]event, error) {
	var (
		events []event
		cur    event
	)
	sc := bufio.NewScanner(body)
	sc.Buffer(make([]byte, 0, 1<<20), 1<<20)
	for sc.Scan() {
		line := sc.Text()
		switch {
		case line == "":
			if cur.name != "" {
				events = append(events, cur)
				if stop != nil && stop(cur) {
					return events, nil
				}
			}
			cur = event{}
		case strings.HasPrefix(line, "id: "):
			cur.id = strings.TrimPrefix(line, "id: ")
		case strings.HasPrefix(line, "event: "):
			cur.name = strings.TrimPrefix(line, "event: ")
		case strings.HasPrefix(line, "data: "):
			cur.data = strings.TrimPrefix(line, "data: ")
		}
	}
	return events, sc.Err()
}

// follow follows the run's output with the headers, given as names and
// values, in the background, and returns what the stream sent once it
// ended.
func (s *server) follow(runID string, headers ...string) func() []event {
	resp := s.do(http.MethodGet, s.path("/"+runID+"/output"), nil, headers...) //nolint:bodyclose // The goroutine below closes it.
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "text/event-stream; charset=utf-8" {
		s.t.Fatalf("GET output = %d, %s", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	done := make(chan []event, 1)
	go func() {
		defer func() { _ = resp.Body.Close() }()
		events, err := readEvents(resp.Body, nil)
		if err != nil {
			s.t.Error(err)
		}
		done <- events
	}()
	return func() []event {
		select {
		case events := <-done:
			return events
		case <-time.After(20 * time.Second):
			s.t.Fatal("the output stream didn't end")
			return nil
		}
	}
}

// outputData is the data of an output event.
type outputData struct {
	Seq  int64  `json:"seq"`
	Text string `json:"text"`
}

// outputs returns the outputs of the events, each as id:seq:first
// character, and the whole text, and the end's ID and data.
func outputs(t *testing.T, events []event) (chunks []string, text string, endID, end string) {
	t.Helper()
	var b strings.Builder
	for i, e := range events {
		switch e.name {
		case "output":
			var d outputData
			if err := json.Unmarshal([]byte(e.data), &d); err != nil {
				t.Fatal(err)
			}
			chunks = append(chunks, fmt.Sprintf("%s:%d:%c", e.id, d.Seq, d.Text[0]))
			b.WriteString(d.Text)
		case "end":
			if i != len(events)-1 {
				t.Errorf("the end event isn't the last one: %v", events[i+1:])
			}
			endID, end = e.id, e.data
		default:
			t.Errorf("an event %s: %s", e.name, e.data)
		}
	}
	return chunks, b.String(), endID, end
}

// A run, from its start to its end: one at a time per project, with an
// idempotency key, published as it changes, and its output streamed, masked,
// then replayed from where a follower left off, and as plain text.
func TestRun(t *testing.T) {
	s := newServer(t)

	// The events of the runs, from the start.
	evResp := s.do(http.MethodGet, "/api/v1/events?type=playbook_run.", nil) //nolint:bodyclose // The goroutine below closes it.
	evDone := make(chan []event, 1)
	go func() {
		defer func() { _ = evResp.Body.Close() }()
		events, _ := readEvents(evResp.Body, func(e event) bool { return strings.Contains(e.data, `"succeeded"`) })
		evDone <- events
	}()

	body := map[string]any{"playbook_id": s.pb, "extra_vars": map[string]any{"app_version": "1.2.3"}}
	status, h, b := s.call(http.MethodPost, s.path(""), body, "Idempotency-Key", "start-1")
	var started playbookrunsapi.PlaybookRunDetail
	if status != http.StatusAccepted || json.Unmarshal(b, &started) != nil || started.Status != "queued" ||
		started.PlaybookContent != ping || started.Playbook.Name != "Ping" || *started.Playbook.ID != s.pb ||
		!slices.Equal(started.ExtraVarKeys, []string{"app_version"}) || started.TimeoutSeconds != 3600 {
		t.Fatalf("POST = %d %s", status, b)
	}
	// The same key gets the same run, and starts no other.
	status, h2, b2 := s.call(http.MethodPost, s.path(""), body, "Idempotency-Key", "start-1")
	if status != http.StatusAccepted || !bytes.Equal(b2, b) || h2.Get("Idempotent-Replayed") != "true" ||
		h.Get("Idempotent-Replayed") != "" {
		t.Errorf("POST again with the key = %d %s, Idempotent-Replayed %q", status, b2, h2.Get("Idempotent-Replayed"))
	}
	// Another start is refused while the run is in flight.
	status, _, b = s.call(http.MethodPost, s.path(""), body, "Idempotency-Key", "start-2")
	var p api.Problem
	if status != http.StatusConflict || json.Unmarshal(b, &p) != nil || p.Code != "run_in_progress" ||
		len(p.Errors) != 1 || p.Errors[0].Location != "run_id" || p.Errors[0].Message != started.ID {
		t.Errorf("a second POST = %d %s, want a 409 run_in_progress that names the run", status, b)
	}

	r := s.nextRun()
	live := s.follow(started.ID, "Origin", testOrigin)
	chunk := func(c byte) string { return strings.Repeat(string(c), output.MaxChunkBytes) }
	for _, c := range []byte("abc") {
		if _, err := io.WriteString(r.out, chunk(c)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := io.WriteString(r.out, "db password: "+dbPassword+"\n"); err != nil {
		t.Fatal(err)
	}
	r.exit <- 0
	<-r.done

	events := live()
	chunks, text, endID, end := outputs(t, events)
	if want := []string{"1:1:a", "2:2:b", "3:3:c", "4:4:d"}; !slices.Equal(chunks, want) {
		t.Errorf("the live stream sent the chunks %v, want %v", chunks, want)
	}
	if want := chunk('a') + chunk('b') + chunk('c') + "db password: [masked:DB_PASSWORD]\n"; text != want {
		t.Errorf("the live stream sent %d bytes, ending %q; want %d, ending %q", len(text), text[len(text)-40:],
			len(want), want[len(want)-40:])
	}
	if endID != "4" || end != `{"status":"succeeded","exit_code":0,"error":null}` {
		t.Errorf("the end event is %s: %s", endID, end)
	}

	// As plain text, it's the same.
	status, h, b = s.call(http.MethodGet, s.path("/"+started.ID+"/output?format=text"), nil)
	if status != http.StatusOK || h.Get("Content-Type") != "text/plain; charset=utf-8" || string(b) != text {
		t.Errorf("GET output?format=text = %d, %s, %d bytes; want the %d bytes streamed", status,
			h.Get("Content-Type"), len(b), len(text))
	}
	// From the third chunk on, after the run.
	resumed, _, endID, end2 := outputs(t, s.follow(started.ID, "Last-Event-ID", "3")())
	if !slices.Equal(resumed, []string{"4:4:d"}) || endID != "4" || end2 != end {
		t.Errorf("resuming after 3 sent %v, then %s: %s", resumed, endID, end2)
	}
	// After the last one: only the end.
	resumed, _, endID, _ = outputs(t, s.follow(started.ID, "Last-Event-ID", "4")())
	if len(resumed) != 0 || endID != "4" {
		t.Errorf("resuming after 4 sent %v, then %s", resumed, endID)
	}

	status, _, b = s.call(http.MethodGet, s.path("/"+started.ID), nil)
	var got playbookrunsapi.PlaybookRunDetail
	if status != http.StatusOK || json.Unmarshal(b, &got) != nil || got.Status != "succeeded" || *got.ExitCode != 0 ||
		got.Error.Value != nil || got.OutputBytes != int64(len(text)) || got.FinishedAt == nil {
		t.Errorf("GET the run = %d %s", status, b)
	}
	for _, key := range []string{`"error":null`, `"cancelled_by":null`, `"builtin_key":null`, `"variables_used":[]`} {
		if !bytes.Contains(b, []byte(key)) {
			t.Errorf("the run %s has no %s", b, key)
		}
	}
	status, _, b = s.call(http.MethodPost, s.path("/"+started.ID+"/cancel"), nil)
	if status != http.StatusConflict || !bytes.Contains(b, []byte(`"code":"run_finished"`)) {
		t.Errorf("cancelling the finished run = %d %s, want a 409 run_finished", status, b)
	}

	// The events stream had each change of the run.
	var evs []event
	select {
	case evs = <-evDone:
	case <-time.After(10 * time.Second):
		t.Fatal("the events stream didn't get the run's end")
	}
	var statuses []string
	for _, e := range evs {
		var d struct {
			ProjectID string                      `json:"project_id"`
			Resource  playbookrunsapi.PlaybookRun `json:"resource"`
		}
		if e.name != "playbook_run.updated" || json.Unmarshal([]byte(e.data), &d) != nil || d.ProjectID != s.p ||
			d.Resource.ID != started.ID || strings.Contains(e.data, "playbook_content") {
			t.Errorf("the events stream sent %s: %s", e.name, e.data)
		}
		statuses = append(statuses, d.Resource.Status)
	}
	if !slices.Equal(statuses, []string{"queued", "running", "succeeded"}) {
		t.Errorf("the events stream had the statuses %v, want queued, running, succeeded", statuses)
	}

	status, _, b = s.call(http.MethodGet, s.path("?status=succeeded"), nil)
	var page api.Page[playbookrunsapi.PlaybookRun]
	if status != http.StatusOK || json.Unmarshal(b, &page) != nil || len(page.Items) != 1 ||
		page.Items[0].ID != started.ID || bytes.Contains(b, []byte("playbook_content")) {
		t.Errorf("GET the runs = %d %s", status, b)
	}
}

// A run of a platform playbook names it, and the list filters by it.
func TestPlatformPlaybook(t *testing.T) {
	s := newServer(t)
	pb, err := s.platform.Create(testworld.As(t.Context(), s.w.User(t, rbac.AdminRole)),
		platformplaybooks.NewPlaybook{Name: "Create a VM", Content: "- hosts: localhost\n"})
	if err != nil {
		t.Fatal(err)
	}
	for _, body := range []map[string]any{{"playbook_id": s.pb}, {"platform_playbook_id": pb.ID}} {
		if status, _, b := s.call(http.MethodPost, s.path(""), body); status != http.StatusAccepted {
			t.Fatalf("POST %v = %d %s", body, status, b)
		}
		s.nextRun().exit <- 0
		s.waitIdle()
	}
	status, _, b := s.call(http.MethodGet, s.path("?platform_playbook_id="+pb.ID), nil)
	want := fmt.Sprintf(`"playbook":{"id":null,"platform_playbook_id":%q,"builtin_key":null,"name":"Create a VM","version":1,`, pb.ID)
	var page api.Page[playbookrunsapi.PlaybookRun]
	if status != http.StatusOK || json.Unmarshal(b, &page) != nil || len(page.Items) != 1 ||
		!bytes.Contains(b, []byte(want)) || !bytes.Contains(b, []byte(`"server_ids":[]`)) {
		t.Errorf("GET the platform playbook's runs = %d %s, want one with %s", status, b, want)
	}
}

// waitIdle waits until no run of the project is in flight.
func (s *server) waitIdle() {
	s.t.Helper()
	for range 1000 {
		active, err := s.w.DB.Read().ActivePlaybookRunIDs(s.t.Context(), s.p)
		if err != nil {
			s.t.Fatal(err)
		}
		if len(active) == 0 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	s.t.Fatal("the run is still in flight")
}

// A follower that reconnects during the run gets the chunks after its
// last one, then the live ones, without a gap or a repeat.
func TestResumeDuringRun(t *testing.T) {
	s := newServer(t)
	status, _, b := s.call(http.MethodPost, s.path(""), map[string]any{"playbook_id": s.pb})
	var started playbookrunsapi.PlaybookRunDetail
	if status != http.StatusAccepted || json.Unmarshal(b, &started) != nil {
		t.Fatalf("POST = %d %s", status, b)
	}
	r := s.nextRun()
	for _, c := range "abcde" {
		if _, err := io.WriteString(r.out, strings.Repeat(string(c), output.MaxChunkBytes)); err != nil {
			t.Fatal(err)
		}
	}
	resumed := s.follow(started.ID, "Last-Event-ID", "3")
	time.Sleep(50 * time.Millisecond)
	for _, c := range "fg" {
		if _, err := io.WriteString(r.out, strings.Repeat(string(c), output.MaxChunkBytes)); err != nil {
			t.Fatal(err)
		}
	}
	r.exit <- 2
	chunks, _, endID, end := outputs(t, resumed())
	if want := []string{"4:4:d", "5:5:e", "6:6:f", "7:7:g"}; !slices.Equal(chunks, want) {
		t.Errorf("resuming after 3 during the run sent %v, want %v", chunks, want)
	}
	if endID != "7" || !strings.HasPrefix(end, `{"status":"failed","exit_code":2,"error":{"code":"ansible_failed"`) {
		t.Errorf("the end event is %s: %s", endID, end)
	}
}

// Cancelling a run answers 202, with who cancelled it, and the run ends
// cancelled. A stream from another site's page is refused.
func TestCancelAndOrigin(t *testing.T) {
	s := newServer(t)
	status, _, b := s.call(http.MethodPost, s.path(""), map[string]any{"playbook_id": s.pb, "mode": "check"})
	var started playbookrunsapi.PlaybookRunDetail
	if status != http.StatusAccepted || json.Unmarshal(b, &started) != nil || started.Mode != "check" {
		t.Fatalf("POST = %d %s", status, b)
	}
	r := s.nextRun()
	status, _, b = s.call(http.MethodGet, s.path("/"+started.ID+"/output"), nil, "Origin", "https://evil.example.com")
	if status != http.StatusForbidden || !bytes.Contains(b, []byte(`"code":"origin_not_allowed"`)) {
		t.Errorf("a stream from another site = %d %s, want a 403 origin_not_allowed", status, b)
	}
	status, _, b = s.call(http.MethodPost, s.path("/"+started.ID+"/cancel"), nil)
	var cancelled playbookrunsapi.PlaybookRunDetail
	if status != http.StatusAccepted || json.Unmarshal(b, &cancelled) != nil || cancelled.CancelledBy == nil {
		t.Errorf("POST cancel = %d %s, want a 202 with cancelled_by", status, b)
	}
	<-r.done
	_, _, endID, end := outputs(t, s.follow(started.ID)())
	if endID != "0" || end != `{"status":"cancelled","exit_code":null,"error":null}` {
		t.Errorf("the end event of the cancelled run is %s: %s", endID, end)
	}
	status, _, b = s.call(http.MethodPost, s.path(""), map[string]any{"playbook_id": s.pb, "timeout_seconds": 30})
	if status != http.StatusUnprocessableEntity {
		t.Errorf("a timeout under a minute = %d %s, want a 422", status, b)
	}
	status, _, b = s.call(http.MethodPost, s.path(""), map[string]any{"playbook_id": s.pb, "extra_vars": []string{"x"}})
	if status != http.StatusUnprocessableEntity {
		t.Errorf("extra vars that aren't an object = %d %s, want a 422", status, b)
	}
	status, _, b = s.call(http.MethodGet, s.path("/"+started.ID+"/output"), nil, "Last-Event-ID", "x")
	if status != http.StatusUnprocessableEntity {
		t.Errorf("a Last-Event-ID that isn't a number = %d %s, want a 422", status, b)
	}
}

// playbook_run.updated is declared, with playbook_runs.read. Its data, a
// run as the API shows it, holds no secret, and no interface, which
// events.NewType checked when the package loaded.
func TestEventType(t *testing.T) {
	var found bool
	for _, typ := range events.Types() {
		if typ.Name == "playbook_run.updated" {
			found = typ.Permission == "playbook_runs.read"
		}
	}
	if !found || playbookrunsapi.RunUpdated.Name() != "playbook_run.updated" {
		t.Error("playbook_run.updated isn't declared with playbook_runs.read")
	}
}
