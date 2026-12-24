package serverexecs

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"golang.org/x/crypto/ssh"

	"github.com/analitika-tech/myLab/internal/master/audit"
	"github.com/analitika-tech/myLab/internal/master/httpserver"
	"github.com/analitika-tech/myLab/internal/master/ids"
	"github.com/analitika-tech/myLab/internal/master/projects"
	"github.com/analitika-tech/myLab/internal/master/rbac"
	"github.com/analitika-tech/myLab/internal/master/request"
	"github.com/analitika-tech/myLab/internal/master/servers"
	"github.com/analitika-tech/myLab/internal/master/store"
	"github.com/analitika-tech/myLab/internal/master/store/queries"
	"github.com/analitika-tech/myLab/internal/master/streams"
	"github.com/analitika-tech/myLab/internal/platform/redact"
)

// MaxTimeout is the longest timeout of a command, as of
// MYLAB_SERVER_EXEC_TIMEOUT.
const MaxTimeout = time.Hour

// cancelled is the message of a server whose command the stream's end
// ended.
const cancelled = "the command's stream ended, and the master closed the session"

// Request is a command to run.
type Request struct {
	// Command is the shell command, with its ${NAME} references.
	Command string
	// ServerIDs are the servers to run it on, or All every server of the
	// project: one or the other.
	ServerIDs []string
	All       bool
	// NoRoot runs it as the SSH user, or as nobody when that's root.
	NoRoot bool
	// Timeout is how long it may run on each server, from a second to
	// MaxTimeout, or the master's default when it's 0.
	Timeout time.Duration
}

// Output is a line of a server's output, masked.
type Output struct {
	ServerID, Name string
	// Stream is stdout or stderr.
	Stream string
	Line   string
}

// Sink gets what a command streams, from several goroutines at once: its
// methods are safe for concurrent use. Their errors end nothing: the end of
// the stream, which the context carries, ends the command.
type Sink interface {
	// Started gets the command's record, once it's stored.
	Started(e Exec) error
	// Output gets each line of each server's output.
	Output(o Output) error
	// Result gets each server's result, once its command ended.
	Result(r Server) error
	// Ended gets the command's record, once its end is stored.
	Ended(e Exec) error
}

// Pending is a command whose checks passed, which Run runs. Its stream
// guard is taken until Run ends, or Release.
type Pending struct {
	s         *Service
	projectID string
	userID    string
	req       Request
	timeout   time.Duration
	targets   []servers.Target
	// names are the variables that the command references, which resolved.
	names    []string
	script   []byte
	mask     *redact.Set
	guard    *streams.Guard
	released sync.Once
}

// Prepare checks a command after its permission and its stream's Origin:
// the project's server_exec setting (409 server_exec_disabled), the
// command, the timeout and the servers (422 validation_failed, 404
// server_not_found), the variables that it references (422
// variables_missing), and the user's streams (429 stream_limit_reached).
func (s *Service) Prepare(ctx context.Context, projectID string, req Request) (*Pending, error) {
	if err := s.Authorize(ctx, projectID); err != nil {
		return nil, err
	}
	setting, err := s.Projects.ServerExecSetting(ctx, projectID)
	if err != nil {
		return nil, err
	}
	switch {
	case setting == projects.ServerExecOff:
		return nil, ErrDisabled
	case setting == projects.ServerExecReads && !req.NoRoot:
		return nil, ErrReadsOnly
	}
	if err := checkCommand(req.Command); err != nil {
		return nil, err
	}
	timeout := req.Timeout
	switch {
	case timeout == 0:
		timeout = s.cfg.Timeout
	case timeout < time.Second || timeout > MaxTimeout:
		return nil, invalid("body.timeout_seconds", fmt.Sprintf("the timeout is from 1 to %d seconds", int(MaxTimeout.Seconds())))
	}
	targets, err := s.targets(ctx, projectID, req)
	if err != nil {
		return nil, err
	}
	p := &Pending{s: s, projectID: projectID, userID: request.FromContext(ctx).Principal.ID, req: req, timeout: timeout,
		targets: targets}
	if err := p.resolve(ctx); err != nil {
		return nil, err
	}
	if p.guard, err = s.Streams.Open(ctx, projectID, rbac.ServersExec); err != nil {
		clear(p.script)
		return nil, err
	}
	return p, nil
}

// targets returns the request's servers, by name.
func (s *Service) targets(ctx context.Context, projectID string, req Request) ([]servers.Target, error) {
	switch {
	case req.All && len(req.ServerIDs) > 0:
		return nil, invalid("body.all", "give server_ids or all, not both")
	case !req.All && len(req.ServerIDs) == 0:
		return nil, invalid("body.server_ids", "give the servers to run the command on, or all")
	case len(req.ServerIDs) > MaxServers:
		return nil, invalid("body.server_ids", fmt.Sprintf("a command runs on %d servers at most", MaxServers))
	}
	if !req.All {
		return s.Servers.Targets(ctx, projectID, req.ServerIDs)
	}
	targets, err := s.Servers.ProjectTargets(ctx, projectID)
	if err != nil {
		return nil, err
	}
	if len(targets) == 0 {
		return nil, invalid("body.all", "the project has no servers")
	}
	return targets, nil
}

// resolve resolves the variables that the command references, and makes
// its script and its mask set.
func (p *Pending) resolve(ctx context.Context) error {
	s := p.s
	r := referencesOf(p.req.Command)
	resolved, err := s.Variables.Resolve(ctx, p.projectID, r.required, r.optional)
	if err != nil {
		return err
	}
	defer func() {
		for _, v := range resolved {
			v.Value.Wipe()
		}
	}()
	vars := make([]variable, len(resolved))
	for i, v := range resolved {
		vars[i] = variable{name: v.Name, value: v.Value.Reveal()}
		p.names = append(p.names, v.Name)
	}
	if p.script, err = script(p.req.Command, vars); err != nil {
		return err
	}
	if p.mask, err = s.Variables.MaskSet(ctx, p.projectID); err != nil {
		clear(p.script)
		return err
	}
	return nil
}

// Release gives the stream guard back, and wipes the script, unless Run
// did.
func (p *Pending) Release() {
	p.released.Do(func() {
		p.guard.Close()
		clear(p.script)
	})
}

// guardEnd is the cause of a command's end that its stream guard ended.
type guardEnd struct{ reason string }

func (g *guardEnd) Error() string {
	return "serverexecs: the stream guard ended the command: " + g.reason
}

// Run runs the command on its servers, Parallel at once, and returns its
// record once it ended: it stores the command, records server_exec.started,
// streams each server's output and result to sink, and then stores each
// result and the end, and records server_exec.ended. ctx is the stream's:
// its end, and the guard's, end the command, and cancel each server that
// still runs. The error is the store's, before anything runs.
func (p *Pending) Run(ctx context.Context, sink Sink) (Exec, error) {
	s := p.s
	defer p.Release()
	rctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	p.guard.Watch(rctx, func(reason string) { cancel(&guardEnd{reason: reason}) })

	e := Exec{ID: ids.New(), ProjectID: p.projectID, UserID: p.userID, Command: p.req.Command, NoRoot: p.req.NoRoot,
		TimeoutSeconds: int(p.timeout / time.Second), Status: StatusRunning, StartedAt: s.now(),
		Servers: make([]Server, len(p.targets))}
	for i, t := range p.targets {
		e.Servers[i] = Server{ServerID: new(t.ID), Name: t.Name}
	}
	if err := s.begin(ctx, e, p.names); err != nil {
		return Exec{}, err
	}
	done := make(chan struct{})
	s.mu.Lock()
	s.live[e.ID] = done
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.live, e.ID)
		s.mu.Unlock()
		close(done)
	}()
	_ = sink.Started(e)

	e.Servers = p.runAll(rctx, sink)
	reason := ReasonFinished
	if slices.ContainsFunc(e.Servers, func(r Server) bool { return r.Error != nil && *r.Error == ErrorCancelled }) {
		reason = reasonOf(ctx, rctx)
	}
	e.Status, e.EndReason, e.EndedAt = StatusEnded, &reason, new(s.now())
	s.finish(ctx, e)
	_ = sink.Ended(e)
	return e, nil
}

// reasonOf returns what ended a command whose stream's context, ctx, or
// whose run's, rctx, ended.
func reasonOf(ctx, rctx context.Context) string {
	if g, ok := errors.AsType[*guardEnd](context.Cause(rctx)); ok {
		return g.reason
	}
	if errors.Is(context.Cause(ctx), httpserver.ErrShuttingDown) {
		return ReasonMasterRestarted
	}
	return ReasonClientClosed
}

// begin stores the command as running, with its servers, and records
// server_exec.started.
func (s *Service) begin(ctx context.Context, e Exec, names []string) error {
	return s.DB.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		noRoot := int64(0)
		if e.NoRoot {
			noRoot = 1
		}
		if err := q.InsertServerExec(ctx, queries.InsertServerExecParams{ID: e.ID, ProjectID: e.ProjectID, UserID: e.UserID,
			Command: e.Command, NoRoot: noRoot, TimeoutSeconds: int64(e.TimeoutSeconds),
			StartedAt: store.TimeToDB(e.StartedAt)}); err != nil {
			return fmt.Errorf("serverexecs: store the command: %w", err)
		}
		srv := make([]map[string]any, len(e.Servers))
		for i, r := range e.Servers {
			if err := q.InsertServerExecServer(ctx, queries.InsertServerExecServerParams{ProjectID: e.ProjectID, ExecID: e.ID,
				Position: int64(i), ServerID: r.ServerID, ServerName: r.Name}); err != nil {
				return fmt.Errorf("serverexecs: store the command's server %s: %w", r.Name, err)
			}
			srv[i] = map[string]any{"id": r.ServerID, "name": r.Name}
		}
		if names == nil {
			names = []string{}
		}
		return s.Audit.Record(ctx, q, audit.Event{Action: audit.ServerExecStarted, ProjectID: e.ProjectID,
			TargetType: TargetType, TargetID: e.ID, Details: audit.Details{"command": e.Command, "servers": srv,
				"no_root": e.NoRoot, "timeout_seconds": e.TimeoutSeconds, "variables": names}})
	})
}

// finish stores the command's results and its end, and records
// server_exec.ended, whatever happened to the stream.
func (s *Service) finish(ctx context.Context, e Exec) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	err := s.DB.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		for i, r := range e.Servers {
			params := queries.SetServerExecResultParams{ProjectID: e.ProjectID, ExecID: e.ID, Position: int64(i),
				Error: r.Error, Message: r.Message}
			if r.ExitCode != nil {
				params.ExitCode = new(int64(*r.ExitCode))
			}
			if err := q.SetServerExecResult(ctx, params); err != nil {
				return err
			}
		}
		if _, err := q.EndServerExec(ctx, queries.EndServerExecParams{ProjectID: e.ProjectID, ID: e.ID,
			EndedAt: new(store.TimeToDB(*e.EndedAt)), EndReason: e.EndReason}); err != nil {
			return err
		}
		return s.Audit.Record(ctx, q, endedEvent(e, audit.Actor{}))
	})
	if err != nil {
		s.Log.Error("can't store the end of a command on servers", "exec_id", e.ID, "error", err.Error())
	}
	s.Log.Info("a command on servers ended", "exec_id", e.ID, "project_id", e.ProjectID, "user_id", e.UserID,
		"servers", len(e.Servers), "reason", *e.EndReason)
}

// runAll runs the command on its servers, Parallel at once, and returns
// their results, in order: a server that waited for its turn when ctx
// ended is cancelled.
func (p *Pending) runAll(ctx context.Context, sink Sink) []Server {
	results := make([]Server, len(p.targets))
	turns := make(chan struct{}, Parallel)
	var wg sync.WaitGroup
	for i, t := range p.targets {
		wg.Go(func() {
			base := Server{ServerID: new(t.ID), Name: t.Name}
			select {
			case turns <- struct{}{}:
				results[i] = p.runOn(ctx, t, base, sink)
				<-turns
			case <-ctx.Done():
				results[i] = withError(base, ErrorCancelled, cancelled)
			}
			_ = sink.Result(results[i])
		})
	}
	wg.Wait()
	return results
}

// runOn runs the command on a server, and returns its result.
func (p *Pending) runOn(ctx context.Context, t servers.Target, base Server, sink Sink) Server {
	s := p.s
	if ctx.Err() != nil {
		return withError(base, ErrorCancelled, cancelled)
	}
	// ctx's end closes the connection while it opens; once it's open, the
	// command's own end closes it, after the SIGTERM.
	cctx, ccancel := context.WithCancel(context.WithoutCancel(ctx))
	defer ccancel()
	stopWatch := context.AfterFunc(ctx, ccancel)
	conn, perr, err := s.Servers.Connect(cctx, p.projectID, t, s.connectLimit)
	stopWatch()
	switch {
	case ctx.Err() != nil:
		if conn != nil {
			conn.Close()
		}
		return withError(base, ErrorCancelled, cancelled)
	case err != nil:
		s.Log.Error("can't connect to a server for a command", "project_id", p.projectID, "server_id", t.ID,
			"error", err.Error())
		return withError(base, ErrorFailed, "the master couldn't connect to the server")
	case perr != nil:
		return withError(base, ErrorUnreachable, perr.Message)
	}
	defer conn.Close()
	if !p.req.NoRoot && t.SSHUser != "root" {
		if r, ok := p.checkSudo(ctx, conn, t, base); !ok {
			return r
		}
	}
	return p.execute(ctx, conn, t, base, sink)
}

// checkSudo checks that the server's sudo runs a command as root without a
// password, as the command needs, and returns false, with the server's
// result, when it doesn't.
func (p *Pending) checkSudo(ctx context.Context, conn *servers.Conn, t servers.Target, base Server) (Server, bool) {
	sess, err := conn.NewSession()
	if err != nil {
		return withError(base, ErrorFailed, "the server refused to open a session"), false
	}
	defer func() { _ = sess.Close() }()
	stderr := &headBuffer{}
	sess.Stderr = stderr
	done := make(chan error, 1)
	go func() { done <- sess.Run(sudoCheck) }()
	timer := time.NewTimer(p.s.connectLimit)
	defer timer.Stop()
	hint := ". Run the command with --no-root, or let the SSH user " + t.SSHUser + " use sudo without a password"
	select {
	case err := <-done:
		if err == nil {
			return Server{}, true
		}
		msg := "sudo -n didn't run a command as root"
		if line := firstLine(p.mask.MaskString(string(stderr.b))); line != "" {
			msg += ": " + line
		}
		return withError(base, ErrorSudoFailed, msg+hint), false
	case <-timer.C:
		return withError(base, ErrorSudoFailed, fmt.Sprintf("sudo -n didn't answer within %s%s", p.s.connectLimit, hint)), false
	case <-ctx.Done():
		return withError(base, ErrorCancelled, cancelled), false
	}
}

// execute runs the command in a session of the connection, streams its
// output, and returns its result: its exit code, or timeout at the
// timeout, or cancelled at ctx's end, when it gets SIGTERM, and its session
// closes stopGrace later, or as soon as it ends.
func (p *Pending) execute(ctx context.Context, conn *servers.Conn, t servers.Target, base Server, sink Sink) Server {
	sess, err := conn.NewSession()
	if err != nil {
		return withError(base, ErrorFailed, "the server refused to open a session")
	}
	defer func() { _ = sess.Close() }()
	stdout, stderr := newLines(sink, t, "stdout"), newLines(sink, t, "stderr")
	mout, merr := redact.NewWriter(stdout, p.mask), redact.NewWriter(stderr, p.mask)
	sess.Stdout, sess.Stderr = mout, merr
	stdin, err := sess.StdinPipe()
	if err != nil {
		return withError(base, ErrorFailed, "the session's input can't open")
	}
	if err := sess.Start(remoteCommand(t.SSHUser, p.req.NoRoot)); err != nil {
		return withError(base, ErrorFailed, "the server refused to run the command")
	}
	wrote := make(chan struct{})
	go func() {
		defer close(wrote)
		_, _ = stdin.Write(p.script)
		_ = stdin.Close()
	}()
	waited := make(chan error, 1)
	ended := make(chan struct{})
	go func() {
		waited <- sess.Wait()
		close(ended)
	}()
	timer := time.NewTimer(p.timeout)
	defer timer.Stop()
	var res Server
	select {
	case err := <-waited:
		res = resultOf(base, err)
	case <-timer.C:
		res = withError(base, ErrorTimeout, fmt.Sprintf("the command didn't end within %s, and the master closed the session", p.timeout))
		stop(sess, conn, ended)
	case <-ctx.Done():
		res = withError(base, ErrorCancelled, cancelled)
		stop(sess, conn, ended)
	}
	// The connection is closed, or the input was read: the write ends.
	if res.Error != nil {
		conn.Close()
	}
	<-wrote
	_, _ = mout.Close(), merr.Close()
	stdout.flush()
	stderr.flush()
	return res
}

// stop ends a command that runs: SIGTERM, which reaches the command's
// process group when the server's SSH user may signal it, then, once it
// ends or stopGrace later, the connection's close.
func stop(sess *ssh.Session, conn *servers.Conn, ended <-chan struct{}) {
	go func() { _ = sess.Signal(ssh.SIGTERM) }()
	t := time.NewTimer(stopGrace)
	defer t.Stop()
	select {
	case <-ended:
		conn.Close()
		return
	case <-t.C:
	}
	conn.Close()
	<-ended
}

// resultOf returns a server's result from how its session ended: an exit
// code, which is 128 and the signal's number for a signal, or failed.
func resultOf(base Server, err error) Server {
	if err == nil {
		base.ExitCode = new(0)
		return base
	}
	if e, ok := errors.AsType[*ssh.ExitError](err); ok {
		base.ExitCode = new(e.ExitStatus())
		return base
	}
	if _, ok := errors.AsType[*ssh.ExitMissingError](err); ok {
		return withError(base, ErrorFailed, "the command ended without an exit status")
	}
	return withError(base, ErrorFailed, "the connection to the server was lost")
}

// withError returns the server's result of an error, with its message.
func withError(base Server, code, message string) Server {
	base.ExitCode, base.Error, base.Message = nil, &code, &message
	return base
}

// lines splits a stream's masked output into lines, which it sends to the
// sink: a line over MaxLineBytes is split, and flush sends the last one,
// which has no line break. A CR before the line break goes.
type lines struct {
	sink   Sink
	output Output
	mu     sync.Mutex
	buf    []byte
}

func newLines(sink Sink, t servers.Target, stream string) *lines {
	return &lines{sink: sink, output: Output{ServerID: t.ID, Name: t.Name, Stream: stream}}
}

// Write sends the lines that p completes. The sink's errors are dropped:
// the stream's end ends the command.
func (l *lines) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.buf = append(l.buf, p...)
	rest := l.buf
	for {
		i := bytes.IndexByte(rest, '\n')
		if i >= 0 && i <= MaxLineBytes {
			l.send(rest[:i])
			rest = rest[i+1:]
		} else if len(rest) >= MaxLineBytes {
			l.send(rest[:MaxLineBytes])
			rest = rest[MaxLineBytes:]
		} else {
			break
		}
	}
	l.buf = append(l.buf[:0], rest...)
	return len(p), nil
}

// flush sends what's left: the last line, without a line break.
func (l *lines) flush() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.buf) > 0 {
		l.send(l.buf)
		l.buf = l.buf[:0]
	}
}

func (l *lines) send(line []byte) {
	o := l.output
	o.Line = string(bytes.TrimSuffix(line, []byte("\r")))
	_ = l.sink.Output(o)
}

// headBuffer keeps the first 4 KiB written to it, and drops the rest.
type headBuffer struct {
	b []byte
}

func (h *headBuffer) Write(p []byte) (int, error) {
	if room := 4<<10 - len(h.b); room > 0 {
		h.b = append(h.b, p[:min(len(p), room)]...)
	}
	return len(p), nil
}

// firstLine returns the first line of s that isn't blank, with only its
// printable characters, cut to 200 characters.
func firstLine(s string) string {
	for line := range strings.SplitSeq(strings.ToValidUTF8(s, "�"), "\n") {
		line = strings.TrimSpace(strings.Map(func(r rune) rune {
			if unicode.IsPrint(r) {
				return r
			}
			return -1
		}, line))
		if line == "" {
			continue
		}
		if r := []rune(line); len(r) > 200 {
			line = string(r[:200]) + "…"
		}
		return line
	}
	return ""
}
