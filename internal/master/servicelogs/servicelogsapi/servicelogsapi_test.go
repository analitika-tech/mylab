package servicelogsapi_test

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/analitika-tech/myLab/internal/master/api"
	"github.com/analitika-tech/myLab/internal/master/auth"
	"github.com/analitika-tech/myLab/internal/master/orchestrator"
	"github.com/analitika-tech/myLab/internal/master/password"
	"github.com/analitika-tech/myLab/internal/master/projects"
	"github.com/analitika-tech/myLab/internal/master/registries"
	"github.com/analitika-tech/myLab/internal/master/servicelogs"
	"github.com/analitika-tech/myLab/internal/master/servicelogs/servicelogsapi"
	"github.com/analitika-tech/myLab/internal/master/sshkeys"
	"github.com/analitika-tech/myLab/internal/master/store/queries"
	"github.com/analitika-tech/myLab/internal/master/streams"
	"github.com/analitika-tech/myLab/internal/master/testworld"
	"github.com/analitika-tech/myLab/internal/master/token"
	"github.com/analitika-tech/myLab/internal/master/variables"
	"github.com/analitika-tech/myLab/internal/platform/redact"
)

// serviceID is the service of the fake cluster.
const serviceID = "9uw3nzucftmtiknwwdcfa4f44"

// serveFunc serves a log stream of the fake cluster.
type serveFunc func(ctx context.Context, opts orchestrator.LogOptions, started func(),
	each func([]orchestrator.LogLine) error) (orchestrator.LogTotals, error)

// fakeCluster streams the logs that serve makes, and records the options.
type fakeCluster struct {
	orchestrator.Orchestrator

	mu    sync.Mutex
	serve serveFunc
	opts  []orchestrator.LogOptions
	// taskServe serves the tasks' logs from their nodes' workers, and
	// taskReads are what it was asked: worker, task and container.
	taskServe func(orchestrator.TaskLogOptions, func([]orchestrator.LogLine) error) error
	taskReads []string
}

func (f *fakeCluster) Logs(ctx context.Context, _, id string, opts orchestrator.LogOptions, _ *redact.Set,
	started func(), each func([]orchestrator.LogLine) error) (orchestrator.LogTotals, error) {
	if id != serviceID {
		return orchestrator.LogTotals{}, orchestrator.ErrServiceNotFound
	}
	f.mu.Lock()
	f.opts = append(f.opts, opts)
	serve := f.serve
	f.mu.Unlock()
	return serve(ctx, opts, started, each)
}

func (f *fakeCluster) set(serve serveFunc) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.serve = serve
}

func (f *fakeCluster) lastOpts() orchestrator.LogOptions {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.opts[len(f.opts)-1]
}

// lines serves the lines, then ends.
func lines(ls ...orchestrator.LogLine) serveFunc {
	return func(_ context.Context, _ orchestrator.LogOptions, started func(), each func([]orchestrator.LogLine) error) (orchestrator.LogTotals, error) {
		started()
		if len(ls) > 0 {
			if err := each(ls); err != nil {
				return orchestrator.LogTotals{}, err
			}
		}
		return orchestrator.LogTotals{Lines: int64(len(ls))}, nil
	}
}

// following serves a line, then waits until its context is done, which it
// reports to cancelled.
func following(cancelled chan<- time.Time) serveFunc {
	return func(ctx context.Context, _ orchestrator.LogOptions, started func(), each func([]orchestrator.LogLine) error) (orchestrator.LogTotals, error) {
		started()
		if err := each([]orchestrator.LogLine{line(0, "hello")}); err != nil {
			return orchestrator.LogTotals{}, err
		}
		<-ctx.Done()
		cancelled <- time.Now()
		return orchestrator.LogTotals{}, ctx.Err()
	}
}

var t0 = time.Date(2026, 12, 8, 16, 0, 0, 0, time.UTC)

func line(i int, text string) orchestrator.LogLine {
	return orchestrator.LogLine{TS: t0.Add(time.Duration(i) * time.Second), Stream: "stdout", TaskID: "t1", NodeID: "n1", Text: text}
}

// TaskLogs serves a task's logs from its node's worker (LOG-03) with
// taskServe, and records the requests.
func (f *fakeCluster) TaskLogs(_ context.Context, workerID string, opts orchestrator.TaskLogOptions, _ *redact.Set,
	each func([]orchestrator.LogLine) error) (orchestrator.LogTotals, error) {
	f.mu.Lock()
	f.taskReads = append(f.taskReads, workerID+" "+opts.TaskID+" "+opts.ContainerID)
	serve := f.taskServe
	f.mu.Unlock()
	if serve == nil {
		return orchestrator.LogTotals{}, orchestrator.ErrWorkerUnavailable
	}
	return orchestrator.LogTotals{}, serve(opts, each)
}

// fakeNodes resolves node n2 to the worker w2, and other nodes to none.
type fakeNodes struct{}

func (fakeNodes) NodeWorker(_ context.Context, _, nodeID string) (orchestrator.Target, error) {
	if nodeID == "n2" {
		return orchestrator.Target{WorkerID: "w2"}, nil
	}
	return orchestrator.Target{}, orchestrator.ErrWorkerUnavailable
}

type env struct {
	cluster *fakeCluster
	url     string
	token   string
	project string
}

func newEnv(t *testing.T, downloadMax int64) *env {
	t.Helper()
	w := testworld.New(t)
	log := slog.New(slog.DiscardHandler)
	sessions := auth.New(w.DB, w.Users, w.Audit, password.NewHasher(), log, auth.Config{IdleTimeout: time.Hour, MaxAge: 24 * time.Hour})
	prj := projects.New(w.DB, w.RBAC, w.Keyring, w.Audit)
	keys := sshkeys.New(w.DB, w.RBAC, w.Keyring, w.Audit)
	regs := registries.New(w.DB, w.RBAC, w.Keyring, w.Audit)
	vars := variables.New(w.DB, w.RBAC, w.Keyring, w.Audit, prj, regs, keys)
	c := &fakeCluster{serve: lines()}
	svc := servicelogs.New(servicelogs.Deps{
		RBAC: w.RBAC, Projects: prj, Orchestrators: orchestrator.New(c), MaskSets: vars,
		Streams: streams.New(sessions, w.RBAC, nil, log), DownloadMaxBytes: downloadMax, NodeWorkers: fakeNodes{},
		Log: log,
	})
	a := api.New(api.Config{Authenticators: map[string]api.Authenticator{string(token.Session): sessions}}, log)
	servicelogsapi.RegisterLogs(a, svc)
	server := httptest.NewServer(a)
	t.Cleanup(func() {
		server.CloseClientConnections()
		server.Close()
	})
	owner := w.User(t)
	e := &env{cluster: c, project: w.Project(t, owner)}
	err := w.DB.WriteTx(t.Context(), func(ctx context.Context, q *queries.Queries) error {
		v, _, err := sessions.CreateSession(ctx, q, owner.ID, auth.MethodPassword)
		e.token = string(v.Reveal())
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	e.url = server.URL + "/api/v1/projects/" + e.project + "/services/"
	return e
}

// response is a response, whose body the test closes when it ends.
type response struct {
	StatusCode int
	Header     http.Header
	Body       io.Reader
}

// get sends a GET of the service's logs, with the query, and the headers.
func (e *env) get(ctx context.Context, t *testing.T, path string, query url.Values, headers ...string) response {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, e.url+path+"?"+query.Encode(), nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+e.token)
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = resp.Body.Close() })
	return response{StatusCode: resp.StatusCode, Header: resp.Header, Body: resp.Body}
}

type event struct {
	id, name string
	data     map[string]any
}

// events reads the events of the stream until it ends.
func events(t *testing.T, r io.Reader) []event {
	t.Helper()
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 1<<20), 1<<20)
	var out []event
	var ev event
	for sc.Scan() {
		switch l := sc.Text(); {
		case strings.HasPrefix(l, "id: "):
			ev.id = strings.TrimPrefix(l, "id: ")
		case strings.HasPrefix(l, "event: "):
			ev.name = strings.TrimPrefix(l, "event: ")
		case strings.HasPrefix(l, "data: "):
			if err := json.Unmarshal([]byte(strings.TrimPrefix(l, "data: ")), &ev.data); err != nil {
				t.Fatal(err)
			}
		case l == "" && ev.name != "":
			out = append(out, ev)
			ev = event{}
		}
	}
	return out
}

func problemCode(t *testing.T, resp response) string {
	t.Helper()
	var p struct {
		Code   string `json:"code"`
		Errors []struct {
			Location string `json:"location"`
			Message  string `json:"message"`
		} `json:"errors"`
	}
	if resp.Header.Get("Content-Type") != "application/problem+json" {
		t.Fatalf("the response is %d %s", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	if err := json.NewDecoder(resp.Body).Decode(&p); err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("%d %s %v", resp.StatusCode, p.Code, p.Errors)
}

// ?follow=false&tail=5 sends five lines, then end, completed; the events'
// ID is their last line's time, and the options reach the cluster.
func TestLogs(t *testing.T) {
	e := newEnv(t, 1<<20)
	var five []orchestrator.LogLine
	for i := range 5 {
		five = append(five, line(i, fmt.Sprintf("line %d", i)))
	}
	e.cluster.set(lines(five...))
	resp := e.get(t.Context(), t, serviceID+"/logs", url.Values{"follow": {"false"}, "tail": {"5"}, "since": {"1h"},
		"stream": {"stdout"}})
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "text/event-stream; charset=utf-8" {
		t.Fatalf("the response is %d %s", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	evs := events(t, resp.Body)
	if len(evs) != 2 || evs[0].name != "lines" || evs[1].name != "end" || evs[1].data["reason"] != "completed" ||
		evs[1].data["error"] != nil {
		t.Fatalf("the events are %+v", evs)
	}
	got := evs[0].data["lines"].([]any)
	if len(got) != 5 || evs[0].id != t0.Add(4*time.Second).Format(time.RFC3339Nano) {
		t.Errorf("the lines are %v, of the ID %s", got, evs[0].id)
	}
	if l := got[0].(map[string]any); l["text"] != "line 0" || l["task_id"] != "t1" || l["node_id"] != "n1" ||
		l["stream"] != "stdout" || l["partial"] != false || l["ts"] != "2026-12-08T16:00:00Z" {
		t.Errorf("the first line is %v", l)
	}
	o := e.cluster.lastOpts()
	if o.Tail == nil || *o.Tail != 5 || o.Follow || o.Since == nil || time.Since(*o.Since) < 59*time.Minute ||
		len(o.Streams) != 1 || o.Streams[0] != "stdout" {
		t.Errorf("the cluster got %+v", o)
	}
	// The defaults: the last 200 lines, followed, of both streams.
	resp = e.get(t.Context(), t, serviceID+"/logs", nil)
	_ = events(t, resp.Body)
	if o := e.cluster.lastOpts(); o.Tail == nil || *o.Tail != 200 || !o.Follow || len(o.Streams) != 2 {
		t.Errorf("by default, the cluster got %+v", o)
	}
	// A reconnect resumes from its last event's time, of every tail.
	resp = e.get(t.Context(), t, serviceID+"/logs", nil, "Last-Event-ID", evs[0].id)
	_ = events(t, resp.Body)
	if o := e.cluster.lastOpts(); o.Tail != nil || o.Since == nil || !o.Since.Equal(t0.Add(4*time.Second)) {
		t.Errorf("after a reconnect, the cluster got %+v", o)
	}
}

// The errors before the start are problems, before any byte of a stream;
// one after it ends the stream with end, error.
func TestLogsErrors(t *testing.T) {
	e := newEnv(t, 1<<20)
	old := servicelogs.FirstItemTimeout
	servicelogs.FirstItemTimeout = 300 * time.Millisecond
	t.Cleanup(func() { servicelogs.FirstItemTimeout = old })
	for _, tt := range []struct {
		name  string
		path  string
		query url.Values
		serve serveFunc
		want  string
	}{
		{"an unknown service", "0000000000000000000000000/logs", nil, lines(), "404 service_not_found"},
		{"a name", "hello_web/logs", nil, lines(), "404 service_not_found"},
		{"no worker", serviceID + "/logs", nil, func(context.Context, orchestrator.LogOptions, func(),
			func([]orchestrator.LogLine) error) (orchestrator.LogTotals, error) {
			return orchestrator.LogTotals{}, orchestrator.ErrClusterUnavailable
		}, "503 cluster_unavailable"},
		{"a silent worker", serviceID + "/logs/download", nil, func(ctx context.Context, _ orchestrator.LogOptions, _ func(),
			_ func([]orchestrator.LogLine) error) (orchestrator.LogTotals, error) {
			<-ctx.Done()
			return orchestrator.LogTotals{}, ctx.Err()
		}, "504 worker_timeout"},
		{"since after until", serviceID + "/logs", url.Values{"since": {"1h"}, "until": {"2h"}}, lines(),
			"422 validation_failed [{query.until must not be earlier than since}]"},
		{"a bad since", serviceID + "/logs/download", url.Values{"since": {"yesterday"}}, lines(),
			"422 validation_failed [{query.since must be an RFC 3339 time, or a duration such as 1h}]"},
		{"a tail over the most", serviceID + "/logs", url.Values{"tail": {"10001"}}, lines(), "422 "},
		{"a bad stream", serviceID + "/logs", url.Values{"stream": {"stdin"}}, lines(), "422 "},
	} {
		e.cluster.set(tt.serve)
		resp := e.get(t.Context(), t, tt.path, tt.query)
		if got := problemCode(t, resp); !strings.HasPrefix(got, tt.want) {
			t.Errorf("%s = %s, want %s", tt.name, got, tt.want)
		}
	}

	e.cluster.set(func(_ context.Context, _ orchestrator.LogOptions, started func(), each func([]orchestrator.LogLine) error) (orchestrator.LogTotals, error) {
		started()
		if err := each([]orchestrator.LogLine{line(0, "hello")}); err != nil {
			return orchestrator.LogTotals{}, err
		}
		return orchestrator.LogTotals{}, orchestrator.ErrClusterUnavailable
	})
	evs := events(t, e.get(t.Context(), t, serviceID+"/logs", nil).Body)
	if len(evs) != 2 || evs[1].name != "end" || evs[1].data["reason"] != "error" {
		t.Fatalf("the events are %+v", evs)
	}
	if ee := evs[1].data["error"].(map[string]any); ee["code"] != "cluster_unavailable" || ee["message"] == "" {
		t.Errorf("the end's error is %v", ee)
	}
}

// Closing the client cancels the cluster's stream within a second; a
// user's 6th log stream, live or a download, is a 429.
func TestLogsCloseAndLimit(t *testing.T) {
	e := newEnv(t, 1<<20)
	cancelled := make(chan time.Time, 10)
	e.cluster.set(following(cancelled))
	var closes []context.CancelFunc
	for i := range 5 {
		ctx, cancel := context.WithCancel(t.Context())
		closes = append(closes, cancel)
		resp := e.get(ctx, t, serviceID+"/logs", nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("stream %d = %d", i+1, resp.StatusCode)
		}
		// Its first event.
		if _, err := bufio.NewReader(resp.Body).ReadString('}'); err != nil {
			t.Fatal(err)
		}
	}
	for _, path := range []string{"/logs", "/logs/download"} {
		resp := e.get(t.Context(), t, serviceID+path, nil)
		if got := problemCode(t, resp); got != "429 stream_limit_reached [{limit 5}]" {
			t.Errorf("a 6th stream, %s, = %s", path, got)
		}
	}
	closed := time.Now()
	closes[0]()
	select {
	case at := <-cancelled:
		if d := at.Sub(closed); d > time.Second {
			t.Errorf("the cluster's stream was cancelled %s after the client closed", d)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("closing the client didn't cancel the cluster's stream")
	}
	// Its slot is free again.
	deadline := time.Now().Add(2 * time.Second)
	for {
		ctx, cancel := context.WithCancel(t.Context())
		resp := e.get(ctx, t, serviceID+"/logs", nil)
		cancel()
		if resp.StatusCode == http.StatusOK {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("after a close, a stream = %d", resp.StatusCode)
		}
		time.Sleep(50 * time.Millisecond)
	}
	for _, c := range closes[1:] {
		c()
	}
}

// A download is text, a line each, whose cut lines join; it's an
// attachment; it stops at its cap, with the truncation line; an error after
// the start ends it with the failure line.
func TestDownload(t *testing.T) {
	const limit = 200
	e := newEnv(t, limit)
	cut1, cut2 := line(1, "a long line, cut, "), line(1, "and its end")
	cut1.Partial = true
	e.cluster.set(lines(line(0, "one"), cut1, cut2, orchestrator.LogLine{TS: t0, Stream: "stderr", TaskID: "t2", Text: "two"}))
	resp := e.get(t.Context(), t, serviceID+"/logs/download", url.Values{"since": {"2026-12-08T15:00:00Z"}, "tail": {"3"}})
	body, _ := io.ReadAll(resp.Body)
	want := "2026-12-08T16:00:00Z stdout t1 one\n" +
		"2026-12-08T16:00:01Z stdout t1 a long line, cut, and its end\n" +
		"2026-12-08T16:00:00Z stderr t2 two\n"
	if resp.StatusCode != http.StatusOK || string(body) != want {
		t.Errorf("the download is %d %q", resp.StatusCode, body)
	}
	if ct, cd := resp.Header.Get("Content-Type"), resp.Header.Get("Content-Disposition"); ct != "text/plain; charset=utf-8" ||
		!strings.HasPrefix(cd, `attachment; filename="`+serviceID+"-") || !strings.HasSuffix(cd, `.log"`) {
		t.Errorf("the headers are %s, %s", ct, cd)
	}
	if o := e.cluster.lastOpts(); o.Follow || o.Tail == nil || *o.Tail != 3 || !o.Since.Equal(t0.Add(-time.Hour)) {
		t.Errorf("the cluster got %+v", o)
	}

	var many []orchestrator.LogLine
	for i := range 20 {
		many = append(many, line(i, strings.Repeat("x", 20)))
	}
	e.cluster.set(lines(many...))
	body, _ = io.ReadAll(e.get(t.Context(), t, serviceID+"/logs/download", nil).Body)
	trunc := fmt.Sprintf("[output truncated: %d byte limit]\n", limit)
	if len(body) != limit+len(trunc) || !strings.HasSuffix(string(body), "\n"+trunc) {
		t.Errorf("the download over the cap is %d bytes: %q", len(body), body)
	}

	e.cluster.set(func(_ context.Context, _ orchestrator.LogOptions, started func(), each func([]orchestrator.LogLine) error) (orchestrator.LogTotals, error) {
		started()
		l := line(0, "a piece")
		l.Partial = true
		if err := each([]orchestrator.LogLine{l}); err != nil {
			return orchestrator.LogTotals{}, err
		}
		return orchestrator.LogTotals{}, orchestrator.ErrWorkerTimeout
	})
	body, _ = io.ReadAll(e.get(t.Context(), t, serviceID+"/logs/download", nil).Body)
	if !strings.Contains(string(body), " t1 a piece\n[mylab] failed: worker_timeout: ") || !strings.HasSuffix(string(body), "\n") {
		t.Errorf("the failed download is %q", body)
	}
}

// A client that stops reading is dropped after the stream's 30 s write
// deadline, and the cluster's stream is cancelled with it; until then, it
// takes no more lines than the connection holds.
func TestLogsSlowClient(t *testing.T) {
	if testing.Short() {
		t.Skip("waits for the 30 s write deadline")
	}
	e := newEnv(t, 1<<20)
	cancelled := make(chan time.Time, 1)
	var mu sync.Mutex
	sent := 0
	e.cluster.set(func(ctx context.Context, _ orchestrator.LogOptions, started func(), each func([]orchestrator.LogLine) error) (orchestrator.LogTotals, error) {
		started()
		batch := make([]orchestrator.LogLine, 100)
		for i := range batch {
			batch[i] = line(i, strings.Repeat("y", 300))
		}
		for {
			if err := each(batch); err != nil {
				cancelled <- time.Now()
				return orchestrator.LogTotals{}, err
			}
			mu.Lock()
			sent++
			mu.Unlock()
		}
	})
	u, err := url.Parse(e.url)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := (&net.Dialer{}).DialContext(t.Context(), "tcp", u.Host)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if tc, ok := conn.(*net.TCPConn); ok {
		_ = tc.SetReadBuffer(4 << 10)
	}
	_, err = fmt.Fprintf(conn, "GET %s%s/logs HTTP/1.1\r\nHost: %s\r\nAuthorization: Bearer %s\r\n\r\n", u.Path, serviceID, u.Host, e.token)
	if err != nil {
		t.Fatal(err)
	}
	// Never read: the stream fills the connection, and stops.
	time.Sleep(3 * time.Second)
	mu.Lock()
	before := sent
	mu.Unlock()
	time.Sleep(2 * time.Second)
	mu.Lock()
	after := sent
	mu.Unlock()
	if after != before {
		t.Errorf("the cluster sent %d batches more to a client that doesn't read", after-before)
	}
	select {
	case <-cancelled:
	case <-time.After(40 * time.Second):
		t.Fatal("the stream of a client that doesn't read wasn't cancelled")
	}
}

// warning is a warning about the node's part, with its task t2 or t3.
func warning(node, task, reason string) orchestrator.LogLine {
	return orchestrator.LogLine{NodeID: node, Warning: &orchestrator.LogWarning{NodeID: node, NodeHostname: "vm-2",
		Tasks: []orchestrator.LogTask{{ID: task, ContainerID: "c-" + task}}, Reason: reason,
		Message: "Docker can't get the logs of node vm-2"}}
}

// A warning about a node is an event of its own, between the lines. The
// tasks of a node with a connected worker are read from it, and their
// lines follow the warning, which says so; a node without one, or whose
// worker can't read a task, stays a warning (LOG-03).
func TestLogsWarnings(t *testing.T) {
	e := newEnv(t, 1<<20)
	e.cluster.taskServe = func(opts orchestrator.TaskLogOptions, each func([]orchestrator.LogLine) error) error {
		if opts.TaskID == "t3" {
			return orchestrator.ErrTaskNotFound
		}
		l := line(9, "from the worker")
		l.TaskID, l.NodeID = opts.TaskID, "n2"
		return each([]orchestrator.LogLine{l})
	}
	e.cluster.set(lines(line(0, "one"), warning("n2", "t2", "node_unavailable"), line(1, "two"),
		warning("n3", "t4", "timed_out"), warning("", "", "docker_warning")))
	resp := e.get(t.Context(), t, serviceID+"/logs", url.Values{"follow": {"false"}, "tail": {"7"}})
	evs := events(t, resp.Body)
	var names []string
	var warnings []map[string]any
	var texts []string
	for _, ev := range evs {
		names = append(names, ev.name)
		switch ev.name {
		case "warning":
			warnings = append(warnings, ev.data)
		case "lines":
			for _, l := range ev.data["lines"].([]any) {
				texts = append(texts, l.(map[string]any)["text"].(string))
			}
		}
	}
	if len(warnings) != 3 || names[0] != "lines" || names[1] != "warning" || names[len(names)-1] != "end" {
		t.Fatalf("the events are %v", names)
	}
	w := warnings[0]
	if w["node_id"] != "n2" || w["node_hostname"] != "vm-2" || w["reason"] != "node_unavailable" ||
		w["recovered"] != true || fmt.Sprint(w["task_ids"]) != "[t2]" ||
		w["message"] != "Docker can't get the logs of node vm-2. The master reads its tasks' logs from the node's worker instead" {
		t.Errorf("the first warning is %v", w)
	}
	if w := warnings[1]; w["node_id"] != "n3" || w["recovered"] != false ||
		!strings.HasSuffix(w["message"].(string), "No connected worker is verified on the node, so the stream doesn't have its tasks' logs") {
		t.Errorf("the second warning is %v", w)
	}
	if w := warnings[2]; w["reason"] != "docker_warning" || w["recovered"] != false || w["node_id"] != "" {
		t.Errorf("the third warning is %v", w)
	}
	if strings.Join(texts, ",") != "one,from the worker,two" && strings.Join(texts, ",") != "one,two,from the worker" {
		t.Errorf("the lines are %v", texts)
	}
	if fmt.Sprint(e.cluster.taskReads) != "[w2 t2 c-t2]" {
		t.Errorf("the workers were asked for %v", e.cluster.taskReads)
	}

	// A task that the node's worker can't read either is a warning.
	e.cluster.set(lines(warning("n2", "t3", "timed_out")))
	resp = e.get(t.Context(), t, serviceID+"/logs", url.Values{"follow": {"false"}})
	evs = events(t, resp.Body)
	if len(evs) != 3 || evs[0].name != "warning" || evs[1].name != "warning" || evs[1].data["reason"] != "worker_failed" ||
		!strings.Contains(evs[1].data["message"].(string), "vm-2 (n2) couldn't read the logs of the task t3") ||
		evs[2].name != "end" {
		t.Errorf("the events are %+v", evs)
	}

	// A download has each warning as a line.
	e.cluster.set(lines(line(0, "one"), warning("n3", "t4", "timed_out")))
	resp = e.get(t.Context(), t, serviceID+"/logs/download", nil)
	body, _ := io.ReadAll(resp.Body)
	if !strings.HasSuffix(string(body), " stdout t1 one\n[mylab] warning: Docker can't get the logs of node vm-2. No "+
		"connected worker is verified on the node, so the stream doesn't have its tasks' logs\n") {
		t.Errorf("the download is %q", body)
	}
}
