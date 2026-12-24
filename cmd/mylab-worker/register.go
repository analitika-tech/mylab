package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/analitika-tech/myLab/internal/platform/buildinfo"
	"github.com/analitika-tech/myLab/internal/platform/secret"
	"github.com/analitika-tech/myLab/internal/worker/client"
	"github.com/analitika-tech/myLab/internal/worker/hostinfo"
	"github.com/analitika-tech/myLab/internal/worker/state"
)

// joinTokenPrefix starts every join token, and maxJoinToken bounds its
// line on stdin.
const (
	joinTokenPrefix = "mlj_"
	maxJoinToken    = 256
)

// registerTimeout bounds the registration's request.
const registerTimeout = 30 * time.Second

// register registers the worker with the master, with the join token on
// stdin, and writes the state.
func register(ctx context.Context, args []string, e env) int {
	fs, c := newFlags("register", "register --master-url <url> --server-id <id> [--allow-insecure] [--force] < join-token", e, true)
	masterURL := fs.String("master-url", "", "the master's `URL`, such as https://mylab.example.com (required)")
	serverID := fs.String("server-id", "", "the `ID` of this host's server in the join token's project (required)")
	allowInsecure := fs.Bool("allow-insecure", false, "allows an http:// master URL, which sends the credential in the clear: for development only")
	force := fs.Bool("force", false, "replaces the state of a registered worker")
	if code, ok := parse(fs, args); !ok {
		return code
	}
	if *masterURL == "" || *serverID == "" {
		_, _ = fmt.Fprintf(e.stderr, "%s register: --master-url and --server-id are required\n", name)
		fs.Usage()
		return exitUsage
	}
	log, err := c.logger(e.stderr)
	if err != nil {
		_, _ = fmt.Fprintf(e.stderr, "%s register: %v\n", name, err)
		return exitUsage
	}

	// Everything that can be checked here is, before the join token is
	// used.
	cl, err := client.New(*masterURL, *allowInsecure)
	if err != nil {
		log.Error("refusing to register", "error", err.Error())
		return exitUsage
	}
	if err := state.CheckDir(c.stateDir); err != nil {
		log.Error("refusing to register: the credential goes only in a 0700 directory of the current user's",
			"error", err.Error())
		return exitUsage
	}
	old, err := state.Load(c.stateDir)
	switch {
	case err == nil && !*force:
		log.Error("refusing to register: the worker is registered; --force replaces its state",
			"worker_id", old.WorkerID, "server_id", old.ServerID, "master_url", old.MasterURL)
		return exitUsage
	case err == nil:
		log.Warn("replacing the state of a registered worker", "worker_id", old.WorkerID, "server_id", old.ServerID)
	case !errors.Is(err, state.ErrNotFound):
		log.Warn("replacing an invalid state file", "error", err.Error())
	}
	tok, err := readJoinToken(e.stdin)
	if err != nil {
		log.Error("refusing to register", "error", err.Error())
		return exitUsage
	}
	defer tok.Wipe()
	info, err := hostinfo.Collect(ctx, e.host)
	if err != nil {
		log.Error("refusing to register", "error", err.Error())
		return exitUsage
	}
	if info.EngineErr != nil {
		log.Info("registering without a Docker engine ID", "error", info.EngineErr.Error())
	}

	rctx, cancel := context.WithTimeout(ctx, registerTimeout)
	defer cancel()
	reg, err := cl.Register(rctx, tok, client.Registration{
		ServerID: *serverID, Hostname: info.Hostname, OS: info.OS, Arch: info.Arch,
		WorkerVersion: buildinfo.Get().Version, EngineID: info.EngineID, HostKeys: info.HostKeys,
	})
	if err != nil {
		return registerFailed(log, err)
	}
	defer reg.Credential.Wipe()
	st := state.State{
		MasterURL: *masterURL, AllowInsecure: *allowInsecure,
		WorkerID: reg.WorkerID, ProjectID: reg.ProjectID, ServerID: reg.ServerID,
		Credential: reg.Credential, RegisteredAt: e.now().UTC().Truncate(time.Second),
	}
	if err := state.Save(c.stateDir, st); err != nil {
		log.Error("the master registered the worker, but its state can't be saved: fix that, and register again with "+
			"--force and a new join token", "worker_id", reg.WorkerID, "error", err.Error())
		return exitTransient
	}
	log.Info("registered", "worker_id", reg.WorkerID, "project_id", reg.ProjectID, "server_id", reg.ServerID,
		"engine_id", info.EngineID, "state_file", state.Path(c.stateDir))
	_ = printJSON(e.stdout, map[string]any{
		"worker_id": reg.WorkerID, "project_id": reg.ProjectID, "server_id": reg.ServerID,
		"registered_at": st.RegisteredAt,
	})
	return exitOK
}

// registerFailed logs why the registration failed and returns its exit
// code: 4 when the master refused the join token or what the worker said
// of its host, 2 when the request was wrong, as with a malformed server ID
// or a URL that isn't a master's, and 1 for what may pass.
func registerFailed(log *slog.Logger, err error) int {
	e, ok := errors.AsType[*client.Error](err)
	if !ok {
		log.Error("can't reach the master", "error", err.Error())
		return exitTransient
	}
	switch {
	case e.Transient():
		log.Error("the master failed; try again", "status", e.Status, "code", e.Code, "detail", e.Detail)
		return exitTransient
	case e.Status == http.StatusUnauthorized, e.Status == http.StatusForbidden,
		e.Code == client.CodeUnknownServer, e.Code == client.CodeHostKeyMismatch, e.Code == client.CodeHostInOtherProject:
		log.Error("the master refused the registration", "status", e.Status, "code", e.Code, "detail", e.Detail)
		return exitRefused
	default:
		log.Error("the registration is invalid", "status", e.Status, "code", e.Code, "detail", e.Detail)
		return exitUsage
	}
}

// readJoinToken reads the join token, one line of at most 256 bytes, from
// r: never a flag or an environment variable, which ps and /proc show.
func readJoinToken(r io.Reader) (secret.Value, error) {
	br := bufio.NewReaderSize(r, 2*maxJoinToken)
	line, err := br.ReadSlice('\n')
	defer clear(line)
	switch {
	case errors.Is(err, bufio.ErrBufferFull):
		return secret.Value{}, fmt.Errorf("the join token on stdin is longer than %d bytes", maxJoinToken)
	case err != nil && !errors.Is(err, io.EOF):
		return secret.Value{}, fmt.Errorf("reading the join token from stdin: %w", err)
	}
	line = bytes.TrimRight(line, "\r\n")
	switch {
	case len(line) == 0:
		return secret.Value{}, errors.New("no join token on stdin: pipe it in, as in: mylab-worker register ... < token-file")
	case len(line) > maxJoinToken:
		return secret.Value{}, fmt.Errorf("the join token on stdin is longer than %d bytes", maxJoinToken)
	case !bytes.HasPrefix(line, []byte(joinTokenPrefix)):
		return secret.Value{}, fmt.Errorf("stdin doesn't hold a join token, which starts with %s", joinTokenPrefix)
	}
	return secret.New(bytes.Clone(line)), nil
}
