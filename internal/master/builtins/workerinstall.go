package builtins

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"time"

	"github.com/analitika-tech/mylab/internal/master/apperr"
	"github.com/analitika-tech/mylab/internal/master/projects"
	"github.com/analitika-tech/mylab/internal/master/rbac"
	"github.com/analitika-tech/mylab/internal/master/store/queries"
	"github.com/analitika-tech/mylab/internal/master/workers"
	"github.com/analitika-tech/mylab/internal/platform/redact"
	"github.com/analitika-tech/mylab/internal/platform/secret"
)

// WorkerInstallKey is worker-install's key.
const WorkerInstallKey = "worker-install"

// ManageContainersParameter is worker-install's parameter in a bare-metal
// project that gives the workers access to Docker, on by default, or takes
// it away (P45).
const ManageContainersParameter = "manage_containers"

// CheckModeToken is the join token of a worker-install run in check mode,
// which mints none: a placeholder, which no task that would use it runs.
const CheckModeToken = "mlj_check_mode" //nolint:gosec // G101: a placeholder, which authenticates nothing.

// The defaults of WorkerInstallConfig's verification.
const (
	DefaultVerifyTimeout = 60 * time.Second
	DefaultVerifyEvery   = time.Second
)

// ErrWorkerInstallUnavailable refuses a worker-install run on a master
// without its services, or without worker binaries to serve.
var ErrWorkerInstallUnavailable = apperr.New(apperr.Unavailable, "worker_binaries_unavailable",
	"worker-install needs the worker binaries that the master serves, which it doesn't have: its readiness "+
		"check worker_binaries says why")

// RunTokens make, store and revoke the join tokens of runs: the workers
// service's.
type RunTokens interface {
	NewRunToken(ctx context.Context, projectID, runID, description string, uses int64, ttl time.Duration) (workers.RunToken, secret.Value, error)
	CreateRunToken(ctx context.Context, q *queries.Queries, rt workers.RunToken) error
	RevokeRunToken(ctx context.Context, rt workers.RunToken) error
}

// Connections tell the version of a server's active worker while it's
// connected: the gateway's.
type Connections interface {
	ConnectedVersion(ctx context.Context, projectID, serverID string) (string, error)
}

// WorkerInstallConfig is what worker-install needs of the master.
type WorkerInstallConfig struct {
	Tokens      RunTokens
	Connections Connections
	// WorkerURL is MYLAB_WORKER_URL: the master's URL for the workers.
	WorkerURL string
	// WorkerVersion is the version of the worker binaries that the master
	// serves, which the workers must report.
	WorkerVersion string
	// AllowInsecure lets the workers use an http:// WorkerURL: only in
	// development.
	AllowInsecure bool
	// VerifyTimeout and VerifyEvery bound the verification: how long it
	// waits for the workers, and how often it looks.
	VerifyTimeout, VerifyEvery time.Duration
	Log                        *slog.Logger
}

// WorkerInstall installs or upgrades the worker on the project's servers,
// registers it where needed, and succeeds once every targeted worker is
// connected (WRK-06).
func WorkerInstall(cfg WorkerInstallConfig) Builtin {
	cfg.VerifyTimeout = cmp.Or(cfg.VerifyTimeout, DefaultVerifyTimeout)
	cfg.VerifyEvery = cmp.Or(cfg.VerifyEvery, DefaultVerifyEvery)
	if cfg.Log == nil {
		cfg.Log = slog.New(slog.DiscardHandler)
	}
	return Builtin{
		Key:  WorkerInstallKey,
		Name: "Worker install",
		Description: "Installs or upgrades the myLab worker on the project's servers, of the master's own version, " +
			"which it downloads from the master: the system user mylab-worker, its state directory, the binary " +
			"and its systemd unit. It registers the worker where it isn't registered for its server, or with " +
			"reregister, with a join token that the run mints and revokes once it ends, and which only the " +
			"worker's stdin sees. The run succeeds once every server's worker is connected, within 60 s. It needs " +
			"no container runtime: install the workers first, on bare servers, then form the cluster, whose " +
			"commands each worker serves once it finds the runtime. In a bare-metal project, it gives the workers " +
			"access to the servers' Docker, unless manage_containers is off. Running it again changes nothing, and keeps " +
			"the workers; after an upgrade of the master, it replaces the binaries.",
		File: "worker-install.yml",
		Parameters: []Parameter{{
			Name: "reregister", Type: TypeBool, Default: false,
			Description: "Whether to register every server's worker again, which revokes the old ones as replaced.",
		}, {
			Name: ManageContainersParameter, Type: TypeBool, Default: true, ClusterTypes: []projects.ClusterType{projects.BareMetal},
			Description: "Whether myLab manages the servers' containers: it lists them, reads their logs, restarts one, and " +
				"opens a terminal in one, and never creates, starts, stops or deletes one. On, it adds the worker's " +
				"user, mylab-worker, to the group docker, which amounts to root on the server. Off, it takes the " +
				"user out of the group. It doesn't install Docker. Only a bare-metal project has it.",
		}},
		ExtraPermissions: []rbac.Permission{rbac.JoinTokensManage},
		Prepare:          cfg.prepare,
		Verify:           cfg.verify,
	}
}

// prepare mints the run's join token, for as many registrations as the run
// targets servers, expiring when the run times out, and gives the run the
// extra vars that the playbook uses: the token, which the output masks,
// the master's URL for the workers, and the workers' version. A run in
// check mode mints no token. The token is stored with the run, and revoked
// once the run ends.
func (cfg WorkerInstallConfig) prepare(ctx context.Context, in Input) (Preparation, error) {
	if cfg.Tokens == nil || cfg.WorkerVersion == "" {
		return Preparation{}, ErrWorkerInstallUnavailable
	}
	vars := map[string]any{
		"mylab_worker_url":     strings.TrimSuffix(cfg.WorkerURL, "/"),
		"mylab_worker_version": cfg.WorkerVersion,
		"mylab_allow_insecure": cfg.AllowInsecure,
	}
	if in.Check {
		vars["mylab_join_token"] = CheckModeToken
		return Preparation{ExtraVars: vars}, nil
	}
	rt, tok, err := cfg.Tokens.NewRunToken(ctx, in.ProjectID, in.RunID, "worker-install run "+in.RunID,
		int64(len(in.ServerIDs)), in.Timeout)
	if err != nil {
		return Preparation{}, err
	}
	vars["mylab_join_token"] = string(tok.Reveal())
	return Preparation{
		ExtraVars: vars,
		Mask:      []redact.Secret{{Label: "join_token", Value: tok}},
		Created: func(ctx context.Context, q *queries.Queries) error {
			return cfg.Tokens.CreateRunToken(ctx, q, rt)
		},
		Cleanup: func() {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			if err := cfg.Tokens.RevokeRunToken(ctx, rt); err != nil {
				cfg.Log.Error("can't revoke a worker-install run's join token", "playbook_run_id", rt.RunID,
					"join_token_id", rt.ID, "error", err.Error())
			}
		},
	}, nil
}

// verify waits until every server that the run targets has an active
// worker, connected, of the master's worker version, within VerifyTimeout,
// and writes a line for each to the output. A server still without one
// fails the run.
func (cfg WorkerInstallConfig) verify(ctx context.Context, in Input, out io.Writer) error {
	if in.Check {
		_, err := fmt.Fprintln(out, "check mode: no worker was installed, so none is verified")
		return err
	}
	if cfg.Connections == nil {
		return ErrWorkerInstallUnavailable
	}
	names := map[string]string{}
	for _, t := range in.Targets {
		names[t.ID] = t.Name
	}
	deadline := time.Now().Add(cfg.VerifyTimeout)
	versions := map[string]string{}
	for {
		missing := 0
		for _, id := range in.ServerIDs {
			v, err := cfg.Connections.ConnectedVersion(ctx, in.ProjectID, id)
			if err != nil {
				return err
			}
			versions[id] = v
			if v != cfg.WorkerVersion {
				missing++
			}
		}
		if missing == 0 || time.Now().After(deadline) {
			break
		}
		t := time.NewTimer(cfg.VerifyEvery)
		select {
		case <-ctx.Done():
			t.Stop()
			return context.Cause(ctx)
		case <-t.C:
		}
	}
	var missing []string
	for _, id := range in.ServerIDs {
		name := cmp.Or(names[id], id)
		var line string
		switch v := versions[id]; v {
		case cfg.WorkerVersion:
			line = fmt.Sprintf("%s: connected, worker %s", name, v)
		case "":
			line = fmt.Sprintf("%s: no worker connected", name)
			missing = append(missing, name)
		default:
			line = fmt.Sprintf("%s: connected, worker %s, not %s", name, v, cfg.WorkerVersion)
			missing = append(missing, name)
		}
		if _, err := fmt.Fprintln(out, line); err != nil {
			return err
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("no worker %s connected within %v for %s", cfg.WorkerVersion, cfg.VerifyTimeout,
			strings.Join(missing, ", "))
	}
	return nil
}
