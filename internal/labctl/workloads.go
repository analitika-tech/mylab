package labctl

import (
	"context"
	"flag"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// workloadKinds are the kinds of the workloads that a refresh and a
// webhook take (K8S-09).
var workloadKinds = []string{"deployment", "statefulset", "daemonset"}

// webhookTarget returns the target of a webhook's command: a Swarm
// service, by its name, or, as <kind>/<name> with --namespace, a
// Kubernetes workload (K8S-09); with the operation's ID of its kind, as
// prefix-service-webhook or prefix-workload-webhook names it, its
// parameters, and how it's named.
func webhookTarget(arg, namespace, prefix string) (op string, params map[string]string, what string, err error) {
	kind, name, isKube, err := kubeTarget(arg)
	if err != nil {
		return "", nil, "", err
	}
	if !isKube {
		if namespace != "" {
			return "", nil, "", usagef("--namespace is a workload's: name it <kind>/<name>")
		}
		return prefix + "-service-webhook", map[string]string{"service_name": arg}, "the service " + arg, nil
	}
	switch {
	case !contains(workloadKinds, kind):
		return "", nil, "", usagef("a webhook refreshes a deployment, statefulset or daemonset, not a %s", kind)
	case namespace == "":
		return "", nil, "", usagef("%s needs --namespace", arg)
	}
	return prefix + "-workload-webhook", map[string]string{"namespace": namespace, "kind": kind, "name": name},
		"the " + kind + " " + namespace + "/" + name, nil
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// namespaceFlag defines --namespace, of a workload's commands.
func namespaceFlag(fs *flag.FlagSet, namespace *string) {
	fs.StringVar(namespace, "namespace", "", "the Kubernetes `namespace` of <kind>/<name>")
}

// workloadCommands are a Kubernetes project's workloads (K8S-09).
func workloadCommands() *command {
	return group("workload", "A Kubernetes project's workloads, which its resources deployed",
		workloadRefreshCommand(),
		workloadRestartCommand(),
	)
}

func workloadRefreshCommand() *command {
	return workloadDeploymentCommand("refresh", "Pin a workload's images to the digests that their tags name now",
		`The workload is a deployment, statefulset or daemonset that a resource
deployed, named as deployment/whoami, with --namespace. Pull latest image: a
refresh is a deployment of the resource, which --follow follows; the next
deploy of the resource applies its file's tags again.`)
}

// workloadRestartCommand is labctl workload restart (DEP-12).
func workloadRestartCommand() *command {
	return workloadDeploymentCommand("restart", "Start a workload's pods again",
		`The workload is a deployment, statefulset or daemonset that a resource
deployed, named as deployment/whoami, with --namespace. As kubectl rollout
restart does, its pod template's kubectl.kubernetes.io/restartedAt is set
to the time, and its pods roll out again; nothing else of it changes. A
restart is a deployment of the resource, which --follow follows. One with 0
replicas has nothing to restart.`)
}

// workloadDeploymentCommand is a workload's command whose operation,
// <action>-workload, is a deployment of its resource: refresh (K8S-09), or
// restart (DEP-12).
func workloadDeploymentCommand(action, summary, doc string) *command {
	var (
		f         followFlags
		namespace string
	)
	op := action + "-workload"
	return &command{
		name: action, args: "<kind/name>", nargs: 1,
		summary: summary,
		ops:     []string{op},
		doc:     doc,
		flags: func(fs *flag.FlagSet) {
			f.define(fs)
			namespaceFlag(fs, &namespace)
		},
		run: func(ctx context.Context, a *app, in call) error {
			if err := f.check(); err != nil {
				return err
			}
			kind, name, isKube, err := kubeTarget(in.args[0])
			switch {
			case err != nil:
				return err
			case !isKube || !contains(workloadKinds, kind):
				return usagef("name the workload as deployment/<name>, statefulset/<name> or daemonset/<name>")
			case namespace == "":
				return usagef("%s needs --namespace", in.args[0])
			}
			fl, done := a.newFollower(deploymentKind, f)
			defer done()
			params := map[string]string{"namespace": namespace, "kind": kind, "name": name}
			res, err := a.do(ctx, op, params, nil, map[string]string{"trigger": "cli"},
				"labctl deployment list <resource>")
			if err != nil {
				return err
			}
			var r struct {
				Outcome      string `json:"outcome"`
				DeploymentID string `json:"deployment_id"`
			}
			if err := res.Decode(&r); err != nil {
				return err
			}
			if !f.follow {
				return a.printResource(res.Body, cols("Outcome outcome, Deployment deployment_id"), nil)
			}
			if r.Outcome == "queued" {
				a.notef("The %s waits for the resource's active deployment.", action)
				since, err := http.ParseTime(res.Header.Get("Date"))
				if err != nil {
					since = a.Now().Add(-time.Minute)
				}
				if r.DeploymentID, err = a.queuedWorkloadRefresh(ctx, fl, action, params, since); err != nil {
					return err
				}
			}
			a.notef("The deployment %s started.", r.DeploymentID)
			return fl.follow(ctx, r.DeploymentID)
		},
	}
}

// queuedWorkloadRefresh waits until the workload's refresh, or restart, as
// action says, that waits for its resource's active deployment starts, and
// returns its deployment's ID, as queuedRefresh does a service's: the
// resource is the one that the namespace's tree names for the workload.
func (a *app) queuedWorkloadRefresh(ctx context.Context, fl *follower, action string, w map[string]string,
	since time.Time) (string, error) {
	res, err := a.do(ctx, "get-cluster-namespace", map[string]string{"namespace": w["namespace"]}, nil, nil, "")
	if err != nil {
		return "", err
	}
	tree, err := decode(res.Body)
	if err != nil {
		return "", err
	}
	resource := ""
	if ws, ok := lookup(tree, "workloads").([]any); ok {
		for _, it := range ws {
			kind, _ := lookup(it, "kind").(string)
			if strings.EqualFold(kind, w["kind"]) && lookup(it, "name") == w["name"] {
				resource, _ = lookup(it, "resource.id").(string)
			}
		}
	}
	if resource == "" {
		return "", fmt.Errorf("the %s %s/%s has no resource: see it with labctl cluster tree --namespace %s",
			w["kind"], w["namespace"], w["name"], w["namespace"])
	}
	for {
		res, err := a.do(ctx, "list-resource-deployments", map[string]string{"resource_id": resource},
			url.Values{"limit": {"20"}, "action": {action}}, nil, "")
		if err != nil {
			return "", err
		}
		p, err := pageOf(res.Body)
		if err != nil {
			return "", err
		}
		for _, it := range p.Items {
			created, _ := lookup(it, "created_at").(string)
			t, err := time.Parse(time.RFC3339Nano, created)
			if err == nil && !t.Before(since) && lookup(it, "workload.namespace") == w["namespace"] &&
				lookup(it, "workload.kind") == w["kind"] && lookup(it, "workload.name") == w["name"] {
				id, _ := lookup(it, "id").(string)
				return id, nil
			}
		}
		fl.mu.Lock()
		interrupted := fl.interrupted > 0
		fl.mu.Unlock()
		if interrupted {
			a.notef("Stopped waiting: the %s still starts by itself. See it with: labctl deployment list %s", action, resource)
			return "", exitCode(exitInterrupted)
		}
		if err := a.Sleep(ctx, queuedRefreshPoll); err != nil {
			return "", err
		}
	}
}

func webhookGetCommand() *command {
	var namespace string
	return &command{
		name: "get", args: "<service|kind/name>", nargs: 1, summary: "Show a service's or a workload's webhook",
		ops:   []string{"get-service-webhook", "get-workload-webhook"},
		doc:   "A Kubernetes workload is named as deployment/whoami, with --namespace.",
		flags: func(fs *flag.FlagSet) { namespaceFlag(fs, &namespace) },
		run: func(ctx context.Context, a *app, in call) error {
			op, params, _, err := webhookTarget(in.args[0], namespace, "get")
			if err != nil {
				return err
			}
			res, err := a.do(ctx, op, params, nil, nil, "")
			if err != nil {
				return err
			}
			return a.printResource(res.Body, nil, printWebhook)
		},
	}
}

func webhookRevokeCommand() *command {
	var namespace string
	return &command{
		name: "revoke", args: "<service|kind/name>", nargs: 1, summary: "Revoke a service's or a workload's webhook",
		ops:   []string{"revoke-service-webhook", "revoke-workload-webhook"},
		doc:   "Its URL stops working at once. A Kubernetes workload is named as deployment/whoami, with --namespace.",
		flags: func(fs *flag.FlagSet) { namespaceFlag(fs, &namespace) },
		run: func(ctx context.Context, a *app, in call) error {
			op, params, _, err := webhookTarget(in.args[0], namespace, "revoke")
			if err != nil {
				return err
			}
			if _, err := a.do(ctx, op, params, nil, nil, "labctl webhook get "+in.args[0]); err != nil {
				return err
			}
			if a.opts.output != "table" {
				return nil
			}
			_, err = fmt.Fprintln(a.Stdout, "Webhook revoked.")
			return err
		},
	}
}
