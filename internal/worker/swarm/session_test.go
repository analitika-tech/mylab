package swarm_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/analitika-tech/mylab/internal/worker/driver"
	"github.com/analitika-tech/mylab/internal/worker/swarm"
	"github.com/analitika-tech/mylab/internal/worker/swarm/swarmtest"
	"github.com/analitika-tech/mylab/protocol"
	"github.com/analitika-tech/mylab/protocol/mux"
	"github.com/analitika-tech/mylab/protocol/mux/muxtest"
)

// The recorded task of rec_web, and its container.
const (
	recTask      = "ivn5ve6yfkdmpxeha5kbwllb0"
	recContainer = "c073a0328509e055f68bfc3487abbbacb8144ece81eb2d8ea784bf36a17effad"
)

// sessionQuerier is a querier on the recorded engine, with rec_web's
// running container, whose driver logs to log, and an empty PATH: the
// handlers run no program.
func sessionQuerier(t *testing.T, log *syncBuffer) *querier {
	t.Helper()
	t.Setenv("PATH", "")
	e := swarmtest.Start(t)
	if err := e.Replay("swarmtest/testdata/lab"); err != nil {
		t.Fatal(err)
	}
	e.AddContainer(swarmtest.Container{ID: recContainer, TaskID: recTask, Running: true})
	opts := swarm.Options{Host: e.Host(), DockerCLI: "/nonexistent/docker"}
	if log != nil {
		opts.Log = slog.New(slog.NewTextHandler(log, nil))
	}
	d, err := swarm.New(opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	return &querier{t: t, engine: e, master: serve(t, d)}
}

// serve serves the driver's commands to the master's end that it returns.
func serve(t *testing.T, d *swarm.Driver) *mux.Mux {
	t.Helper()
	a, b := muxtest.Pipe()
	worker, master := mux.New(a, mux.Options{}), mux.New(b, mux.Options{})
	driver.Register(worker, d.Commands())
	ctx, cancel := context.WithCancel(context.Background())
	go func() { _ = worker.Run(ctx) }()
	go func() { _ = master.Run(ctx) }()
	t.Cleanup(cancel)
	return master
}

type session = mux.Stream[protocol.SessionOutput, protocol.SessionEnd]

// open opens a session, and waits for its started item.
func open(ctx context.Context, q *querier, req protocol.SessionRequest) (*session, error) {
	q.t.Helper()
	st, err := mux.Open(ctx, q.master, protocol.ContainerSession, req)
	if err != nil {
		q.t.Fatal(err)
	}
	first, err := st.Recv()
	if err != nil {
		return nil, err
	}
	if !first.Started {
		q.t.Fatalf("the first item is %+v", first)
	}
	return st, nil
}

// rest reads the session's output to its end: the data of each stream, in
// order, and the end.
func rest(t *testing.T, st *session) ([]string, protocol.SessionEnd, error) {
	t.Helper()
	var out []string
	for {
		item, err := st.Recv()
		if errors.Is(err, io.EOF) {
			end, err := st.End()
			return out, end, err
		}
		if err != nil {
			return out, protocol.SessionEnd{}, err
		}
		out = append(out, item.Stream+" "+string(item.Data))
	}
}

func ttyRequest(command ...string) protocol.SessionRequest {
	return protocol.SessionRequest{TaskID: recTask, ContainerID: recContainer, Command: command, TTY: true,
		User: "nobody", Workdir: "/tmp", Size: &protocol.TermSize{Cols: 80, Rows: 24}}
}

// A TTY session relays its input to the exec, and its output back; a
// resize reaches the exec's TTY; the exit code is the exec's. The exec has
// the exact argv, no shell around it, and isn't privileged.
func TestSessionTTY(t *testing.T) {
	q := sessionQuerier(t, nil)
	q.engine.SetExec(func(s *swarmtest.ExecSession) {
		buf := make([]byte, 1024)
		for {
			n, err := s.Read(buf)
			if n > 0 {
				_, _ = s.Write(buf[:n])
				if bytes.Contains(buf[:n], []byte("bye")) {
					s.Exit(3)
					return
				}
			}
			if err != nil {
				return
			}
		}
	})
	st, err := open(timeout(t), q, ttyRequest("sh", "-c", "echo $0; cat", "a b"))
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Send(protocol.SessionInput{Data: []byte("hello\r")}); err != nil {
		t.Fatal(err)
	}
	if item, err := st.Recv(); err != nil || item.Stream != "stdout" || string(item.Data) != "hello\r" {
		t.Fatalf("the echo is %+v, %v", item, err)
	}
	for _, in := range []protocol.SessionInput{{Resize: &protocol.TermSize{Cols: 100, Rows: 30}}, {Data: []byte("bye")}} {
		if err := st.Send(in); err != nil {
			t.Fatal(err)
		}
	}
	out, end, err := rest(t, st)
	if err != nil || end.ExitCode != 3 || strings.Join(out, "") != "stdout bye" {
		t.Errorf("the session ended with %q, %+v, %v", out, end, err)
	}
	execs := q.engine.Execs()
	if len(execs) != 1 {
		t.Fatalf("the engine created %d execs", len(execs))
	}
	x := execs[0]
	c := x.Create
	if !slices.Equal(c.Cmd, []string{"sh", "-c", "echo $0; cat", "a b"}) || c.Privileged || len(c.Env) != 0 || !c.Tty ||
		!c.AttachStdin || !c.AttachStdout || !c.AttachStderr || c.User != "nobody" || c.WorkingDir != "/tmp" ||
		c.ConsoleSize == nil || *c.ConsoleSize != [2]uint{24, 80} || x.ContainerID != recContainer {
		t.Errorf("the exec is %+v", x)
	}
	if !slices.Equal(x.Resizes, [][2]int{{30, 100}}) {
		t.Errorf("the resizes are %v", x.Resizes)
	}
}

// Without a TTY, stdout and stderr come as their streams, and eof
// half-closes the connection, so that the command sees its stdin's end.
func TestSessionNoTTY(t *testing.T) {
	q := sessionQuerier(t, nil)
	q.engine.SetExec(func(s *swarmtest.ExecSession) {
		_, _ = s.Write([]byte("out"))
		_ = s.WriteStream(2, []byte("err"))
		in, _ := io.ReadAll(s)
		_, _ = s.Write([]byte("got " + string(in)))
	})
	st, err := open(timeout(t), q, protocol.SessionRequest{TaskID: recTask, ContainerID: recContainer,
		Command: []string{"cat"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, in := range []protocol.SessionInput{{Data: []byte("abc")}, {EOF: true}} {
		if err := st.Send(in); err != nil {
			t.Fatal(err)
		}
	}
	out, end, err := rest(t, st)
	if err != nil || end.ExitCode != 0 || !slices.Equal(out, []string{"stdout out", "stderr err", "stdout got abc"}) {
		t.Errorf("the session ended with %q, %+v, %v", out, end, err)
	}
	if c := q.engine.Execs()[0].Create; c.Tty || c.ConsoleSize != nil {
		t.Errorf("the exec is %+v", c)
	}
}

// The checks before any exec: a container of another task, or no task's,
// is not_found; an ID prefix, a name or a bad command is bad_request; a
// stopped container is conflict. None creates an exec.
func TestSessionChecks(t *testing.T) {
	q := sessionQuerier(t, nil)
	other := strings.Repeat("ab", 32)
	stopped := strings.Repeat("cd", 32)
	host := strings.Repeat("ef", 32)
	q.engine.AddContainer(swarmtest.Container{ID: other, TaskID: "jmgk9mmosxtl2a53ceb2c2p43", Running: true})
	q.engine.AddContainer(swarmtest.Container{ID: stopped, TaskID: recTask})
	q.engine.AddContainer(swarmtest.Container{ID: host, Running: true})
	req := func(f func(*protocol.SessionRequest)) protocol.SessionRequest {
		r := ttyRequest("sh")
		f(&r)
		return r
	}
	for name, tt := range map[string]struct {
		req  protocol.SessionRequest
		code string
	}{
		"another task's container": {req(func(r *protocol.SessionRequest) { r.ContainerID = other }), protocol.CodeNotFound},
		"a host's container":       {req(func(r *protocol.SessionRequest) { r.ContainerID = host }), protocol.CodeNotFound},
		"a container that's gone":  {req(func(r *protocol.SessionRequest) { r.ContainerID = strings.Repeat("0", 64) }), protocol.CodeNotFound},
		"an ID prefix":             {req(func(r *protocol.SessionRequest) { r.ContainerID = recContainer[:12] }), protocol.CodeBadRequest},
		"a name":                   {req(func(r *protocol.SessionRequest) { r.ContainerID = "rec_web.2.ivn5ve6yfkdmpxeha5kbwllb0" }), protocol.CodeBadRequest},
		"a task ID prefix":         {req(func(r *protocol.SessionRequest) { r.TaskID = recTask[:10] }), protocol.CodeBadRequest},
		"a stopped container":      {req(func(r *protocol.SessionRequest) { r.ContainerID = stopped }), protocol.CodeConflict},
		"no command":               {req(func(r *protocol.SessionRequest) { r.Command = nil }), protocol.CodeBadRequest},
		"65 strings":               {req(func(r *protocol.SessionRequest) { r.Command = make([]string, 65) }), protocol.CodeBadRequest},
		"a long string":            {req(func(r *protocol.SessionRequest) { r.Command = []string{strings.Repeat("x", 4097)} }), protocol.CodeBadRequest},
		"a long command": {req(func(r *protocol.SessionRequest) {
			r.Command = []string{strings.Repeat("x", 4096), strings.Repeat("x", 4096), strings.Repeat("x", 4096),
				strings.Repeat("x", 4096), "x"}
		}), protocol.CodeBadRequest},
		"a TTY without a size": {req(func(r *protocol.SessionRequest) { r.Size = nil }), protocol.CodeBadRequest},
		"a size of 0":          {req(func(r *protocol.SessionRequest) { r.Size = &protocol.TermSize{Cols: 0, Rows: 24} }), protocol.CodeBadRequest},
		"a size over 1,000":    {req(func(r *protocol.SessionRequest) { r.Size = &protocol.TermSize{Cols: 80, Rows: 1001} }), protocol.CodeBadRequest},
		"a size without a TTY": {req(func(r *protocol.SessionRequest) { r.TTY = false }), protocol.CodeBadRequest},
	} {
		_, err := open(timeout(t), q, tt.req)
		checkCode(t, name, err, tt.code)
	}
	if execs := q.engine.Execs(); len(execs) != 0 {
		t.Errorf("the checks created %d execs", len(execs))
	}
	for _, path := range q.engine.Calls() {
		if strings.HasSuffix(path, "/exec") {
			t.Errorf("the engine got %s", path)
		}
	}
}

// A consumer that grants no credits stops the worker reading the exec's
// output after 16 items; resuming loses nothing.
func TestSessionBackpressure(t *testing.T) {
	q := sessionQuerier(t, nil)
	const chunk, chunks = 32 << 10, 256 // 8 MiB
	var written atomic.Int64
	want := make([]byte, 0, chunk*chunks)
	for i := range chunks {
		want = append(want, bytes.Repeat([]byte{byte('a' + i%26)}, chunk)...)
	}
	q.engine.SetExec(func(s *swarmtest.ExecSession) {
		for i := range chunks {
			if _, err := s.Write(want[i*chunk : (i+1)*chunk]); err != nil {
				return
			}
			written.Add(chunk)
		}
	})
	st, err := open(timeout(t), q, ttyRequest("yes"))
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Second)
	if n := written.Load(); n >= int64(len(want)) {
		t.Fatal("the exec wrote all its output, though nobody took it")
	}
	var got []byte
	for {
		item, err := st.Recv()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if len(item.Data) > protocol.MaxSessionData {
			t.Fatalf("an item of %d bytes", len(item.Data))
		}
		got = append(got, item.Data...)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("%d bytes arrived, of %d", len(got), len(want))
	}
}

// sessionGoroutines counts the goroutines of the sessions' code.
func sessionGoroutines() int {
	buf := make([]byte, 1<<20)
	buf = buf[:runtime.Stack(buf, true)]
	n := 0
	for _, g := range strings.Split(string(buf), "\n\n") {
		if strings.Contains(g, "swarm.(*Driver).containerSession") || strings.Contains(g, "swarm.(*Driver).relay") ||
			strings.Contains(g, "swarm.relayRaw") || strings.Contains(g, "swarm.relayFrames") ||
			strings.Contains(g, "swarm.(*Driver).checkLinger") {
			n++
		}
	}
	return n
}

// Cancelling a session closes the exec's connection, ends it, and leaves no
// goroutine; the 17th session at once is busy.
func TestSessionCancelAndBusy(t *testing.T) {
	q := sessionQuerier(t, nil)
	q.engine.SetExec(func(s *swarmtest.ExecSession) {
		_, _ = io.Copy(io.Discard, s)
	})
	ctx, cancel := context.WithCancel(timeout(t))
	var sessions []*session
	for range swarm.MaxSessions {
		st, err := open(ctx, q, ttyRequest("sh"))
		if err != nil {
			t.Fatal(err)
		}
		sessions = append(sessions, st)
	}
	_, err := open(timeout(t), q, ttyRequest("sh"))
	checkCode(t, "the 17th session", err, protocol.CodeBusy)
	if n := q.engine.OpenExecs(); n != swarm.MaxSessions {
		t.Errorf("%d execs are open", n)
	}
	cancel()
	for _, st := range sessions {
		if _, err := st.Recv(); !errors.Is(err, context.Canceled) {
			t.Errorf("a cancelled session ended with %v", err)
		}
	}
	if !eventually(func() bool { return q.engine.OpenExecs() == 0 && sessionGoroutines() == 0 }) {
		t.Fatalf("after the cancel, %d execs are open, and %d of the sessions' goroutines run",
			q.engine.OpenExecs(), sessionGoroutines())
	}
	// A session may start again.
	if _, err := open(timeout(t), q, ttyRequest("sh")); err != nil {
		t.Fatal(err)
	}
}

// An exec that runs on after its session ended, which Docker can't stop,
// is logged 2 s later, with its container and exec.
func TestSessionLinger(t *testing.T) {
	var log syncBuffer
	q := sessionQuerier(t, &log)
	release := make(chan struct{})
	q.engine.SetExec(func(*swarmtest.ExecSession) { <-release })
	defer close(release)
	ctx, cancel := context.WithCancel(timeout(t))
	if _, err := open(ctx, q, ttyRequest("sh")); err != nil {
		t.Fatal(err)
	}
	cancel()
	if !eventually(func() bool { return strings.Contains(log.String(), "still runs") }) {
		t.Fatalf("no warning: %s", log.String())
	}
	l := log.String()
	if !strings.Contains(l, "container_id="+recContainer) || !strings.Contains(l, "exec_id=") ||
		!strings.Contains(l, `msg="container session started"`) || !strings.Contains(l, `msg="container session ended"`) {
		t.Errorf("the log is %s", l)
	}
}

// get_task answers a task, by its full ID only; a node that isn't a
// manager answers not_manager.
func TestGetTask(t *testing.T) {
	q := sessionQuerier(t, nil)
	got, err := call(q, protocol.GetTask, protocol.TaskRequest{TaskID: recTask})
	if err != nil {
		t.Fatal(err)
	}
	want := protocol.TaskInfo{ID: recTask, ServiceID: "9uw3nzucftmtiknwwdcfa4f44", ServiceName: "rec_web", Slot: 2,
		NodeID: "zamfsamcynkb625cun5cuyfz3", ContainerID: recContainer, State: "running", DesiredState: "running"}
	if got != want {
		t.Errorf("the task is %+v", got)
	}
	_, err = call(q, protocol.GetTask, protocol.TaskRequest{TaskID: recTask[:10]})
	checkCode(t, "a prefix", err, protocol.CodeBadRequest)
	_, err = call(q, protocol.GetTask, protocol.TaskRequest{TaskID: strings.Repeat("0", 25)})
	checkCode(t, "an unknown task", err, protocol.CodeNotFound)
	q.engine.SetSwarm(swarmtest.Swarm{State: "active", NodeID: "n2"})
	_, err = call(q, protocol.GetTask, protocol.TaskRequest{TaskID: recTask})
	checkCode(t, "a worker node", err, protocol.CodeNotManager)
}
