package builtins

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/analitika-tech/myLab/internal/master/projects"
)

// K3sClusterKey is k3s-cluster's key.
const K3sClusterKey = "k3s-cluster"

// K3sVersion is the k3s release that k3s-cluster installs unless a run's
// k3s_version names another (K8S-02): a ticket upgrades it, to a release at
// least 7 days old.
const K3sVersion = "v1.37.3+k3s1"

// K3sCluster forms a Kubernetes project's cluster with k3s on its servers,
// or brings it up to date with them (K8S-02). It runs after worker-install:
// the workers on control-plane nodes get a kubeconfig of their own, and the
// run succeeds once they've reconnected.
func K3sCluster(cfg ClusterConfig) Builtin {
	cfg.VerifyTimeout = cmp.Or(cfg.VerifyTimeout, DefaultSwarmVerifyTimeout)
	cfg.VerifyEvery = cmp.Or(cfg.VerifyEvery, DefaultSwarmVerifyEvery)
	return Builtin{
		Key:  K3sClusterKey,
		Name: "k3s cluster",
		Description: "Forms the project's Kubernetes cluster with k3s on its servers, or brings it up to date with " +
			"them: the servers whose cluster role is manager are its control plane, k3s servers with embedded etcd, " +
			"1, 3 or 5 of them, and the others its agents. It checks every host and the network between them first, " +
			"and changes nothing while one fails, listing every problem: 6443/tcp to the control plane, 10250/tcp " +
			"and 8472/udp between every two nodes, and 2379-2380/tcp between control-plane nodes, which it doesn't " +
			"open. It downloads k3s from its GitHub release, and checks its SHA-256. It runs after worker-install: " +
			"it gives the workers on control-plane nodes a kubeconfig of their own, for a ServiceAccount that reads " +
			"everything but Secrets, and writes only in the namespaces that myLab manages, and restarts them. " +
			"Running it again changes nothing; another k3s_version upgrades the nodes one at a time, the control " +
			"plane first.",
		ClusterType:  projects.Kubernetes,
		FormsCluster: true,
		File:         "k3s-cluster.yml",
		Parameters: []Parameter{
			{
				Name: "k3s_version", Type: TypeString, Default: K3sVersion,
				Description: "The k3s release to install, or to upgrade the nodes to, such as " + K3sVersion + ".",
			},
			{
				Name: "rotate_worker_credentials", Type: TypeBool, Default: false,
				Description: "Whether to replace the workers' token, and their kubeconfigs on the control-plane " +
					"nodes, which are otherwise written only where they're missing.",
			},
		},
		Verify: cfg.verifyK3s,
	}
}

// verifyK3s waits until the worker of every targeted control-plane server
// that has one is connected again, after the playbook restarted it with its
// kubeconfig, within VerifyTimeout, and writes a line for each server to
// the output. The playbook's Verify play has checked the nodes, with the
// workers' credentials: the master never reaches the cluster.
func (cfg ClusterConfig) verifyK3s(ctx context.Context, in Input, out io.Writer) error {
	if in.Check {
		_, err := fmt.Fprintln(out, "check mode: no worker was restarted, so none is verified")
		return err
	}
	if cfg.Worker == nil {
		return nil
	}
	targets := map[string]string{}
	roles := map[string]string{}
	for _, t := range in.Targets {
		targets[t.ID], roles[t.ID] = t.Name, t.ClusterRole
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
			if w.Registered && !w.Connected {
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
		name := cmp.Or(targets[id], id)
		w := workers[id]
		var line string
		switch {
		case !w.Registered:
			line = fmt.Sprintf("%s: no worker: run worker-install, which installs it", name)
		case !w.Connected:
			line = fmt.Sprintf("%s: the worker didn't reconnect", name)
			missing = append(missing, name)
		case roles[id] == "manager":
			line = fmt.Sprintf("%s: the worker is connected, with its kubeconfig", name)
		default:
			line = fmt.Sprintf("%s: the worker is connected; an agent's worker has no kubeconfig", name)
		}
		if _, err := fmt.Fprintln(out, line); err != nil {
			return err
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("the workers of %s didn't reconnect within %v", strings.Join(missing, ", "), cfg.VerifyTimeout)
	}
	return nil
}
