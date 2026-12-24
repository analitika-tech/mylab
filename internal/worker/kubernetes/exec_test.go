package kubernetes

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/remotecommand"
	"k8s.io/client-go/rest"
	"k8s.io/streaming/pkg/httpstream"
	"k8s.io/streaming/pkg/httpstream/spdy"

	"github.com/analitika-tech/myLab/protocol"
	"github.com/analitika-tech/myLab/protocol/mux"
)

// apiServer is a fake API server: the pod web/db-0, whose container app
// runs and whose container stopped doesn't, whose init container wait runs
// and whose init container setup ended, and its exec, over SPDY,
// v4.channel.k8s.io, and over WebSocket, v5.channel.k8s.io, unless it
// refuses WebSocket's upgrade. Its exec answers out:<stdin> on stdout,
// err! on stderr, and the exit code 3 without a TTY.
type apiServer struct {
	t         *testing.T
	websocket bool
	// forbidden answers the exec's upgrade with a 403, as RBAC does.
	forbidden bool

	mu      sync.Mutex
	upgrade []string
	resizes []string
	// containers are the containers that the execs named.
	containers []string
}

func (a *apiServer) record(s *[]string, v string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	*s = append(*s, v)
}

func (a *apiServer) seen(s *[]string) []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]string(nil), *s...)
}

func (a *apiServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/api/v1/namespaces/web/pods/db-0":
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(corev1.Pod{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Pod"},
			ObjectMeta: metav1.ObjectMeta{Name: "db-0", Namespace: "web"},
			Status: corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{
				{Name: "app", State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}},
				{Name: "stopped", State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{}}},
			}, InitContainerStatuses: []corev1.ContainerStatus{
				{Name: "setup", State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{Reason: "Completed"}}},
				{Name: "wait", State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}},
			}}})
	case "/api/v1/namespaces/web/pods/db-0/exec":
		a.record(&a.containers, r.URL.Query().Get("container"))
		if a.forbidden {
			a.record(&a.upgrade, "forbidden")
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			_ = json.NewEncoder(w).Encode(metav1.Status{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Status"},
				Status: metav1.StatusFailure, Reason: metav1.StatusReasonForbidden, Code: http.StatusForbidden,
				Message: `pods "db-0" is forbidden: User "system:serviceaccount:mylab-system:mylab-worker" cannot create resource "pods/exec"`})
			return
		}
		if strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
			if !a.websocket {
				a.record(&a.upgrade, "websocket refused")
				http.Error(w, "this API server doesn't upgrade to WebSocket", http.StatusBadRequest)
				return
			}
			a.record(&a.upgrade, "websocket")
			a.serveWebSocket(w, r)
			return
		}
		a.record(&a.upgrade, "spdy")
		a.serveSPDY(w, r)
	default:
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_ = json.NewEncoder(w).Encode(metav1.Status{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Status"},
			Status: metav1.StatusFailure, Reason: metav1.StatusReasonNotFound, Code: http.StatusNotFound,
			Message: `pods "` + r.URL.Path + `" not found`, Details: &metav1.StatusDetails{Kind: "pods"}})
	}
}

// exitStatus is the error channel's status of an exit code.
func exitStatus(code int) []byte {
	s := metav1.Status{Status: metav1.StatusSuccess}
	if code != 0 {
		s = metav1.Status{Status: metav1.StatusFailure, Reason: remotecommand.NonZeroExitCodeReason,
			Details: &metav1.StatusDetails{Causes: []metav1.StatusCause{{Type: remotecommand.ExitCodeCauseType,
				Message: strconv.Itoa(code)}}}}
	}
	b, _ := json.Marshal(s)
	return b
}

// serveSPDY serves an exec over SPDY, as the kubelet does.
func (a *apiServer) serveSPDY(w http.ResponseWriter, r *http.Request) {
	if _, err := httpstream.Handshake(r, w, []string{remotecommand.StreamProtocolV4Name}); err != nil {
		a.t.Errorf("the SPDY handshake: %v", err)
		return
	}
	type stream struct {
		s     httpstream.Stream
		reply <-chan struct{}
	}
	streams := make(chan stream, 8)
	conn := spdy.NewResponseUpgrader().UpgradeResponse(w, r, func(s httpstream.Stream, reply <-chan struct{}) error {
		streams <- stream{s, reply}
		return nil
	})
	if conn == nil {
		a.t.Error("the SPDY upgrade failed")
		return
	}
	defer func() { _ = conn.Close() }()
	byType := map[string]httpstream.Stream{}
	timeout := time.After(5 * time.Second)
	for len(byType) < 4 {
		select {
		case s := <-streams:
			<-s.reply
			byType[s.s.Headers().Get(corev1.StreamType)] = s.s
		case <-timeout:
			a.t.Errorf("the client opened the streams %v", byType)
			return
		}
	}
	in, _ := io.ReadAll(byType[corev1.StreamTypeStdin])
	_, _ = byType[corev1.StreamTypeStdout].Write([]byte("out:" + string(in)))
	_, _ = byType[corev1.StreamTypeStderr].Write([]byte("err!"))
	_ = byType[corev1.StreamTypeStdout].Close()
	_ = byType[corev1.StreamTypeStderr].Close()
	_, _ = byType[corev1.StreamTypeError].Write(exitStatus(3))
	_ = byType[corev1.StreamTypeError].Close()
	select {
	case <-conn.CloseChan():
	case <-time.After(5 * time.Second):
	}
}

// serveWebSocket serves an exec with a TTY over WebSocket,
// v5.channel.k8s.io: each message is a channel's byte, then its data.
func (a *apiServer) serveWebSocket(w http.ResponseWriter, r *http.Request) {
	c, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{remotecommand.StreamProtocolV5Name}})
	if err != nil {
		a.t.Errorf("the WebSocket's upgrade: %v", err)
		return
	}
	defer func() { _ = c.CloseNow() }()
	ctx := r.Context()
	var stdin []byte
read:
	for {
		_, msg, err := c.Read(ctx)
		if err != nil {
			return
		}
		if len(msg) == 0 {
			continue
		}
		switch msg[0] {
		case 0:
			stdin = append(stdin, msg[1:]...)
		case 4:
			var size struct{ Width, Height int }
			_ = json.Unmarshal(msg[1:], &size)
			a.record(&a.resizes, strings.Join([]string{itoa(size.Width), itoa(size.Height)}, "x"))
		case 255:
			if len(msg) > 1 && msg[1] == 0 {
				break read
			}
		}
	}
	_ = c.Write(ctx, websocket.MessageBinary, append([]byte{1}, "out:"+string(stdin)...))
	_ = c.Write(ctx, websocket.MessageBinary, append([]byte{3}, exitStatus(0)...))
	_ = c.Close(websocket.StatusNormalClosure, "")
}

func itoa(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}

// execDriver returns a driver whose clients reach the fake API server,
// with its log, and the master's end of a connection to it.
func execDriver(t *testing.T, a *apiServer) (*mux.Mux, *syncBuffer) {
	t.Helper()
	srv := httptest.NewServer(a)
	t.Cleanup(srv.Close)
	log := &syncBuffer{}
	d := New(Options{Log: slog.New(slog.NewTextHandler(log, &slog.HandlerOptions{Level: slog.LevelDebug}))})
	clients, err := d.newClients(&rest.Config{Host: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	d.mu.Lock()
	d.clients, d.state = clients, protocol.KubernetesReady
	d.mu.Unlock()
	return connect(t, d), log
}

// syncBuffer is a buffer that the log writes to from several goroutines.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// runExec opens an exec, sends its inputs, or runs those that are funcs,
// in order, and returns its output, stream by stream, and its end.
func runExec(t *testing.T, m *mux.Mux, req protocol.KubeExecRequest, inputs ...any) (map[string]string, protocol.SessionEnd, error) {
	t.Helper()
	st, err := mux.Open(ctx(t), m, protocol.K8sExec, req)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	first, err := st.Recv()
	if err != nil {
		return nil, protocol.SessionEnd{}, err
	}
	if !first.Started {
		t.Fatalf("the first item is %+v", first)
	}
	for _, in := range inputs {
		if f, ok := in.(func()); ok {
			f()
			continue
		}
		if err := st.Send(in); err != nil {
			t.Fatal(err)
		}
	}
	out := map[string]string{}
	for {
		item, err := st.Recv()
		if errors.Is(err, io.EOF) {
			end, err := st.End()
			return out, end, err
		}
		if err != nil {
			return out, protocol.SessionEnd{}, err
		}
		out[item.Stream] += string(item.Data)
	}
}

// An API server that refuses WebSocket's upgrade gets the exec over SPDY,
// which the log says at DEBUG; the exit code comes back.
func TestExecFallsBackToSPDY(t *testing.T) {
	a := &apiServer{t: t}
	m, log := execDriver(t, a)
	out, end, err := runExec(t, m, protocol.KubeExecRequest{Namespace: "web", Pod: "db-0", Container: "app",
		Command: []string{"cat"}}, protocol.SessionInput{Data: []byte("ping")}, protocol.SessionInput{EOF: true})
	if err != nil {
		t.Fatal(err)
	}
	if out[protocol.SessionStdout] != "out:ping" || out[protocol.SessionStderr] != "err!" || end.ExitCode != 3 {
		t.Errorf("the exec's output is %q, its end %+v", out, end)
	}
	if got := a.seen(&a.upgrade); strings.Join(got, ",") != "websocket refused,spdy" {
		t.Errorf("the API server saw %q", got)
	}
	if !strings.Contains(log.String(), "protocol=spdy") {
		t.Errorf("the log doesn't say SPDY:\n%s", log.String())
	}
}

// Over WebSocket, an exec with a TTY gets its size, its resizes, its input,
// and its output.
func TestExecOverWebSocket(t *testing.T) {
	a := &apiServer{t: t, websocket: true}
	m, log := execDriver(t, a)
	out, end, err := runExec(t, m, protocol.KubeExecRequest{Namespace: "web", Pod: "db-0", Container: "app",
		Command: []string{"sh"}, TTY: true, Size: &protocol.TermSize{Cols: 80, Rows: 24}},
		protocol.SessionInput{Resize: &protocol.TermSize{Cols: 120, Rows: 40}}, func() {
			// The resizes and the input go on streams of their own: the
			// resize first.
			deadline := time.Now().Add(5 * time.Second)
			for time.Now().Before(deadline) && !slices.Contains(a.seen(&a.resizes), "120x40") {
				time.Sleep(10 * time.Millisecond)
			}
		}, protocol.SessionInput{Data: []byte("ping")}, protocol.SessionInput{EOF: true})
	if err != nil {
		t.Fatal(err)
	}
	if out[protocol.SessionStdout] != "out:ping" || out[protocol.SessionStderr] != "" || end.ExitCode != 0 {
		t.Errorf("the exec's output is %q, its end %+v", out, end)
	}
	if got := a.seen(&a.upgrade); strings.Join(got, ",") != "websocket" {
		t.Errorf("the API server saw %q", got)
	}
	// The latest size wins: a resize that comes before the stream took
	// the first size replaces it.
	if got := a.seen(&a.resizes); len(got) == 0 || got[len(got)-1] != "120x40" {
		t.Errorf("the resizes are %q, want the last 120x40", got)
	}
	if !strings.Contains(log.String(), "protocol=websocket") {
		t.Errorf("the log doesn't say WebSocket:\n%s", log.String())
	}
}

// An exec is refused before it starts: bad requests, a missing pod or
// container, and a container that doesn't run, as an init container that
// ended.
func TestExecRefused(t *testing.T) {
	a := &apiServer{t: t}
	m, _ := execDriver(t, a)
	for _, tt := range []struct {
		req  protocol.KubeExecRequest
		code string
	}{
		{protocol.KubeExecRequest{Namespace: "web", Pod: "db-0", Container: "app"}, protocol.CodeBadRequest},
		{protocol.KubeExecRequest{Namespace: "web", Pod: "db-0", Container: "app", Command: []string{"sh"}, TTY: true},
			protocol.CodeBadRequest},
		{protocol.KubeExecRequest{Namespace: "web", Pod: "gone", Container: "app", Command: []string{"sh"}}, protocol.CodeNotFound},
		{protocol.KubeExecRequest{Namespace: "web", Pod: "db-0", Container: "nope", Command: []string{"sh"}}, protocol.CodeNotFound},
		{protocol.KubeExecRequest{Namespace: "web", Pod: "db-0", Container: "stopped", Command: []string{"sh"}}, protocol.CodeConflict},
		{protocol.KubeExecRequest{Namespace: "web", Pod: "db-0", Container: "setup", Command: []string{"sh"}}, protocol.CodeConflict},
	} {
		_, _, err := runExec(t, m, tt.req)
		if code(err) != tt.code {
			t.Errorf("exec %+v = %v, want %s", tt.req, err, tt.code)
		}
	}
	if got := a.seen(&a.upgrade); len(got) != 0 {
		t.Errorf("a refused exec reached the exec's endpoint: %q", got)
	}
}

// A running init container takes an exec, with its input, as kubectl exec
// -c does (#221).
func TestExecInInitContainer(t *testing.T) {
	a := &apiServer{t: t}
	m, _ := execDriver(t, a)
	out, end, err := runExec(t, m, protocol.KubeExecRequest{Namespace: "web", Pod: "db-0", Container: "wait",
		Command: []string{"sh", "-c", "cat > /tmp/go"}}, protocol.SessionInput{Data: []byte("go")}, protocol.SessionInput{EOF: true})
	if err != nil {
		t.Fatal(err)
	}
	if out[protocol.SessionStdout] != "out:go" || end.ExitCode != 3 {
		t.Errorf("the exec's output is %q, its end %+v", out, end)
	}
	if got := a.seen(&a.containers); strings.Join(got, ",") != "wait,wait" {
		t.Errorf("the execs named the containers %q, want wait's, over WebSocket, then SPDY", got)
	}
}

// An exec that RBAC forbids is cluster_forbidden, at once: SPDY would be
// forbidden too.
func TestExecForbidden(t *testing.T) {
	a := &apiServer{t: t, forbidden: true}
	m, _ := execDriver(t, a)
	_, _, err := runExec(t, m, protocol.KubeExecRequest{Namespace: "web", Pod: "db-0", Container: "app", Command: []string{"sh"}})
	if code(err) != protocol.CodeClusterForbidden || !strings.Contains(err.Error(), `cannot create resource "pods/exec"`) {
		t.Errorf("a forbidden exec = %v, want cluster_forbidden", err)
	}
	if got := a.seen(&a.upgrade); strings.Join(got, ",") != "forbidden" {
		t.Errorf("the API server saw %q, want one forbidden upgrade", got)
	}
}
