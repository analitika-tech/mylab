package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/analitika-tech/myLab/internal/worker/client"
	"github.com/analitika-tech/myLab/internal/worker/state"
)

// whoamiTimeout bounds each whoami request.
const whoamiTimeout = 30 * time.Second

// loadState loads the state and returns a client of its master, or logs
// why it can't and returns exitUsage.
func loadState(log *slog.Logger, dir string) (state.State, *client.Client, int) {
	st, err := state.Load(dir)
	if errors.Is(err, state.ErrNotFound) {
		log.Error("the worker isn't registered: run mylab-worker register", "state_file", state.Path(dir))
		return state.State{}, nil, exitUsage
	}
	if err != nil {
		log.Error("can't load the state", "error", err.Error())
		return state.State{}, nil, exitUsage
	}
	cl, err := client.New(st.MasterURL, st.AllowInsecure)
	if err != nil {
		log.Error("can't load the state", "error", err.Error())
		return state.State{}, nil, exitUsage
	}
	return st, cl, exitOK
}

// rejected reports whether err is the master's refusal of the credential:
// revoked, or unknown.
func rejected(err error) (*client.Error, bool) {
	e, ok := errors.AsType[*client.Error](err)
	return e, ok && e.Status == http.StatusUnauthorized
}

// whoami prints who the master says the worker is.
func whoami(ctx context.Context, args []string, e env) int {
	fs, c := newFlags("whoami", "whoami", e, true)
	if code, ok := parse(fs, args); !ok {
		return code
	}
	log, err := c.logger(e.stderr)
	if err != nil {
		_, _ = fmt.Fprintf(e.stderr, "%s whoami: %v\n", name, err)
		return exitUsage
	}
	st, cl, code := loadState(log, c.stateDir)
	if code != exitOK {
		return code
	}
	defer st.Credential.Wipe()
	wctx, cancel := context.WithTimeout(ctx, whoamiTimeout)
	defer cancel()
	id, err := cl.Whoami(wctx, st.Credential)
	if err != nil {
		if e, ok := rejected(err); ok {
			log.Error("the master doesn't accept the credential: run worker-install again", "worker_id", st.WorkerID,
				"code", e.Code, "detail", e.Detail)
			return exitRevoked
		}
		log.Error("can't ask the master", "error", err.Error())
		return exitTransient
	}
	if err := printJSON(e.stdout, id); err != nil {
		return exitTransient
	}
	return exitOK
}
