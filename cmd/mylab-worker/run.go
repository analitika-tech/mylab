package main

import (
	"context"
	"errors"
	"fmt"

	"k8s.io/klog/v2"

	"github.com/analitika-tech/mylab/internal/platform/buildinfo"
	"github.com/analitika-tech/mylab/internal/worker/agent"
	"github.com/analitika-tech/mylab/internal/worker/driver"
	"github.com/analitika-tech/mylab/internal/worker/kubernetes"
	"github.com/analitika-tech/mylab/internal/worker/state"
	"github.com/analitika-tech/mylab/internal/worker/swarm"
	"github.com/analitika-tech/mylab/internal/worker/vitals"
)

// runWorker runs the worker until ctx ends, which SIGTERM and SIGINT do: it
// keeps its connection to the master (package agent), with the Swarm
// driver, which serves its commands while the host has Docker (WRK-08), and
// the Kubernetes driver, while the worker has credentials whose API server
// answers (K8S-03).
// Once the master revokes the worker, it marks its state revoked and exits
// 3, which stops systemd's restarts. With --in-cluster, it runs inside a
// connected Kubernetes cluster instead (runInCluster, K8S-11).
func runWorker(ctx context.Context, args []string, e env) int {
	fs, c := newFlags("run", "run [--in-cluster --master-url <url> [--allow-insecure] [--join-token-file <file>]]", e, true)
	inCluster := fs.Bool("in-cluster", false, "runs inside a connected Kubernetes cluster, as labctl cluster connect's StatefulSet runs it: "+
		"its state is its pod's Secret, and it registers with the join token of --join-token-file")
	var f inClusterFlags
	fs.StringVar(&f.masterURL, "master-url", "", "with --in-cluster: the master's `URL`, which the worker registers with")
	fs.BoolVar(&f.allowInsecure, "allow-insecure", false, "with --in-cluster: allows an http:// master URL, for development only")
	fs.StringVar(&f.joinTokenFile, "join-token-file", DefaultJoinTokenFile, "with --in-cluster: the `file` of the join token")
	if code, ok := parse(fs, args); !ok {
		return code
	}
	log, err := c.logger(e.stderr)
	if err != nil {
		_, _ = fmt.Fprintf(e.stderr, "%s run: %v\n", name, err)
		return exitUsage
	}
	if err := checkInClusterFlags(*inCluster, f); err != nil {
		_, _ = fmt.Fprintf(e.stderr, "%s run: %v\n", name, err)
		return exitUsage
	}
	if *inCluster {
		return runInCluster(ctx, e, log, f)
	}
	st, _, code := loadState(log, c.stateDir)
	if code != exitOK {
		return code
	}
	defer st.Credential.Wipe()
	log = log.With("worker_id", st.WorkerID)

	cfg := agent.Config{State: st, Log: log}
	if e.driver != nil {
		cfg.Drivers = []driver.Driver{e.driver}
	} else {
		sd, err := swarm.New(swarm.Options{Log: log})
		if err != nil {
			log.Error("can't set up the Swarm driver", "error", err.Error())
			return exitUsage
		}
		defer func() { _ = sd.Close() }()
		// client-go logs through klog: into the worker's log, structured.
		klog.SetSlogLogger(log.With("component", "client-go"))
		kd := kubernetes.New(kubernetes.Options{StateDir: c.stateDir, ServerID: st.ServerID,
			UserAgent: "mylab-worker/" + buildinfo.Get().Version, Log: log})
		defer kd.Close()
		cfg.Drivers = []driver.Driver{sd, kd}
		cfg.Vitals = vitals.New(vitals.Options{Docker: sd})
	}
	if e.tune != nil {
		e.tune(&cfg)
	}
	m := agent.New(cfg)
	log.Info("worker started", "build", buildinfo.Get(), "server_id", st.ServerID, "project_id", st.ProjectID,
		"master_url", st.MasterURL, "capabilities", m.Capabilities())

	if err := m.Run(ctx); errors.Is(err, agent.ErrRevoked) {
		moved, err := state.MarkRevoked(c.stateDir, st.WorkerID)
		switch {
		case err != nil:
			log.Error("can't mark the state revoked", "error", err.Error())
		case moved:
			log.Info("marked the state revoked", "state_file", c.stateDir+"/"+state.RevokedName)
		default:
			log.Info("left the state file alone: it holds another worker")
		}
		return exitRevoked
	} else if err != nil {
		log.Error("the worker failed", "error", err.Error())
		return exitTransient
	}
	log.Info("worker stopped")
	return exitOK
}
