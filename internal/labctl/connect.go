package labctl

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"

	rbacv1 "k8s.io/api/rbac/v1"

	"github.com/analitika-tech/mylab/internal/kubeconnect"
	"github.com/analitika-tech/mylab/internal/labctl/client"
)

// kubeconfigFlags are the flags of the admin's kubeconfig.
type kubeconfigFlags struct {
	kubeconfig, context string
}

// add adds the flags to fs.
func (k *kubeconfigFlags) add(fs *flag.FlagSet) {
	fs.StringVar(&k.kubeconfig, "kubeconfig", "", "the admin's kubeconfig `file`: $KUBECONFIG's, else ~/.kube/config, when it's not given")
	fs.StringVar(&k.context, "kube-context", "", "the kubeconfig's `context`: its current one when it's not given")
}

// kube returns the admin's clients of the cluster.
func (a *app) kube(k kubeconfigFlags) (kubeconnect.Clients, error) {
	if a.Kube != nil {
		return a.Kube(k.kubeconfig, k.context)
	}
	return kubeconnect.Load(k.kubeconfig, k.context, "labctl/"+a.Version)
}

// connectCommand connects the project's existing Kubernetes cluster
// (K8S-11): with the admin's own kubeconfig, which never reaches the master,
// it applies the worker's namespace, roles and StatefulSet.
func connectCommand() *command {
	var (
		k             kubeconfigFlags
		replicas      int
		caFile        string
		clusterScoped bool
	)
	return &command{
		name: "connect", nargs: 0, summary: "Connect the project's existing Kubernetes cluster: run myLab's worker inside it",
		ops: []string{"connect-cluster"},
		doc: `For a project whose cluster is connected (project create --cluster-source
connected): with your own kubeconfig, which never leaves this machine, it
applies myLab's worker to the cluster, in the namespace mylab-system: its
ServiceAccount and roles, which read everything but Secrets and write only in
the namespaces that myLab manages, a join token from the master, and a
StatefulSet of the worker's image, of the master's version, whose pods meet
Pod Security's restricted profile. The workers then register, and labctl
worker list shows them.

Running it again, as after upgrading myLab, updates them to the master's
version, builds the read role again from the cluster's resources, and changes
nothing else. --ca-file gives the CA of the master's certificate, when a
private CA issued it. --output yaml prints the manifests instead, for a review
or GitOps: they hold the join token, so keep them as a secret. It needs
join_tokens.manage, and a kubeconfig that may create cluster roles.

--cluster-scoped gives the workers the cluster role mylab-worker-cluster too:
they may then create, change and delete every cluster-scoped kind that the
cluster serves now, but namespaces, such as CRDs and ClusterRoles, and bind
and escalate ClusterRoles, which amounts to the cluster's admin. The
project's deploys change only the kinds that a myLab admin allows the
project (labctl project update --cluster-kinds). Without it, the workers
write nowhere outside the project's namespaces, and a connect without it
removes the role that an earlier one gave.`,
		flags: func(fs *flag.FlagSet) {
			k.add(fs)
			fs.IntVar(&replicas, "replicas", 2, fmt.Sprintf("how many workers run, from 1 to %d", kubeconnect.MaxReplicas))
			fs.StringVar(&caFile, "ca-file", "", "the PEM `file` of the CA that issued the master's certificate, when the image's roots don't trust it")
			fs.BoolVar(&clusterScoped, "cluster-scoped", false, "let the workers change the cluster's cluster-scoped objects, such as CRDs, of the kinds that the project allows")
		},
		run: func(ctx context.Context, a *app, _ call) error {
			output := a.opts.output
			if output != "" && output != "table" && output != "yaml" {
				return usagef("cluster connect prints its manifests with --output yaml, or applies them: -o %s isn't either", output)
			}
			if replicas < 1 || replicas > kubeconnect.MaxReplicas {
				return usagef("--replicas must be from 1 to %d", kubeconnect.MaxReplicas)
			}
			var ca []byte
			if caFile != "" {
				b, err := os.ReadFile(caFile) //nolint:gosec // G304: the file that the user names.
				if err != nil {
					return err
				}
				if !strings.Contains(string(b), "-----BEGIN CERTIFICATE-----") {
					return usagef("--ca-file %s holds no PEM certificate", caFile)
				}
				ca = b
			}
			c, err := a.kube(k)
			if err != nil {
				return err
			}
			// What the cluster serves, before the master mints a token.
			rules, err := kubeconnect.ReadRules(c.Discovery)
			if err != nil {
				return fmt.Errorf("the cluster %s: %w", c.Server, err)
			}
			var clusterRules []rbacv1.PolicyRule
			if clusterScoped {
				if clusterRules, err = kubeconnect.ClusterRules(c.Discovery); err != nil {
					return fmt.Errorf("the cluster %s: %w", c.Server, err)
				}
			}
			replaces, err := kubeconnect.JoinTokenID(ctx, c.Typed)
			if err != nil {
				return fmt.Errorf("the cluster %s: can't read the worker's join token: %w", c.Server, err)
			}
			body := map[string]any{}
			// The manifests that it prints aren't applied yet: the
			// cluster's token works until they are, or it expires.
			if replaces != "" && output != "yaml" {
				body["replaces_join_token_id"] = replaces
			}
			res, err := a.do(ctx, "connect-cluster", nil, nil, body, "")
			if err != nil {
				return err
			}
			var conn struct {
				JoinToken struct {
					ID    string `json:"id"`
					Token string `json:"token"`
				} `json:"join_token"`
				WorkerURL     string `json:"worker_url"`
				WorkerImage   string `json:"worker_image"`
				WorkerVersion string `json:"worker_version"`
				AllowInsecure bool   `json:"allow_insecure"`
			}
			if err := res.Decode(&conn); err != nil {
				return err
			}
			defer func() { conn.JoinToken.Token = "" }()
			objs, err := kubeconnect.Objects(kubeconnect.Options{
				Image: conn.WorkerImage, WorkerURL: conn.WorkerURL, AllowInsecure: conn.AllowInsecure,
				JoinToken: conn.JoinToken.Token, JoinTokenID: conn.JoinToken.ID, Replicas: replicas, CA: ca, ReadRules: rules,
				ClusterScoped: clusterScoped, ClusterRules: clusterRules,
			})
			if err != nil {
				return err
			}
			if output == "yaml" {
				y, err := kubeconnect.YAML(objs)
				if err != nil {
					return err
				}
				a.notef("The manifests hold the worker's join token, which works for a day: keep them as a secret.")
				_, err = a.Stdout.Write(y)
				return err
			}
			applied, err := kubeconnect.Apply(ctx, c.Dynamic, objs)
			for _, ap := range applied {
				_, _ = fmt.Fprintf(a.Stdout, "%s %s %s\n", ap.Kind, strings.TrimPrefix(ap.Namespace+"/"+ap.Name, "/"), ap.Action)
			}
			if err != nil {
				return fmt.Errorf("the cluster %s: %w", c.Server, err)
			}
			if !clusterScoped {
				removed, err := kubeconnect.RemoveClusterRole(ctx, c.Typed)
				if err != nil {
					return fmt.Errorf("the cluster %s: %w", c.Server, err)
				}
				if removed {
					_, _ = fmt.Fprintf(a.Stdout, "ClusterRole %s removed: without --cluster-scoped, the workers change no "+
						"cluster-scoped object\n", kubeconnect.ClusterRole)
				}
			}
			// The project's namespaces, which a disconnect unbound.
			projectID, err := a.projectID(ctx)
			if err != nil {
				return err
			}
			bound, err := kubeconnect.Bind(ctx, c.Typed, projectID)
			if err != nil {
				return fmt.Errorf("the cluster %s: %w", c.Server, err)
			}
			for _, ns := range bound {
				_, _ = fmt.Fprintf(a.Stdout, "RoleBinding %s/%s bound\n", ns, kubeconnect.RoleBinding)
			}
			_, err = fmt.Fprintf(a.Stdout, "The cluster %s runs %d workers of %s, which register with %s: labctl worker list shows them.\n",
				c.Server, replicas, conn.WorkerImage, conn.WorkerURL)
			return err
		},
	}
}

// disconnectCommand disconnects the project's connected cluster: the
// master revokes the workers inside it, and the admin's kubeconfig deletes
// them from it.
func disconnectCommand() *command {
	var (
		k                kubeconfigFlags
		deleteNamespaces bool
		confirm          string
	)
	return &command{
		name: "disconnect", nargs: 0, summary: "Disconnect the project's connected cluster: remove myLab's worker from it",
		ops: []string{"disconnect-cluster"},
		doc: `The master revokes the workers inside the project's connected cluster, and
your kubeconfig then deletes from the cluster what cluster connect applied:
the namespace mylab-system, the worker's cluster roles and their bindings, and
its RoleBindings in the namespaces that myLab manages. Those namespaces stay,
with what runs in them, unless --delete-namespaces, whose --confirm takes the
project's name: then they're deleted, with everything in them. It needs
workers.manage.`,
		flags: func(fs *flag.FlagSet) {
			k.add(fs)
			fs.BoolVar(&deleteNamespaces, "delete-namespaces", false, "deletes the namespaces that myLab manages, with everything that runs in them")
			fs.StringVar(&confirm, "confirm", "", "the project's `name`, which confirms --delete-namespaces")
		},
		run: func(ctx context.Context, a *app, _ call) error {
			projectID, err := a.projectID(ctx)
			if err != nil {
				return err
			}
			if deleteNamespaces {
				res, err := a.do(ctx, "get-project", nil, nil, nil, "")
				if err != nil {
					return err
				}
				var p struct {
					Name string `json:"name"`
				}
				if err := res.Decode(&p); err != nil {
					return err
				}
				if confirm != p.Name {
					return usagef("--delete-namespaces deletes everything that runs in the project's namespaces: --confirm takes the project's name, %s", p.Name)
				}
			} else if confirm != "" {
				return usagef("--confirm is --delete-namespaces'")
			}
			c, err := a.kube(k)
			if err != nil {
				return err
			}
			tokenID, err := kubeconnect.JoinTokenID(ctx, c.Typed)
			if err != nil {
				return fmt.Errorf("the cluster %s: can't read the worker's join token: %w", c.Server, err)
			}
			res, err := a.do(ctx, "disconnect-cluster", nil, nil, nil, "")
			if err != nil {
				return err
			}
			var d struct {
				RevokedWorkerIDs []string `json:"revoked_worker_ids"`
			}
			if err := res.Decode(&d); err != nil {
				return err
			}
			if tokenID != "" {
				_, err := a.do(ctx, "revoke-join-token", map[string]string{"join_token_id": tokenID}, nil, nil, "")
				if p, ok := errors.AsType[*client.Problem](err); err != nil && (!ok || p.Code != "join_token_not_found") {
					a.notef("The join token %s isn't revoked: %v. It expires within a day.", tokenID, err)
				}
			}
			removed, err := kubeconnect.Remove(ctx, c.Typed, projectID, deleteNamespaces)
			if err != nil {
				return fmt.Errorf("the cluster %s: %w", c.Server, err)
			}
			_, _ = fmt.Fprintf(a.Stdout, "Revoked %d workers, and deleted mylab-system and the worker's cluster roles from %s.\n",
				len(d.RevokedWorkerIDs), c.Server)
			switch {
			case deleteNamespaces && len(removed.Namespaces) > 0:
				_, _ = fmt.Fprintf(a.Stdout, "Deleted the namespaces %s, with everything in them. The project still lists them.\n",
					strings.Join(removed.Namespaces, ", "))
			case len(removed.RoleBindings) == 1:
				_, _ = fmt.Fprintf(a.Stdout, "The namespace %s stays, with what runs in it.\n", removed.RoleBindings[0])
			case len(removed.RoleBindings) > 1:
				_, _ = fmt.Fprintf(a.Stdout, "The namespaces %s stay, with what runs in them.\n", strings.Join(removed.RoleBindings, ", "))
			}
			return nil
		},
	}
}
