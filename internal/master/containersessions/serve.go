package containersessions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"

	"github.com/analitika-tech/mylab/internal/master/apperr"
	"github.com/analitika-tech/mylab/internal/master/audit"
	"github.com/analitika-tech/mylab/internal/master/httpserver"
	"github.com/analitika-tech/mylab/internal/master/ids"
	"github.com/analitika-tech/mylab/internal/master/orchestrator"
	"github.com/analitika-tech/mylab/internal/master/store"
	"github.com/analitika-tech/mylab/internal/master/store/queries"
	"github.com/analitika-tech/mylab/protocol"
)

// The WebSocket side of a session.
const (
	// The channels of binary frames: the first byte.
	chanStdin  = 0x00
	chanStdout = 0x01
	chanStderr = 0x02
	// maxText is the largest text message: an open's command, of 16 KiB,
	// once JSON escapes it, fits.
	maxText = 128 << 10
	// writeTimeout is how long a write to the client may take (EVT-01).
	writeTimeout = 30 * time.Second
	// endTimeout is how long the end's message, and the close, may take.
	endTimeout = 5 * time.Second
	// pingEvery and pongTimeout keep a session's client checked.
	pingEvery   = 15 * time.Second
	pongTimeout = 45 * time.Second
	// The defaults of an open.
	defaultCols = 80
	defaultRows = 24
)

// defaultCommand is an open's command when it gives none.
var defaultCommand = []string{"/bin/sh"}

// endCause is why a session ends: its reason, the user who ended it, the
// close code, and the error, if any.
type endCause struct {
	reason string
	by     string
	code   websocket.StatusCode
	err    *endError
}

func (c *endCause) Error() string { return "containersessions: the session ends: " + c.reason }

// endError is an end's error, as the end message has it.
type endError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// endMessage is the last text message of a session.
type endMessage struct {
	Type     string    `json:"type"`
	Reason   string    `json:"reason"`
	ExitCode *int      `json:"exit_code"`
	Error    *endError `json:"error"`
}

// clientMessage is a text message of a client.
type clientMessage struct {
	Type    string   `json:"type"`
	Command []string `json:"command"`
	TTY     *bool    `json:"tty"`
	Cols    *int     `json:"cols"`
	Rows    *int     `json:"rows"`
	User    string   `json:"user"`
	Workdir string   `json:"workdir"`
}

// errorOf returns an error's code and message, as the end message has
// them: an application error's own, and internal_error otherwise.
func errorOf(err error) *endError {
	if e, ok := errors.AsType[*apperr.Error](err); ok {
		return &endError{Code: e.Code, Message: e.Message}
	}
	if pe, ok := errors.AsType[*protocol.Error](err); ok {
		return &endError{Code: pe.Code, Message: pe.Message}
	}
	return &endError{Code: "internal_error", Message: "the session failed"}
}

func failed(code websocket.StatusCode, errCode, message string) *endCause {
	return &endCause{reason: ReasonError, code: code, err: &endError{Code: errCode, Message: message}}
}

// Serve upgrades the connection, and serves the session until it ends:
// the client's open, within OpenTimeout, opens it on the worker; then it
// relays its input and output, until the process exits, or something
// ends it. ctx is the stream's (api.UpgradeChecked).
func (p *Pending) Serve(ctx context.Context, w http.ResponseWriter, r *http.Request) {
	// The handler has checked the Origin against the allowed ones.
	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{Subprotocol},
		InsecureSkipVerify: true})
	if err != nil {
		p.Release()
		return
	}
	conn.SetReadLimit(maxText)
	p.s.serve(ctx, p, conn)
}

// open reads the client's open, which must come first, within
// OpenTimeout.
func (p *Pending) open(ctx context.Context, conn *websocket.Conn) (orchestrator.SessionRequest, *endCause) {
	timer := time.AfterFunc(OpenTimeout, func() { _ = conn.Close(websocket.StatusPolicyViolation, "open_timeout") })
	defer timer.Stop()
	typ, data, err := conn.Read(ctx)
	if err != nil {
		return orchestrator.SessionRequest{}, &endCause{reason: ReasonClientClosed}
	}
	var m clientMessage
	if typ != websocket.MessageText || json.Unmarshal(data, &m) != nil || m.Type != "open" {
		return orchestrator.SessionRequest{}, failed(websocket.StatusPolicyViolation, "open_required",
			"the first message must be an open")
	}
	req := orchestrator.SessionRequest{TaskID: p.task.ID, ContainerID: p.task.ContainerID, Command: m.Command,
		TTY: m.TTY == nil || *m.TTY, User: m.User, Workdir: m.Workdir, Cols: defaultCols, Rows: defaultRows}
	if req.Command == nil {
		req.Command = defaultCommand
	}
	if m.Cols != nil {
		req.Cols = *m.Cols
	}
	if m.Rows != nil {
		req.Rows = *m.Rows
	}
	if msg := checkOpen(req); msg != "" {
		return orchestrator.SessionRequest{}, failed(websocket.StatusPolicyViolation, "invalid_open", msg)
	}
	if p.pod != nil && (req.User != "" || req.Workdir != "") {
		return orchestrator.SessionRequest{}, failed(websocket.StatusPolicyViolation, "invalid_open",
			"a pod's terminal has no user or workdir: Kubernetes runs the command as the container's user, in its "+
				"working directory")
	}
	return req, nil
}

// checkOpen checks an open's request, and says what's wrong with it.
func checkOpen(req orchestrator.SessionRequest) string {
	if n := len(req.Command); n < 1 || n > protocol.MaxSessionArgs {
		return fmt.Sprintf("the command has %d strings: it has 1 to %d", n, protocol.MaxSessionArgs)
	}
	total := 0
	for _, a := range req.Command {
		if len(a) > protocol.MaxSessionArgBytes {
			return fmt.Sprintf("a string of the command is over %d bytes", protocol.MaxSessionArgBytes)
		}
		total += len(a)
	}
	switch {
	case req.Command[0] == "":
		return "the command's program is empty"
	case total > protocol.MaxSessionCommandBytes:
		return fmt.Sprintf("the command is over %d bytes", protocol.MaxSessionCommandBytes)
	case !validSize(req.Cols, req.Rows):
		return fmt.Sprintf("the size %dx%d isn't 1 to %d columns and rows", req.Cols, req.Rows, protocol.MaxTermSize)
	case len(req.User) > 256 || len(req.Workdir) > 4096:
		return "the user or the workdir is too long"
	}
	return ""
}

func validSize(cols, rows int) bool {
	return cols >= 1 && cols <= protocol.MaxTermSize && rows >= 1 && rows <= protocol.MaxTermSize
}

// session is a session being served.
type session struct {
	s       *Service
	p       *Pending
	conn    *websocket.Conn
	sess    orchestrator.Session
	req     orchestrator.SessionRequest
	id      string
	start   time.Time
	cancel  context.CancelCauseFunc
	touched chan struct{}

	bytesIn, bytesOut atomic.Int64
}

// serve serves the session on the upgraded connection.
func (s *Service) serve(ctx context.Context, p *Pending, conn *websocket.Conn) {
	defer p.Release()
	sctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	p.guard.Watch(sctx, func(reason string) { cancel(&endCause{reason: reason}) })
	defer func() { _ = conn.CloseNow() }()

	req, cause := p.open(sctx, conn)
	if cause != nil {
		if cause.err != nil {
			s.failOpen(ctx, p, conn, req, cause)
		}
		return
	}
	// The worker's stream lasts as long as the session may.
	octx, ocancel := context.WithTimeout(sctx, s.cfg.MaxDuration+time.Minute)
	defer ocancel()
	sess, err := p.openSession(octx, req)
	if err != nil {
		s.failOpen(ctx, p, conn, req, &endCause{reason: ReasonError, code: websocket.StatusNormalClosure, err: errorOf(err)})
		return
	}
	ss := &session{s: s, p: p, conn: conn, sess: sess, req: req, id: ids.New(), start: s.now(), cancel: cancel,
		touched: make(chan struct{}, 1)}
	// The session is live before store tells the client its ID, so that an
	// End right after the started message finds it, and ends it (#258).
	done := make(chan struct{})
	s.mu.Lock()
	s.live[ss.id] = &liveSession{projectID: p.projectID, userID: p.userID, done: done,
		end: func(c *endCause) { cancel(c) }}
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.live, ss.id)
		s.mu.Unlock()
		close(done)
	}()
	if err := ss.store(ctx); err != nil {
		s.Log.Error("can't store a container session", "error", err.Error())
		sess.Close()
		ss.sendEnd(ctx, &endCause{reason: ReasonError, code: websocket.StatusInternalError,
			err: &endError{Code: "internal_error", Message: "the session can't be stored"}}, nil)
		return
	}
	ss.relay(ctx, sctx)
}

// failOpen ends a session that didn't open: the end message, the close,
// and the audit event of a failed opening. Nothing is stored.
func (s *Service) failOpen(ctx context.Context, p *Pending, conn *websocket.Conn, req orchestrator.SessionRequest,
	cause *endCause) {
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), endTimeout)
	defer cancel()
	if b, err := json.Marshal(endMessage{Type: "end", Reason: cause.reason, Error: cause.err}); err == nil {
		_ = conn.Write(wctx, websocket.MessageText, b)
	}
	_ = conn.Close(cause.code, cause.reason)
	d := p.details()
	d["tty"], d["error_code"] = req.TTY, cause.err.Code
	if len(req.Command) > 0 {
		d["program"] = req.Command[0]
	}
	if err := s.Audit.RecordNow(context.WithoutCancel(ctx), audit.Event{Action: audit.ContainerSessionOpened,
		Outcome: audit.Failed, ProjectID: p.projectID, Details: d}); err != nil {
		s.Log.Error("can't audit a container session that didn't open", "error", err.Error())
	}
}

// store stores the session as active, records its opening, publishes it,
// and tells the client that it started.
func (ss *session) store(ctx context.Context) error {
	s, p := ss.s, ss.p
	tty := int64(0)
	if ss.req.TTY {
		tty = 1
	}
	err := s.DB.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		params := queries.InsertContainerSessionParams{
			ID: ss.id, ProjectID: p.projectID, UserID: p.userID, WorkerID: &p.worker.WorkerID,
			ServerID: serverOf(p.worker.ServerID), Program: ss.req.Command[0], Tty: tty, StartedAt: store.TimeToDB(ss.start),
		}
		switch {
		case p.container != nil:
			params.ContainerID, params.Container = &p.container.id, &p.container.name
		case p.pod != nil:
			params.Namespace, params.Pod, params.Container = &p.pod.namespace, &p.pod.pod, &p.pod.container
		default:
			params.ServiceID, params.ServiceName, params.TaskID = &p.task.ServiceID, &p.task.ServiceName, &p.task.ID
			params.NodeID, params.ContainerID = &p.task.NodeID, &p.task.ContainerID
		}
		if err := q.InsertContainerSession(ctx, params); err != nil {
			return err
		}
		d := p.details()
		d["program"], d["tty"] = ss.req.Command[0], ss.req.TTY
		err := s.Audit.Record(ctx, q, audit.Event{Action: audit.ContainerSessionOpened, ProjectID: p.projectID,
			TargetType: TargetType, TargetID: ss.id, Details: d})
		if err != nil {
			return err
		}
		return s.Publisher.Updated(ctx, ss.record(nil))
	})
	if err != nil {
		return err
	}
	b, _ := json.Marshal(map[string]string{"type": "started", "session_id": ss.id})
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), writeTimeout)
	defer cancel()
	if err := ss.conn.Write(wctx, websocket.MessageText, b); err != nil {
		ss.cancel(&endCause{reason: ReasonClientClosed})
	}
	return nil
}

// record is the session's record, active, or ended by the cause.
func (ss *session) record(c *endCause) Session {
	p := ss.p
	out := Session{ID: ss.id, ProjectID: p.projectID, UserID: p.userID, WorkerID: &p.worker.WorkerID, ServerID: serverOf(p.worker.ServerID), ServerName: serverOf(p.worker.ServerName),
		Program: ss.req.Command[0], TTY: ss.req.TTY, Status: StatusActive, StartedAt: ss.start,
		BytesIn: ss.bytesIn.Load(), BytesOut: ss.bytesOut.Load()}
	p.fill(&out)
	if c != nil {
		out.Status, out.EndReason, out.EndedAt = StatusEnded, &c.reason, new(ss.s.now())
		if c.reason == ReasonExited {
			out.ExitCode = new(ss.sess.ExitCode())
		}
		if c.by != "" {
			out.EndedBy = &c.by
		}
	}
	return out
}

// relay relays the session until it ends, then ends it.
func (ss *session) relay(ctx, sctx context.Context) {
	s := ss.s
	var wg sync.WaitGroup
	outputDone := make(chan struct{})
	wg.Go(func() {
		defer close(outputDone)
		ss.relayOutput(sctx)
	})
	wg.Go(func() { ss.relayInput(sctx) })
	wg.Go(func() { ss.ping(sctx) })

	idle := time.NewTimer(s.cfg.IdleTimeout)
	defer idle.Stop()
	limit := time.NewTimer(s.cfg.MaxDuration)
	defer limit.Stop()
loop:
	for {
		select {
		case <-sctx.Done():
			break loop
		case <-ss.touched:
			idle.Reset(s.cfg.IdleTimeout)
		case <-idle.C:
			ss.cancel(&endCause{reason: ReasonIdleTimeout})
		case <-limit.C:
			ss.cancel(&endCause{reason: ReasonMaxDuration})
		}
	}
	c := ss.causeOf(ctx, sctx)
	// The worker's stream ends, unless the process exited; then the end
	// message follows the last output.
	if c.reason != ReasonExited {
		ss.sess.Close()
	}
	<-outputDone
	ss.sendEnd(ctx, c, ss.exitCode(c))
	wg.Wait()
	ss.finish(ctx, c)
}

// causeOf returns why the session ended.
func (ss *session) causeOf(ctx, sctx context.Context) *endCause {
	cause := context.Cause(sctx)
	if c, ok := errors.AsType[*endCause](cause); ok {
		if c.code == 0 {
			c.code = websocket.StatusNormalClosure
		}
		return c
	}
	if errors.Is(context.Cause(ctx), httpserver.ErrShuttingDown) {
		return &endCause{reason: ReasonMasterRestarted, code: websocket.StatusGoingAway}
	}
	return &endCause{reason: ReasonClientClosed, code: websocket.StatusNormalClosure}
}

func (ss *session) exitCode(c *endCause) *int {
	if c.reason != ReasonExited {
		return nil
	}
	return new(ss.sess.ExitCode())
}

// sendEnd sends the end message, and closes the connection with the
// cause's code.
func (ss *session) sendEnd(ctx context.Context, c *endCause, exitCode *int) {
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), endTimeout)
	defer cancel()
	if b, err := json.Marshal(endMessage{Type: "end", Reason: c.reason, ExitCode: exitCode, Error: c.err}); err == nil {
		_ = ss.conn.Write(wctx, websocket.MessageText, b)
	}
	code := c.code
	if code == 0 {
		code = websocket.StatusNormalClosure
	}
	_ = ss.conn.Close(code, c.reason)
}

// finish stores the session's end, records it, and publishes it.
func (ss *session) finish(ctx context.Context, c *endCause) {
	s, p := ss.s, ss.p
	sess := ss.record(c)
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), endTimeout)
	defer cancel()
	err := s.DB.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		params := queries.EndContainerSessionParams{ProjectID: p.projectID, ID: ss.id,
			EndedAt: new(store.TimeToDB(*sess.EndedAt)), EndReason: sess.EndReason, BytesIn: sess.BytesIn,
			BytesOut: sess.BytesOut, EndedBy: sess.EndedBy}
		if sess.ExitCode != nil {
			params.ExitCode = new(int64(*sess.ExitCode))
		}
		if _, err := q.EndContainerSession(ctx, params); err != nil {
			return err
		}
		actor := audit.Actor{}
		if c.by == "" && c.reason != ReasonExited && c.reason != ReasonClientClosed &&
			c.reason != ReasonIdleTimeout && c.reason != ReasonMaxDuration && c.reason != ReasonError {
			actor = audit.System
		}
		if err := s.Audit.Record(ctx, q, closedEvent(sess, actor)); err != nil {
			return err
		}
		return s.Publisher.Updated(ctx, sess)
	})
	if err != nil {
		s.Log.Error("can't store a container session's end", "session_id", ss.id, "error", err.Error())
	}
	s.Log.Info("a container session ended", "session_id", ss.id, "project_id", p.projectID, "user_id", p.userID,
		"task_id", p.task.ID, "reason", c.reason, "bytes_in", sess.BytesIn, "bytes_out", sess.BytesOut)
}

// touch resets the idle timer: the client sent input.
func (ss *session) touch() {
	select {
	case ss.touched <- struct{}{}:
	default:
	}
}

// relayOutput writes the process's output to the client, a frame each: the
// worker gets credits only as the client takes them.
func (ss *session) relayOutput(ctx context.Context) {
	for {
		stream, data, err := ss.sess.Recv()
		if errors.Is(err, io.EOF) {
			ss.cancel(&endCause{reason: ReasonExited})
			return
		}
		if err != nil {
			if ctx.Err() == nil {
				if errors.Is(err, orchestrator.ErrWorkerDisconnected) {
					ss.cancel(&endCause{reason: ReasonWorkerDisconnected})
				} else {
					ss.cancel(&endCause{reason: ReasonError, err: errorOf(err)})
				}
			}
			return
		}
		frame := make([]byte, 1, 1+len(data))
		frame[0] = chanStdout
		if stream == protocol.SessionStderr {
			frame[0] = chanStderr
		}
		frame = append(frame, data...)
		// coder/websocket closes the connection when a write's context
		// is cancelled: the end closes it itself, after its message.
		wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), writeTimeout)
		err = ss.conn.Write(wctx, websocket.MessageBinary, frame)
		cancel()
		if err != nil {
			ss.cancel(&endCause{reason: ReasonClientClosed})
			return
		}
		ss.bytesOut.Add(int64(len(data)))
	}
}

// relayInput reads the client's messages, and passes them to the process,
// one at a time: while the worker takes no more input, it stops reading
// the client.
func (ss *session) relayInput(ctx context.Context) {
	// As for the writes: the end closes the connection, which ends the
	// read.
	rctx := context.WithoutCancel(ctx)
	for {
		typ, data, err := ss.conn.Read(rctx)
		if err != nil {
			if ctx.Err() == nil {
				// coder/websocket closes the connection with 1009 at the
				// read limit.
				if strings.Contains(err.Error(), "read limited at") {
					ss.cancel(failed(websocket.StatusMessageTooBig, "message_too_big", "a message is too big"))
				} else {
					ss.cancel(&endCause{reason: ReasonClientClosed})
				}
			}
			return
		}
		if c := ss.input(typ, data); c != nil {
			ss.cancel(c)
			return
		}
	}
}

// input passes a message to the process, and returns the cause that ends
// the session when the message is wrong.
func (ss *session) input(typ websocket.MessageType, data []byte) *endCause {
	if typ == websocket.MessageBinary {
		if len(data) == 0 || data[0] != chanStdin {
			return failed(websocket.StatusPolicyViolation, "unknown_channel", "a binary message's first byte must be 0x00")
		}
		if len(data)-1 > protocol.MaxSessionData {
			return failed(websocket.StatusMessageTooBig, "message_too_big",
				fmt.Sprintf("stdin data is at most %d bytes a message", protocol.MaxSessionData))
		}
		ss.touch()
		if len(data) > 1 {
			if err := ss.sess.Input(data[1:]); err != nil {
				return nil
			}
			ss.bytesIn.Add(int64(len(data) - 1))
		}
		return nil
	}
	var m clientMessage
	if err := json.Unmarshal(data, &m); err != nil {
		return failed(websocket.StatusPolicyViolation, "invalid_message", "a text message isn't JSON")
	}
	ss.touch()
	switch m.Type {
	case "resize":
		if m.Cols == nil || m.Rows == nil || !validSize(*m.Cols, *m.Rows) {
			return failed(websocket.StatusPolicyViolation, "invalid_message",
				fmt.Sprintf("a resize has cols and rows from 1 to %d", protocol.MaxTermSize))
		}
		if ss.req.TTY {
			_ = ss.sess.Resize(*m.Cols, *m.Rows)
		}
	case "eof":
		_ = ss.sess.CloseInput()
	case "open":
		return failed(websocket.StatusPolicyViolation, "already_open", "the session is open already")
	default:
		return failed(websocket.StatusPolicyViolation, "unknown_message", fmt.Sprintf("the message type %q is unknown", m.Type))
	}
	return nil
}

// ping pings the client every pingEvery: one that doesn't answer within
// pongTimeout is gone.
func (ss *session) ping(ctx context.Context) {
	t := time.NewTicker(pingEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			pctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), pongTimeout)
			err := ss.conn.Ping(pctx)
			cancel()
			if err != nil && ctx.Err() == nil {
				ss.cancel(&endCause{reason: ReasonClientClosed})
				return
			}
		}
	}
}

// serverOf returns the worker's server's ID or name, or nil for a worker
// inside a connected cluster, which has no server (K8S-11).
func serverOf(v string) *string {
	if v == "" {
		return nil
	}
	return &v
}
