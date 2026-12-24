package builtins

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/analitika-tech/mylab/internal/master/projects"
	"github.com/analitika-tech/mylab/protocol"
)

// SwarmClusterKey is swarm-cluster's key.
const SwarmClusterKey = "swarm-cluster"

// The defaults of ClusterConfig's verification: how long it waits for the
// workers to reconnect (WRK-08, K8S-02), and how often it looks.
const (
	DefaultSwarmVerifyTimeout = 2 * time.Minute
	DefaultSwarmVerifyEvery   = time.Second
)

// ServerWorker is a server's worker, as the verifications of swarm-cluster
// and k3s-cluster see it.
type ServerWorker struct {
	// Registered says that the server has an active worker.
	Registered bool
	// Connected says that it's connected now: Capabilities are the
	// commands that its connection advertises, and Docker and
	// EngineVersion what its facts say of Docker.
	Connected     bool
	Capabilities  []string
	Docker        string
	EngineVersion string
}

// withDocker reports whether the worker is connected with Docker: it
// advertises swarm.list_nodes, and its Docker is ready, or, for a worker
// older than WRK-08, which doesn't say, its engine answered.
func (w ServerWorker) withDocker() bool {
	ready := w.Docker == protocol.DockerReady || (w.Docker == "" && w.EngineVersion != "")
	return w.Connected && ready && slices.Contains(w.Capabilities, protocol.CmdSwarmListNodes)
}

// ClusterConfig is what the verifications of the built-ins that form a
// cluster, swarm-cluster and k3s-cluster, need of the master.
type ClusterConfig struct {
	// Worker returns the server's worker. When it's nil, the verification
	// checks nothing.
	Worker func(ctx context.Context, projectID, serverID string) (ServerWorker, error)
	// VerifyTimeout and VerifyEvery bound the verification.
	VerifyTimeout, VerifyEvery time.Duration
}

// SwarmCluster forms a project's Docker Swarm from its servers, or brings
// it up to date with them. It runs after worker-install (WRK-08): it adds
// the workers to the docker group and restarts them, and succeeds once each
// targeted server's worker has reconnected with Docker.
func SwarmCluster(cfg ClusterConfig) Builtin {
	cfg.VerifyTimeout = cmp.Or(cfg.VerifyTimeout, DefaultSwarmVerifyTimeout)
	cfg.VerifyEvery = cmp.Or(cfg.VerifyEvery, DefaultSwarmVerifyEvery)
	return Builtin{
		Key:  SwarmClusterKey,
		Name: "Swarm cluster",
		Description: "Forms the project's Docker Swarm from its servers, or brings it up to date with them: the " +
			"servers whose cluster role is manager are its managers, and the others its workers. It installs Docker " +
			"Engine where it's missing, from Docker's apt repository on Debian and Ubuntu, starts the swarm on the " +
			"first manager unless one manages it already, joins the other servers, promotes and demotes nodes to " +
			"their servers' roles, and labels each node with mylab.server_id and mylab.project_id. It runs after " +
			"worker-install: it adds each server's worker to the docker group and restarts it, and the run " +
			"succeeds once those workers have reconnected with Docker, within 2 minutes; a server without a worker " +
			"is formed all the same. It changes nothing while a server is in another swarm, which it names, and " +
			"running it again changes nothing. It leaves alone the nodes that aren't the project's servers, and " +
			"doesn't open the ports that Swarm needs between the servers: 2377/tcp, 7946/tcp and udp, and 4789/udp. " +
			"Before it changes the swarm, it checks them, from every server to every manager's 2377/tcp and between " +
			"every two servers, and each server's address, and fails with every blocked path at once (RUN-06).",
		ClusterType:  projects.Swarm,
		FormsCluster: true,
		File:         "swarm-cluster.yml",
		Parameters: []Parameter{{
			Name: "install_docker", Type: TypeBool, Default: true,
			Description: "Whether to install Docker Engine where it's missing, from Docker's apt repository, on " +
				"Debian and Ubuntu. Otherwise, a server without Docker fails the run.",
		}, {
			Name: "reset_failed_joins", Type: TypeBool, Default: false,
			Description: "Whether to reset the servers left in a failed join, whose swarm state is error or " +
				"pending, and that aren't nodes of the leader's swarm: they run docker swarm leave --force before " +
				"the network check. A server in active or locked state is never reset. A dry run lists them, and " +
				"resets none (RUN-06).",
		}},
		Verify: cfg.verify,
	}
}

// verify waits until the worker of every targeted server that has one is
// connected with Docker, advertising swarm.list_nodes, within
// VerifyTimeout, and writes a line for each server to the output: a server
// without a worker says to run worker-install. A worker still without
// Docker fails the run, with its server's name.
func (cfg ClusterConfig) verify(ctx context.Context, in Input, out io.Writer) error {
	if in.Check {
		_, err := fmt.Fprintln(out, "check mode: no worker was restarted, so none is verified")
		return err
	}
	if cfg.Worker == nil {
		return nil
	}
	names := map[string]string{}
	for _, t := range in.Targets {
		names[t.ID] = t.Name
	}
	deadline := time.Now().Add(cfg.VerifyTimeout)
	workers := map[string]ServerWorker{}
	for {
		waiting := 0
		for _, id := range in.ServerIDs {
			w, err := cfg.Worker(ctx, in.ProjectID, id)
			if err != nil {
				return err
			}
			workers[id] = w
			if w.Registered && !w.withDocker() {
				waiting++
			}
		}
		if waiting == 0 || time.Now().After(deadline) {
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
		w := workers[id]
		var line string
		switch {
		case !w.Registered:
			line = fmt.Sprintf("%s: no worker: run worker-install, which installs it", name)
		case w.withDocker():
			line = fmt.Sprintf("%s: the worker is connected, with Docker", name)
		case !w.Connected:
			line = fmt.Sprintf("%s: the worker didn't reconnect", name)
			missing = append(missing, name)
		default:
			line = fmt.Sprintf("%s: the worker is connected, but without Docker (%s)", name, cmp.Or(w.Docker, "unknown"))
			missing = append(missing, name)
		}
		if _, err := fmt.Fprintln(out, line); err != nil {
			return err
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("the workers of %s didn't reconnect with Docker within %v", strings.Join(missing, ", "),
			cfg.VerifyTimeout)
	}
	return nil
}
