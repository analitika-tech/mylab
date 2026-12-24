package web

import (
	"context"
	"encoding/json"
	"errors"
	"html"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// The operator may open container sessions, and see the cluster, in the
// terminal lab, and the session lister may also see everyone's.
const (
	operatorEmail = "operator@lab.test"
	operator      = "operator"
)

// withTerminalLab returns the monitoring lab, whose hello_web runs task1
// and task2, and starts task3, and whose operator may open sessions.
func withTerminalLab(api *fakeAPI) (*fakeProject, *fakeCluster) {
	lab, cluster := withMonitoringLab(api)
	api.addUser(operatorEmail, "Otto Operator", "")
	api.addRole(operator, "project", []string{"project.read", "monitoring.read", "container_sessions.create"})
	lab.roles[operatorEmail] = []string{operator}
	return lab, cluster
}

func TestSplitCommand(t *testing.T) {
	for _, tc := range []struct {
		line string
		want []string
		err  error
	}{
		{"", nil, nil},
		{"   ", nil, nil},
		{"/bin/sh", []string{"/bin/sh"}, nil},
		{"  ls   -la\t/tmp \n", []string{"ls", "-la", "/tmp"}, nil},
		{`sh -c 'echo "hi there"; ls'`, []string{"sh", "-c", `echo "hi there"; ls`}, nil},
		{`echo "a \"b\" \\ \c"`, []string{"echo", `a "b" \ \c`}, nil},
		{`echo a\ b \'c`, []string{"echo", "a b", "'c"}, nil},
		{`printf '' x""y`, []string{"printf", "", "xy"}, nil},
		{`cat $HOME/*.txt | wc`, []string{"cat", "$HOME/*.txt", "|", "wc"}, nil},
		{`echo 'unclosed`, nil, errCommandQuote},
		{`echo "unclosed`, nil, errCommandQuote},
		{`echo \`, nil, errCommandEscape},
	} {
		got, err := splitCommand(tc.line)
		if !errors.Is(err, tc.err) || !slices.Equal(got, tc.want) {
			t.Errorf("splitCommand(%q) = %q, %v, want %q, %v", tc.line, got, err, tc.want, tc.err)
		}
	}
}

func TestParseCommand(t *testing.T) {
	for _, tc := range []struct {
		line string
		want []string
		err  string
	}{
		{"", []string{"/bin/sh"}, ""},
		{"top -b", []string{"top", "-b"}, ""},
		{`'' ls`, nil, "Command must start with a program, not an empty string."},
		{`"oops`, nil, "Command has a quote that isn't closed."},
		{`oops\`, nil, "Command ends with a backslash, which escapes nothing."},
		{strings.Repeat("a ", 65), nil, "Command has 65 strings: it may have 64 at most."},
		{"echo " + strings.Repeat("x", 4097), nil, "Command has a string over 4 KiB."},
		{strings.Repeat(strings.Repeat("x", 4000)+" ", 5), nil, "Command is over 16 KiB."},
	} {
		got, err := parseCommand(tc.line)
		if err != tc.err || !slices.Equal(got, tc.want) {
			t.Errorf("parseCommand(%.20q) = %q, %q, want %q, %q", tc.line, got, err, tc.want, tc.err)
		}
	}
}

func TestCheckSocketOrigin(t *testing.T) {
	for _, tc := range []struct {
		origin, site string
		secure, ok   bool
	}{
		{"http://lab.test:8080", "", false, true},
		{"http://LAB.test:8080", "same-origin", false, true},
		{"https://lab.test:8080", "", true, true},
		{"https://lab.test:8080", "", false, true},
		{"http://lab.test:8080", "", true, false},
		{"", "", false, false},
		{"null", "", false, false},
		{"http://evil.test", "", false, false},
		{"http://lab.test:8081", "", false, false},
		{"http://lab.test:8080", "cross-site", false, false},
		{"http://lab.test:8080", "same-site", false, false},
		{"ftp://lab.test:8080", "", false, false},
		{"http://lab.test:8080/path", "", false, false},
	} {
		r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "http://lab.test:8080/x", nil)
		if tc.origin != "" {
			r.Header.Set("Origin", tc.origin)
		}
		if tc.site != "" {
			r.Header.Set("Sec-Fetch-Site", tc.site)
		}
		if err := checkSocketOrigin(r, tc.secure); (err == nil) != tc.ok {
			t.Errorf("checkSocketOrigin(%q, %q, secure %t) = %v, want ok %t", tc.origin, tc.site, tc.secure, err, tc.ok)
		}
	}
}

func TestTerminalPage(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab, cluster := withTerminalLab(api)
	admin := signedInAs(t, api, adminEmail)
	svc := cluster.services[0]
	drawer := servicesURL(lab) + "/" + svc.id
	serviceTerminal := drawer + "/terminal"
	taskTerminal := "/projects/" + lab.id + "/tasks/task1/terminal"

	// The drawer links to the service's terminal, and to each running
	// task's, with the service, which names it.
	rec := admin.get(drawer)
	checkHTML(t, "GET the drawer", rec, `<a href="`+serviceTerminal+`" class="link">Terminal</a>`,
		`<a href="`+taskTerminal+`?service=`+svc.id+`" class="btn btn-sm btn-ghost">Terminal<span class="sr-only"> in hello_web.1</span></a>`,
		`<a href="/projects/`+lab.id+`/tasks/task2/terminal?service=`+svc.id+`" class="btn btn-sm btn-ghost">`)
	if strings.Contains(rec.Body.String(), "/tasks/task3/terminal") {
		t.Error("GET the drawer: task3, which is starting, has a terminal's link")
	}

	// The service's terminal: the command's form, /bin/sh at first, and
	// the terminal, which opens its WebSocket, the UI's.
	rec = admin.get(serviceTerminal)
	checkPage(t, "GET the service's terminal", rec, http.StatusOK, "Terminal in", "the command runs there, as Docker")
	checkHTML(t, "GET the service's terminal", rec, `<title>Terminal in hello_web · Lab · myLab</title>`,
		`<form method="get" action="`+serviceTerminal+`" class="panel max-w-md space-y-8 p-4">`,
		`<input id="command" name="command" type="text" value="/bin/sh" class="field" autocomplete="off" autocapitalize="none" spellcheck="false"`,
		`<link rel="stylesheet" href="`+staticPath("vendor/xterm.css")+`">`,
		`<script type="module" src="`+staticPath("container-terminal.js")+`"></script>`,
		`<container-terminal socket="`+serviceTerminal+`/session" command="[&#34;/bin/sh&#34;]"`,
		`data-lost="The connection closed before the session's end."`,
		`<a href="`+serviceTerminal+`?command=%2Fbin%2Fsh" class="btn btn-secondary btn-sm" data-reconnect hidden>Reconnect</a>`,
		`<div data-screen class="panel h-[60vh] min-h-64 overflow-hidden p-2"></div>`,
		`<a href="`+drawer+`" class="link">The service</a>`,
		`<a href="/projects/`+lab.id+`/container-sessions" class="link">Container sessions</a>`)

	// A task's terminal, which its service names, with its node; the
	// command splits as a shell's words do, and runs as they are. Without
	// the service, the task's ID names it.
	rec = admin.get(taskTerminal + "?service=" + svc.id + "&command=" + url.QueryEscape(`sh -c 'echo "$HOSTNAME"'`))
	checkHTML(t, "GET task1's terminal", rec, `<title>Terminal in hello_web.1 · Lab · myLab</title>`,
		`On <span class="font-mono text-code-02">vm-1</span>`,
		`<form method="get" action="`+taskTerminal+`"`, `<input type="hidden" name="service" value="`+svc.id+`">`,
		`<container-terminal socket="`+taskTerminal+`/session" command="[&#34;sh&#34;,&#34;-c&#34;,&#34;echo \&#34;$HOSTNAME\&#34;&#34;]"`,
		`<a href="`+taskTerminal+`?command=sh+-c+%27echo+%22%24HOSTNAME%22%27&amp;service=`+svc.id+`" class="btn btn-secondary btn-sm" data-reconnect hidden>`)
	checkHTML(t, "GET task1's terminal, without its service", admin.get(taskTerminal),
		`<title>Terminal in task task1 · Lab · myLab</title>`)
	// Container sessions is the current link of a task's terminal, and
	// Cluster of a service's.
	checkHTML(t, "GET task1's terminal", rec,
		`<a href="/projects/`+lab.id+`/container-sessions" class="sidenav-link" aria-current="page">`)

	// A command that the API would refuse is an error, without the
	// terminal; an empty one is /bin/sh.
	rec = admin.get(serviceTerminal + "?command=" + url.QueryEscape(`echo "oops`))
	checkPage(t, "GET the terminal of a command that's wrong", rec, http.StatusUnprocessableEntity,
		"Terminal not opened.", "Command has a quote that isn't closed.")
	if strings.Contains(rec.Body.String(), "<container-terminal") {
		t.Error("GET the terminal of a command that's wrong: it has the terminal")
	}
	checkHTML(t, "GET the terminal of an empty command", admin.get(serviceTerminal+"?command="),
		`command="[&#34;/bin/sh&#34;]"`, `value="" class="field"`)

	// A service that's gone goes to the Cluster page, for those who see
	// the cluster.
	rec = admin.get(servicesURL(lab) + "/svc9gone00000000000000000/terminal")
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != clusterURL(lab) {
		t.Errorf("GET a gone service's terminal: %d to %q, want 303 to the Cluster page", rec.Code, rec.Header().Get("Location"))
	}

	// The monitor may see the cluster, but open no sessions: no links,
	// and the 403 page.
	monitor := signedInAs(t, api, monitorEmail)
	if body := monitor.get(drawer).Body.String(); strings.Contains(body, "/terminal") || strings.Contains(body, "Container sessions") {
		t.Error("GET the drawer, as the monitor: a terminal's link")
	}
	checkPage(t, "GET the terminal, as the monitor", monitor.get(serviceTerminal), http.StatusForbidden,
		"Opening a terminal in a container requires the permission container_sessions.create.")
}

// terminalServer is the UI, served over TCP, as WebSockets need, with
// api as its API.
func terminalServer(t *testing.T, api *fakeAPI) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(Handler(Config{API: api}, slog.New(slog.DiscardHandler)))
	t.Cleanup(srv.Close)
	return srv
}

// terminalConn is a browser's WebSocket of a terminal.
type terminalConn struct {
	t    *testing.T
	conn *websocket.Conn
}

// dialTerminal opens the WebSocket of the terminal at path, on srv, with
// the session of token, if it's not "", from origin, offering the
// subprotocol, as the terminal's script does.
func dialTerminal(t *testing.T, srv *httptest.Server, path, token, origin string) (*terminalConn, error) {
	t.Helper()
	h := http.Header{}
	if token != "" {
		h.Set("Cookie", sessionCookie+"="+token)
	}
	if origin != "" {
		h.Set("Origin", origin)
	}
	conn, _, err := dialSocket(t, srv, path, h, sessionSubprotocol)
	if err != nil {
		return nil, err
	}
	return &terminalConn{t: t, conn: conn}, nil
}

// dialSocket opens a WebSocket of the UI's at path, on srv, with h, offering
// the subprotocols, and returns it, or the handshake's status when it fails.
func dialSocket(t *testing.T, srv *httptest.Server, path string, h http.Header, subprotocols ...string) (*websocket.Conn, int, error) {
	t.Helper()
	conn, resp, err := websocket.Dial(t.Context(), "ws"+strings.TrimPrefix(srv.URL, "http")+path,
		&websocket.DialOptions{HTTPHeader: h, Subprotocols: subprotocols})
	status := 0
	if resp != nil {
		status = resp.StatusCode
		if resp.Body != nil {
			_ = resp.Body.Close()
		}
	}
	if err != nil {
		return nil, status, err
	}
	t.Cleanup(func() { _ = conn.CloseNow() })
	return conn, status, nil
}

// openTerminal opens the terminal at path as the user of token, and sends
// open with command, at 80 by 24.
func openTerminal(t *testing.T, srv *httptest.Server, path, token string, command ...string) *terminalConn {
	t.Helper()
	tc, err := dialTerminal(t, srv, path, token, srv.URL)
	if err != nil {
		t.Fatalf("dial %s: %v", path, err)
	}
	tc.sendJSON(map[string]any{"type": "open", "command": command, "tty": true, "cols": 80, "rows": 24})
	return tc
}

func (tc *terminalConn) sendJSON(v any) {
	tc.t.Helper()
	b, _ := json.Marshal(v)
	if err := tc.conn.Write(tc.t.Context(), websocket.MessageText, b); err != nil {
		tc.t.Fatalf("send %s: %v", b, err)
	}
}

func (tc *terminalConn) input(text string) {
	tc.t.Helper()
	if err := tc.conn.Write(tc.t.Context(), websocket.MessageBinary, append([]byte{0}, text...)); err != nil {
		tc.t.Fatalf("type %q: %v", text, err)
	}
}

// terminalEnd is the end of a session, as the terminal gets it.
type testTerminalEnd struct {
	Type     string `json:"type"`
	Reason   string `json:"reason"`
	ExitCode *int   `json:"exit_code"`
	Error    *struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
	SessionID string `json:"session_id"`
	Notice    string `json:"notice"`
	Text      string `json:"text"`
}

// next returns the next text message, and the output that came before it,
// or, with text "", the output until the WebSocket closed, and its close
// status.
func (tc *terminalConn) next() (msg testTerminalEnd, output string, status websocket.StatusCode) {
	tc.t.Helper()
	ctx, cancel := context.WithTimeout(tc.t.Context(), 5*time.Second)
	defer cancel()
	var out strings.Builder
	for {
		typ, data, err := tc.conn.Read(ctx)
		if err != nil {
			return testTerminalEnd{}, out.String(), websocket.CloseStatus(err)
		}
		if typ == websocket.MessageBinary {
			if len(data) == 0 || data[0] != 1 {
				tc.t.Fatalf("output on channel %v, want 1", data)
			}
			out.Write(data[1:])
			continue
		}
		if err := json.Unmarshal(data, &msg); err != nil {
			tc.t.Fatalf("a text message that isn't JSON: %s", data)
		}
		return msg, out.String(), 0
	}
}

// until reads output until it has want.
func (tc *terminalConn) until(want string) {
	tc.t.Helper()
	ctx, cancel := context.WithTimeout(tc.t.Context(), 5*time.Second)
	defer cancel()
	var out strings.Builder
	for !strings.Contains(out.String(), want) {
		typ, data, err := tc.conn.Read(ctx)
		if err != nil || typ != websocket.MessageBinary {
			tc.t.Fatalf("output %q, then %v, %v, want %q", out.String(), typ, err, want)
		}
		out.Write(data[1:])
	}
}

// expectEnd reads the session's end, and its close, and checks that its
// reason is reason, and that its notice and its text have text.
func (tc *terminalConn) expectEnd(name, reason, text string) testTerminalEnd {
	tc.t.Helper()
	end, _, _ := tc.next()
	if end.Type != "end" || end.Reason != reason || !strings.Contains(end.Notice, html.EscapeString(text)) ||
		!strings.Contains(end.Text, text) {
		tc.t.Errorf("%s: %+v, want the end %s, with %q", name, end, reason, text)
	}
	if _, _, status := tc.next(); status != websocket.StatusNormalClosure {
		tc.t.Errorf("%s: closed with %v, want 1000", name, status)
	}
	return end
}

func TestTerminalSession(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab, cluster := withTerminalLab(api)
	srv := terminalServer(t, api)
	token := api.signIn(operatorEmail)
	svc := cluster.services[0]
	taskSocket := "/projects/" + lab.id + "/tasks/task1/terminal/session"

	// A shell in task1: started, then what's typed comes back, a resize
	// reaches it, and exit 3 ends it, with its code.
	tc := openTerminal(t, srv, taskSocket, token, "/bin/sh")
	if msg, _, _ := tc.next(); msg.Type != "started" || msg.SessionID == "" {
		t.Fatalf("open: %+v, want started", msg)
	}
	tc.input("echo hi\r")
	tc.until("echo hi\r")
	tc.sendJSON(map[string]any{"type": "resize", "cols": 120, "rows": 40})
	tc.until("resized to 120x40")
	tc.input("exit 3\r")
	end := tc.expectEnd("exit 3", "exited", "The process exited with code 3.")
	if end.ExitCode == nil || *end.ExitCode != 3 ||
		end.Text != "The session ended. The process exited with code 3." ||
		!strings.HasPrefix(end.Notice, `<div role="status" class="notice notice-info">`) {
		t.Errorf("exit 3: %+v", end)
	}
	sess := lab.containerSessions[0]
	if sess.taskID != "task1" || !slices.Equal(sess.command, []string{"/bin/sh"}) || sess.cols != 120 || sess.rows != 40 ||
		sess.reason != "exited" || *sess.exitCode != 3 {
		t.Errorf("the session: %+v", sess)
	}
	// The API got the browser's Origin, and the session's token.
	calls := api.callsTo("/projects/" + lab.id + "/tasks/task1/session")
	if h := calls[0].header; h.Get("Origin") != srv.URL || h.Get("Authorization") != "Bearer "+token ||
		h.Get("Sec-WebSocket-Protocol") != sessionSubprotocol || h.Get("Cookie") != "" {
		t.Errorf("the API's handshake: %v", h)
	}

	// A service's: its running task with the lowest slot.
	tc = openTerminal(t, srv, servicesURL(lab)+"/"+svc.id+"/terminal/session", token)
	tc.next()
	tc.input("exit 0\r")
	tc.expectEnd("exit 0", "exited", "The process exited with code 0.")
	if s := lab.containerSessions[1]; s.taskID != "task1" || s.serviceName != "hello_web" {
		t.Errorf("the service's session: %+v", s)
	}

	// The terminal closes, as when its page does: the session ends.
	tc = openTerminal(t, srv, taskSocket, token)
	tc.next()
	_ = tc.conn.Close(websocket.StatusNormalClosure, "")
	waitFor(t, "the closed session's end", func() bool {
		api.mu.Lock()
		defer api.mu.Unlock()
		return lab.containerSessions[2].reason == "client_closed"
	})

	// The API's WebSocket drops without the end, as when the master stops
	// abruptly: the terminal says so.
	tc = openTerminal(t, srv, taskSocket, token)
	tc.next()
	tc.input("cut\r")
	end, _, _ = tc.next()
	if end.Type != "end" || end.Error == nil || end.Error.Code != "connection_lost" ||
		!strings.Contains(end.Text, "The connection to the master broke before the session's end.") {
		t.Errorf("cut: %+v", end)
	}
	if _, _, status := tc.next(); status != websocket.StatusInternalError {
		t.Errorf("cut: closed with %v, want 1011", status)
	}
}

func TestTerminalSessionRefused(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab, cluster := withTerminalLab(api)
	srv := terminalServer(t, api)
	token := api.signIn(operatorEmail)
	project := "/projects/" + lab.id
	before := len(api.callsTo(project + "/tasks/task1/session"))

	// Another site's page, or a handshake without an Origin, is refused
	// before it reaches the API.
	for _, tc := range []struct{ name, origin, site string }{
		{"another origin", "http://evil.test", ""},
		{"another port", strings.Replace(srv.URL, "127.0.0.1:", "127.0.0.1:1", 1), ""},
		{"no Origin", "", ""},
		{"a cross-site fetch", srv.URL, "cross-site"},
	} {
		h := http.Header{"Cookie": {sessionCookie + "=" + token}}
		if tc.origin != "" {
			h.Set("Origin", tc.origin)
		}
		if tc.site != "" {
			h.Set("Sec-Fetch-Site", tc.site)
		}
		if _, status, err := dialSocket(t, srv, project+"/tasks/task1/terminal/session", h, sessionSubprotocol); err == nil ||
			status != http.StatusForbidden {
			t.Errorf("%s: %d, %v, want a 403", tc.name, status, err)
		}
	}
	if n := len(api.callsTo(project + "/tasks/task1/session")); n != before {
		t.Errorf("the refused handshakes reached the API %d times", n-before)
	}

	// Without the subprotocol, the WebSocket closes at once.
	conn, _, err := dialSocket(t, srv, project+"/tasks/task1/terminal/session",
		http.Header{"Origin": {srv.URL}, "Cookie": {sessionCookie + "=" + token}})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := conn.Read(t.Context()); websocket.CloseStatus(err) != websocket.StatusPolicyViolation {
		t.Errorf("without the subprotocol: %v, want 1008", err)
	}

	// What the API refuses ends the session at once, with why.
	for _, tc := range []struct {
		name, path, token, code, text string
	}{
		{"signed out", "/tasks/task1", "", "unauthenticated", "Sign in again"},
		{"ended session", "/tasks/task1", "mls_gone", "unauthenticated", "Sign in again"},
		{"a starting task", "/tasks/task3", token, "task_not_running", "The task isn't running."},
		{"an unknown task", "/tasks/task9", token, "task_not_found", "The cluster has no task with this ID"},
		{"a service without running tasks", "/services/" + cluster.services[1].id, token, "no_running_task",
			"The service has no running task"},
		{"an unknown service", "/services/svc9gone00000000000000000", token, "service_not_found",
			"The cluster no longer has the service."},
		{"the monitor", "/tasks/task1", api.signIn(monitorEmail), "session_not_opened",
			"Opening a terminal in a container requires the permission container_sessions.create."},
	} {
		tconn, err := dialTerminal(t, srv, project+tc.path+"/terminal/session", tc.token, srv.URL)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		end := tconn.expectEnd(tc.name, "error", tc.text)
		if end.Error == nil || end.Error.Code != tc.code {
			t.Errorf("%s: the error %+v, want %s", tc.name, end.Error, tc.code)
		}
	}

	// The 6th active session of a user is one too many.
	for range 5 {
		openTerminal(t, srv, project+"/tasks/task2/terminal/session", token).next()
	}
	tc := openTerminal(t, srv, project+"/tasks/task2/terminal/session", token)
	tc.expectEnd("the 6th session", "error", "You have as many container sessions open as you may")
	// A cluster that's down says why.
	lab.cluster = nil
	tc = openTerminal(t, srv, project+"/tasks/task2/terminal/session", api.signIn(adminEmail))
	tc.expectEnd("a cluster that's down", "error", "The cluster is unavailable.")
}

// waitFor waits up to 5 seconds for cond.
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); !cond(); {
		if time.Now().After(deadline) {
			t.Fatalf("%s: not within 5 seconds", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
