package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"runtime"
	"time"

	k8s "k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/klog/v2"

	"github.com/analitika-tech/mylab/internal/kubeconnect"
	"github.com/analitika-tech/mylab/internal/platform/buildinfo"
	"github.com/analitika-tech/mylab/internal/worker/agent"
	"github.com/analitika-tech/mylab/internal/worker/client"
	"github.com/analitika-tech/mylab/internal/worker/driver"
	"github.com/analitika-tech/mylab/internal/worker/incluster"
	"github.com/analitika-tech/mylab/internal/worker/kubernetes"
	"github.com/analitika-tech/mylab/internal/worker/state"
	"github.com/analitika-tech/mylab/protocol"
)

// DefaultJoinTokenFile is where the StatefulSet of labctl cluster connect
// mounts the join token (K8S-11).
const DefaultJoinTokenFile = kubeconnect.JoinDir + "/" + kubeconnect.JoinTokenKey

// inClusterFlags are run's flags inside a connected cluster.
type inClusterFlags struct {
	masterURL     string
	allowInsecure bool
	joinTokenFile string
}

// runInCluster runs the worker inside a connected Kubernetes cluster
// (K8S-11), as a pod of labctl cluster connect's StatefulSet, whose name
// and namespace the downward API gives in $POD_NAME and $POD_NAMESPACE. Its
// state is its ordinal's Secret: without one, it registers with the join
// token in its mounted Secret, for no server, unless the master revoked the
// worker that the same token registered. It serves the Kubernetes driver
// alone, with its pod's ServiceAccount, and reports no vitals: it isn't a
// host's. Once the master revokes it, it forgets its state, and exits 3.
func runInCluster(ctx context.Context, e env, log *slog.Logger, f inClusterFlags) int {
	podName, namespace := e.getenv("POD_NAME"), e.getenv("POD_NAMESPACE")
	if podName == "" || namespace == "" {
		log.Error("run --in-cluster needs $POD_NAME and $POD_NAMESPACE, as labctl cluster connect's StatefulSet sets them")
		return exitUsage
	}
	ordinal, err := incluster.Ordinal(podName)
	if err != nil {
		log.Error("refusing to run", "error", err.Error())
		return exitUsage
	}
	cfg, err := rest.InClusterConfig()
	if err != nil {
		log.Error("run --in-cluster runs only in a Kubernetes pod", "error", err.Error())
		return exitUsage
	}
	cs, err := k8s.NewForConfig(cfg)
	if err != nil {
		log.Error("can't build the Kubernetes client", "error", err.Error())
		return exitUsage
	}
	log = log.With("pod", podName)
	machineID, err := incluster.MachineID(ctx, cs, ordinal)
	if err != nil {
		log.Error("can't tell the worker's identity", "error", err.Error())
		return exitTransient
	}
	store := incluster.NewStore(cs, namespace, ordinal)
	st, code := inClusterState(ctx, e, log, store, f, podName, machineID)
	if code != exitOK {
		return code
	}
	defer st.Credential.Wipe()
	log = log.With("worker_id", st.WorkerID)

	klog.SetSlogLogger(log.With("component", "client-go"))
	kd := kubernetes.New(kubernetes.Options{InCluster: true,
		UserAgent: "mylab-worker/" + buildinfo.Get().Version, Log: log})
	defer kd.Close()
	acfg := agent.Config{State: st, Log: log, Drivers: []driver.Driver{kd},
		Host: func() protocol.Facts {
			return protocol.Facts{Hostname: podName, OS: runtime.GOOS, Arch: runtime.GOARCH, MachineID: machineID}
		}}
	if e.tune != nil {
		e.tune(&acfg)
	}
	m := agent.New(acfg)
	log.Info("worker started in the cluster", "build", buildinfo.Get(), "project_id", st.ProjectID,
		"master_url", st.MasterURL, "state_secret", store.Name)
	if err := m.Run(ctx); errors.Is(err, agent.ErrRevoked) {
		// The pod's own context may be ending: the Secret's update gets
		// its own time.
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		forgot, err := store.MarkRevoked(rctx, st.WorkerID)
		switch {
		case err != nil:
			log.Error("can't forget the revoked worker's state", "error", err.Error())
		case forgot:
			log.Info("forgot the revoked worker's state: labctl cluster connect registers it again")
		}
		return exitRevoked
	} else if err != nil {
		log.Error("the worker failed", "error", err.Error())
		return exitTransient
	}
	log.Info("worker stopped")
	return exitOK
}

// inClusterState returns the pod's state, registering the worker first
// when it has none.
func inClusterState(ctx context.Context, e env, log *slog.Logger, store *incluster.Store, f inClusterFlags,
	podName, machineID string) (state.State, int) {
	st, revoked, err := store.Load(ctx)
	if err == nil {
		return st, exitOK
	}
	if !errors.Is(err, state.ErrNotFound) {
		log.Error("can't load the state", "error", err.Error())
		return state.State{}, exitTransient
	}
	if f.masterURL == "" {
		log.Error("the worker isn't registered, and run --in-cluster has no --master-url to register with")
		return state.State{}, exitUsage
	}
	cl, err := client.New(f.masterURL, f.allowInsecure)
	if err != nil {
		log.Error("refusing to register", "error", err.Error())
		return state.State{}, exitUsage
	}
	tf, err := os.Open(f.joinTokenFile)
	if err != nil {
		log.Error("can't read the join token", "error", err.Error())
		return state.State{}, exitUsage
	}
	tok, err := readJoinToken(tf)
	_ = tf.Close()
	if err != nil {
		log.Error("refusing to register", "file", f.joinTokenFile, "error", err.Error())
		return state.State{}, exitUsage
	}
	defer tok.Wipe()
	hash := incluster.TokenHash(tok.Reveal())
	if revoked != "" && revoked == hash {
		log.Error("the master revoked this pod's worker, which the same join token registered: " +
			"labctl cluster connect mints a new one, and registers it again")
		return state.State{}, exitRevoked
	}
	rctx, cancel := context.WithTimeout(ctx, registerTimeout)
	defer cancel()
	reg, err := cl.Register(rctx, tok, client.Registration{
		InCluster: true, MachineID: machineID, Hostname: podName, OS: runtime.GOOS, Arch: runtime.GOARCH,
		WorkerVersion: buildinfo.Get().Version,
	})
	if err != nil {
		return state.State{}, registerFailed(log, err)
	}
	st = state.State{
		MasterURL: f.masterURL, AllowInsecure: f.allowInsecure, WorkerID: reg.WorkerID, ProjectID: reg.ProjectID,
		InCluster: true, Credential: reg.Credential, RegisteredAt: e.now().UTC().Truncate(time.Second),
	}
	if err := store.Save(ctx, st, hash); err != nil {
		reg.Credential.Wipe()
		log.Error("the master registered the worker, but its state can't be saved: the pod registers again "+
			"once it restarts, which replaces the worker", "worker_id", reg.WorkerID, "error", err.Error())
		return state.State{}, exitTransient
	}
	log.Info("registered", "worker_id", reg.WorkerID, "project_id", reg.ProjectID, "state_secret", store.Name)
	return st, exitOK
}

// checkInClusterFlags returns an error when run's flags of a connected
// cluster are given without --in-cluster.
func checkInClusterFlags(inCluster bool, f inClusterFlags) error {
	if inCluster {
		return nil
	}
	if f.masterURL != "" || f.allowInsecure || f.joinTokenFile != DefaultJoinTokenFile {
		return fmt.Errorf("--master-url, --allow-insecure and --join-token-file are run --in-cluster's")
	}
	return nil
}
