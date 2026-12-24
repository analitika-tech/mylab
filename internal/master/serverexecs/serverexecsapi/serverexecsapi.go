// Package serverexecsapi is the HTTP API of the commands on a project's
// servers (RUN-07): the POST that runs one, and streams its output as
// server-sent events, and the list and the reading of the records.
package serverexecsapi

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/analitika-tech/mylab/internal/master/api"
	"github.com/analitika-tech/mylab/internal/master/rbac"
	"github.com/analitika-tech/mylab/internal/master/serverexecs"
	"github.com/analitika-tech/mylab/internal/master/streams"
)

// The paths of the commands.
const (
	ExecsPath = api.ProjectPath + "/server-execs"
	ExecPath  = ExecsPath + "/{exec_id}"
)

// ServerResult is a server of a command, and its result once it has one.
type ServerResult struct {
	ServerID *string `json:"server_id" doc:"The server's ID; null once the server is deleted."`
	Name     string  `json:"name" doc:"The server's name when the command ran."`
	ExitCode *int    `json:"exit_code" doc:"The command's exit code, 128 and the signal's number when a signal ended it; null while it runs, and with an error."`
	Error    *string `json:"error" enum:"unreachable,timeout,cancelled,sudo_failed,failed" doc:"Why the server has no exit code: unreachable, the master couldn't connect or sign in within 15 seconds; timeout, the command ran past its timeout; cancelled, the stream ended first; sudo_failed, sudo -n didn't run a command as root; failed, the session couldn't open, or ended without an exit status. Null with an exit code, and while it runs."`
	Message  *string `json:"message" doc:"What went wrong, with an error, such as the SSH error of an unreachable server."`
}

// ServerExec is a command's record: never its output.
type ServerExec struct {
	ID             string         `json:"id"`
	UserID         string         `json:"user_id" doc:"Who ran it."`
	Command        string         `json:"command" doc:"The command as written, with its ${NAME} references: never a variable's value."`
	NoRoot         bool           `json:"no_root" doc:"Whether it ran as the SSH user, or as nobody when that's root, rather than as root."`
	TimeoutSeconds int            `json:"timeout_seconds" doc:"How long it could run on each server."`
	Status         string         `json:"status" enum:"running,ended"`
	EndReason      *string        `json:"end_reason" enum:"finished,client_closed,permission_revoked,session_ended,project_deleted,master_restarted" doc:"finished when every server's command ended on its own; otherwise what ended the stream, which cancelled the servers that still ran. Null while it runs."`
	StartedAt      time.Time      `json:"started_at"`
	EndedAt        *time.Time     `json:"ended_at"`
	Servers        []ServerResult `json:"servers" doc:"Its servers, by name, with their results."`
}

// ServerOf returns the API's form of a command's server.
func ServerOf(r serverexecs.Server) ServerResult {
	return ServerResult{ServerID: r.ServerID, Name: r.Name, ExitCode: r.ExitCode, Error: r.Error, Message: r.Message}
}

// ExecOf returns the API's form of a command.
func ExecOf(e serverexecs.Exec) ServerExec {
	out := ServerExec{ID: e.ID, UserID: e.UserID, Command: e.Command, NoRoot: e.NoRoot, TimeoutSeconds: e.TimeoutSeconds,
		Status: e.Status, EndReason: e.EndReason, StartedAt: e.StartedAt.UTC(), Servers: make([]ServerResult, len(e.Servers))}
	if e.EndedAt != nil {
		out.EndedAt = new(e.EndedAt.UTC())
	}
	for i, r := range e.Servers {
		out.Servers[i] = ServerOf(r)
	}
	return out
}

// OutputLine is a line of a server's output, as the stream's output event
// has it.
type OutputLine struct {
	ServerID string `json:"server_id"`
	Name     string `json:"name" doc:"The server's name."`
	Stream   string `json:"stream" enum:"stdout,stderr"`
	Line     string `json:"line" doc:"The line, masked, without its line break."`
}

// ExecRequest is the body of a command.
type ExecRequest struct {
	Command   string   `json:"command" doc:"The shell command, run by sh on each server, which reads it on stdin: at most 16 KiB of UTF-8. ${NAME} references a variable of the project or the platform, which the server's shell gets exported; $${NAME} sends ${NAME} as it is." example:"df -h /"`
	ServerIDs []string `json:"server_ids,omitempty" required:"false" maxItems:"1000" doc:"The servers to run it on, by their IDs; or all."`
	All       bool     `json:"all,omitempty" required:"false" doc:"Run it on every server of the project, in place of server_ids."`
	NoRoot    bool     `json:"no_root,omitempty" required:"false" doc:"Run it as the server's SSH user, or as nobody when that's root, rather than as root, through sudo -n when the SSH user isn't root."`
	Timeout   int      `json:"timeout_seconds,omitempty" required:"false" minimum:"1" maximum:"3600" doc:"How long it may run on each server, from 1 to 3600 seconds; MYLAB_SERVER_EXEC_TIMEOUT, 300 by default, when it's left out." example:"60"`
}

type execInput struct {
	ProjectID string `path:"project_id" doc:"The project's ID."`
	Origin    string `header:"Origin" doc:"The origin of the page that runs the command, which browsers send: the master's own, or one of MYLAB_ALLOWED_ORIGINS, or a 403 origin_not_allowed."`
	Body      ExecRequest
}

type listInput struct {
	api.ListParams
	ProjectID string `path:"project_id" doc:"The project's ID."`
	Status    string `query:"status" enum:"running,ended" doc:"Only the commands with the status."`
	UserID    string `query:"user_id" doc:"Only the user's commands: another's needs members.manage, or it's a 403 permission_denied."`
	ServerID  string `query:"server_id" doc:"Only the commands that ran on the server."`
}

type listOutput struct {
	Body api.Page[ServerExec]
}

type getInput struct {
	ProjectID string `path:"project_id" doc:"The project's ID."`
	ExecID    string `path:"exec_id" doc:"The command's ID."`
}

type getOutput struct {
	Body ServerExec
}

// sink sends a command's stream as server-sent events, each with the next
// ID, in order.
type sink struct {
	sse *api.SSE
	mu  sync.Mutex
	seq int64
}

func (k *sink) send(event string, data any) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.seq++
	return k.sse.Send(strconv.FormatInt(k.seq, 10), event, data)
}

func (k *sink) Started(e serverexecs.Exec) error  { return k.send("started", ExecOf(e)) }
func (k *sink) Result(r serverexecs.Server) error { return k.send("result", ServerOf(r)) }
func (k *sink) Ended(e serverexecs.Exec) error    { return k.send("ended", ExecOf(e)) }
func (k *sink) Output(o serverexecs.Output) error {
	return k.send("output", OutputLine{ServerID: o.ServerID, Name: o.Name, Stream: o.Stream, Line: o.Line})
}

// execDoc describes the operation that runs a command.
var execDoc = fmt.Sprintf("Runs a shell command on the servers, or on all of the project's, and streams their output "+
	"as server-sent events: this POST is the stream, since the command lasts as long as it does, and its output is "+
	"kept nowhere. The master connects to each server over SSH, as for playbook runs, with its SSH user and key, "+
	"accepting only its pinned host key; no playbook, runner or run slot is used, so a run that hangs doesn't hold "+
	"a command up. %d servers run at once, and the others wait for their turn. The command goes to sh -s on stdin, "+
	"never as an argument, as root by default: through sudo -n when the SSH user isn't root, which is first checked "+
	"with sudo -n true. no_root runs it as the SSH user, or as nobody, through runuser, when that's root. Each "+
	"variable that the command references as ${NAME} is exported at the top of the script, in single quotes, so "+
	"that its value is data to the shell, and never code: \"${TOKEN}\" and sh -c 'echo ${TOKEN}' work, while "+
	"'${TOKEN}' in single quotes stays as it is. Only an upper-case ${NAME} is a reference, but a reserved name, "+
	"such as ${HOME}; $NAME is the shell's own, and $${NAME} sends ${NAME} as it is. The output is masked with the "+
	"project's mask set, as a run's is: a secret's value is [masked:NAME].\n\n"+
	"These checks come before the stream, in order, as problems: the permission, servers.exec, which is "+
	"root-equivalent, and whose denial is audited; the Origin (403 origin_not_allowed); the project's server_exec "+
	"setting, off, or reads without no_root (409 server_exec_disabled, whose details name the setting); the "+
	"command, the timeout and the servers (422 validation_failed, 404 server_not_found); the variables that it "+
	"references (422 variables_missing); and the user's %d streams (429 stream_limit_reached).\n\n"+
	"The events, each with an ID that counts from 1, and never resumed: started, {the command's record}, once "+
	"it's stored and server_exec.started recorded; output, {server_id, name, stream, line}, each line of a "+
	"server's stdout or stderr, a line over %d bytes split; result, {server_id, name, exit_code, error, message}, "+
	"once a server's command ended; ended, {the command's record}, once every server has its result, the end is "+
	"stored and server_exec.ended recorded. A server that doesn't connect and sign in within %d seconds is "+
	"unreachable, and holds no one up. At its timeout, a command gets SIGTERM, which reaches its process group "+
	"when the SSH user may signal it, and its session closes 2 seconds later: timeout. When the stream ends "+
	"first, because the client went away, or the guard ended it, each server that still runs is cancelled the "+
	"same way; the guard's end then sends ended, and closed with its reason. A process that ignores SIGTERM, "+
	"such as one that sudo runs as root, which the SSH user can't signal, runs on until it next writes, or "+
	"ends. The reasons of an end: %s. The errors of a server: %s.",
	serverexecs.Parallel, streams.MaxPerUser, serverexecs.MaxLineBytes, int(serverexecs.ConnectLimit.Seconds()),
	strings.Join(serverexecs.Reasons, ", "), strings.Join(serverexecs.Errors, ", "))

// RegisterServerExecs registers on a the operations of the commands on
// servers, which s serves. It's nil when a serves no requests, as for the
// OpenAPI document.
func RegisterServerExecs(a *api.API, s *serverexecs.Service) {
	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "run-server-exec",
			Method:      http.MethodPost,
			Path:        ExecsPath,
			Summary:     "Run a command on the project's servers",
			Description: execDoc,
			Tags:        []string{"Server commands"},
			Errors: []int{http.StatusForbidden, http.StatusNotFound, http.StatusConflict, http.StatusUnprocessableEntity,
				http.StatusTooManyRequests},
		},
		Permission: string(rbac.ServersExec),
	}, func(ctx context.Context, in *execInput) (*api.SSEOutput, error) {
		if err := s.Authorize(ctx, in.ProjectID); err != nil {
			return nil, err
		}
		if err := s.Streams.CheckOrigin(in.Origin); err != nil {
			return nil, err
		}
		p, err := s.Prepare(ctx, in.ProjectID, serverexecs.Request{Command: in.Body.Command, ServerIDs: in.Body.ServerIDs,
			All: in.Body.All, NoRoot: in.Body.NoRoot, Timeout: time.Duration(in.Body.Timeout) * time.Second})
		if err != nil {
			return nil, err
		}
		// The request's end releases the guard, unless the stream starts:
		// a client that's gone before it never gets one.
		stop := context.AfterFunc(ctx, p.Release)
		return api.ServeSSE(func(ctx context.Context, sse *api.SSE) error {
			if !stop() {
				return nil
			}
			e, err := p.Run(ctx, &sink{sse: sse})
			if err != nil {
				return err
			}
			switch reason := *e.EndReason; reason {
			case serverexecs.ReasonPermissionRevoked, serverexecs.ReasonSessionEnded, serverexecs.ReasonProjectDeleted:
				sse.Close(reason)
			}
			return nil
		}), nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "list-server-execs",
			Method:      http.MethodGet,
			Path:        ExecsPath,
			Summary:     "List the commands on the project's servers",
			Description: "Lists the project's commands on its servers, newest first: your own, with servers.exec, and " +
				"everyone's with members.manage too. A command holds who ran it, as written, on which servers, " +
				"when, and each server's exit code or error: never its output.",
			Tags:   []string{"Server commands"},
			Errors: []int{http.StatusNotFound},
		},
		Permission: string(rbac.ServersExec),
	}, func(ctx context.Context, in *listInput) (*listOutput, error) {
		before, err := in.After()
		if err != nil {
			return nil, err
		}
		list, err := s.List(ctx, in.ProjectID, serverexecs.Filter{Status: in.Status, UserID: in.UserID, ServerID: in.ServerID},
			before, in.Limit+1)
		if err != nil {
			return nil, err
		}
		items := make([]ServerExec, len(list))
		for i, e := range list {
			items[i] = ExecOf(e)
		}
		return &listOutput{Body: api.NewPage(items, in.Limit, func(e ServerExec) string { return e.ID })}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "get-server-exec",
			Method:      http.MethodGet,
			Path:        ExecPath,
			Summary:     "Read a command on the project's servers",
			Description: "Reads a command's record: your own, with servers.exec, or anyone's with members.manage too. " +
				"Another's is a 404 server_exec_not_found, as is one that doesn't exist.",
			Tags:   []string{"Server commands"},
			Errors: []int{http.StatusNotFound},
		},
		Permission: string(rbac.ServersExec),
	}, func(ctx context.Context, in *getInput) (*getOutput, error) {
		e, err := s.Get(ctx, in.ProjectID, in.ExecID)
		if err != nil {
			return nil, err
		}
		return &getOutput{Body: ExecOf(e)}, nil
	})
}
