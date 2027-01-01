package labctl

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"slices"
	"strings"
	"sync"

	"github.com/coder/websocket"
	"go.yaml.in/yaml/v4"

	"github.com/analitika-tech/mylab/internal/labctl/api"
	"github.com/analitika-tech/mylab/internal/labctl/client"
)

const (
	// sessionProtocol is the subprotocol of container sessions (SES-02).
	sessionProtocol = "mylab.session.v1"
	// maxStdin is the most input of a message.
	maxStdin = 32 << 10
	// The channels of the binary messages: the first byte of each.
	channelStdin  = 0
	channelStderr = 2
)

func execCommand() *command {
	var task, user, workdir, namespace, container string
	var noTTY bool
	return &command{
		name: "exec", args: "<service|pod/name|kind/name> [-- <command> [argument ...]]", nargs: 1, rest: true,
		summary: "Run a command in a service's or a pod's running container, or a shell without one",
		ops: []string{"open-service-session", "open-task-session", "open-pod-session", "get-cluster-namespace",
			"get-cluster-object"},
		doc: `The command runs as it is, not through a shell. It has a TTY when labctl's
stdin is a terminal. labctl exits with the command's exit code, or with 3 when
the session ends otherwise.

In a Kubernetes project, pod/<pod> runs it in a pod's container, with
--namespace, which myLab must manage, and -c for a pod of several containers,
or for an init container while it runs, as a native sidecar does.
deployment/<name>, statefulset/<name> or daemonset/<name> runs it in one of the
workload's ready pods, the first by name, which labctl names on stderr. Finding
that pod takes monitoring.read, besides container_sessions.create, which every
session takes.`,
		flags: func(fs *flag.FlagSet) {
			fs.StringVar(&task, "task", "", "the `task` to run it in, by its ID, rather than the service's first running one")
			fs.StringVar(&user, "user", "", "run it as this `user` of the container")
			fs.StringVar(&workdir, "workdir", "", "run it in this `directory` of the container")
			fs.BoolVar(&noTTY, "no-tty", false, "run it without a TTY, even when stdin is a terminal")
			kubeFlags(fs, &namespace, &container)
		},
		run: func(ctx context.Context, a *app, in call) error {
			if in.rest != nil && len(in.rest) == 0 {
				return usagef("there's no command after --")
			}
			kind, pod, isKube, err := kubeTarget(in.args[0])
			if err != nil {
				return err
			}
			open := map[string]any{"type": "open", "tty": a.Terminal != nil && !noTTY}
			if len(in.rest) > 0 {
				open["command"] = in.rest
			}
			if user != "" {
				open["user"] = user
			}
			if workdir != "" {
				open["workdir"] = workdir
			}
			if isKube {
				switch {
				case kind != "pod" && !contains(workloadKinds, kind):
					return usagef("labctl exec runs in a pod, pod/<pod>, which labctl cluster tree lists, or in one of a " +
						"deployment's, a statefulset's or a daemonset's, <kind>/<name>")
				case namespace == "":
					return usagef("%s needs --namespace", in.args[0])
				case task != "" || user != "" || workdir != "":
					return usagef("a pod's terminal has no --task, --user or --workdir: Kubernetes runs the command " +
						"as the container's user, in its working directory")
				}
				q := url.Values{}
				if container != "" {
					q.Set("container", container)
				}
				if kind != "pod" {
					return a.execWorkload(ctx, namespace, kind, pod, q, open)
				}
				return a.exec(ctx, "open-pod-session", map[string]string{"namespace": namespace, "pod": pod}, q, open)
			}
			if namespace != "" || container != "" {
				return usagef("--namespace and --container are a pod's or a workload's: name it pod/<pod> or <kind>/<name>")
			}
			id, err := a.resolve(ctx, "service", in.args[0])
			if err != nil {
				return err
			}
			op, param := "open-service-session", "service_id"
			if task != "" {
				if err := a.checkTask(ctx, id, task); err != nil {
					return err
				}
				op, param, id = "open-task-session", "task_id", task
			}
			return a.exec(ctx, op, map[string]string{param: id}, nil, open)
		},
	}
}

// checkTask returns an error unless the task is the service's.
func (a *app) checkTask(ctx context.Context, serviceID, task string) error {
	items, err := a.listAll(ctx, api.ByID("list-cluster-service-tasks"), map[string]string{"service_id": serviceID}, nil)
	if err != nil {
		return err
	}
	for _, it := range items {
		if lookup(it, "id") == task {
			return nil
		}
	}
	return fmt.Errorf("the service has no task %q: labctl service tasks lists them", task)
}

// execWorkload runs exec in the workload's pod that readyPod chooses, which
// it names on stderr before the session opens, so before the terminal is raw.
// It never tries another pod: the command would run twice, had it started.
func (a *app) execWorkload(ctx context.Context, namespace, kind, name string, query url.Values, open map[string]any) error {
	what := kind + "/" + name
	pod, err := a.readyPod(ctx, namespace, kind, name)
	if client.HasCode(err, "permission_denied") {
		return fmt.Errorf("finding a pod of %s takes monitoring.read, which pod/<pod> doesn't: %w", what, err)
	}
	if err != nil {
		return err
	}
	a.notef("Running in pod/%s, of %s.", pod, what)
	err = a.exec(ctx, "open-pod-session", map[string]string{"namespace": namespace, "pod": pod}, query, open)
	if client.HasCode(err, "not_found") {
		return fmt.Errorf("pod/%s, of %s, went away before the session opened, so nothing ran: run the command again: %w",
			pod, what, err)
	}
	return err
}

// readyPod returns the name of the workload's first ready pod, by name, that
// isn't being deleted. The namespace's tree has the workload's pods, a
// Deployment's ReplicaSets' too, but neither a pod's deletion nor its
// condition Ready, so each candidate's own object is read, until one fits.
func (a *app) readyPod(ctx context.Context, namespace, kind, name string) (string, error) {
	res, err := a.do(ctx, "get-cluster-namespace", map[string]string{"namespace": namespace}, nil, nil, "")
	if err != nil {
		return "", err
	}
	var tree struct {
		Workloads []struct {
			Kind, Name string
			Pods       []struct {
				Name, Phase       string
				Ready, Containers int
			}
		}
		Truncated bool
	}
	if err := res.Decode(&tree); err != nil {
		return "", err
	}
	// A tree that's cut short may lack the workload, or its ready pods.
	partial := ""
	if tree.Truncated {
		partial = " in the part of the namespace that the cluster answered, which is too large: name one as pod/<pod>"
	}
	found := false
	var pods []string
	for _, w := range tree.Workloads {
		if !strings.EqualFold(w.Kind, kind) || w.Name != name {
			continue
		}
		found = true
		for _, p := range w.Pods {
			if p.Phase == "Running" && p.Ready == p.Containers {
				pods = append(pods, p.Name)
			}
		}
	}
	if !found {
		return "", fmt.Errorf("there's no %s %q in the namespace %s%s", kind, name, namespace, partial)
	}
	slices.Sort(pods)
	for _, p := range pods {
		ok, err := a.podReady(ctx, namespace, p)
		if err != nil {
			return "", err
		}
		if ok {
			return p, nil
		}
	}
	if partial == "" {
		partial = ": labctl cluster tree --namespace " + namespace + " lists its pods"
	}
	return "", fmt.Errorf("%s/%s has no ready pod%s", kind, name, partial)
}

// podReady reports whether the pod is ready, and not being deleted. One
// that's gone isn't.
func (a *app) podReady(ctx context.Context, namespace, pod string) (bool, error) {
	res, err := a.do(ctx, "get-cluster-object", map[string]string{"namespace": namespace, "kind": "Pod", "name": pod}, nil, nil, "")
	if client.HasCode(err, "not_found") {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var o struct {
		YAML string `json:"yaml"`
	}
	if err := res.Decode(&o); err != nil {
		return false, err
	}
	var p struct {
		Metadata struct {
			DeletionTimestamp any `yaml:"deletionTimestamp"`
		} `yaml:"metadata"`
		Status struct {
			Conditions []struct {
				Type   string `yaml:"type"`
				Status string `yaml:"status"`
			} `yaml:"conditions"`
		} `yaml:"status"`
	}
	if err := yaml.Unmarshal([]byte(o.YAML), &p); err != nil {
		return false, fmt.Errorf("read the pod %s: %w", pod, err)
	}
	if p.Metadata.DeletionTimestamp != nil {
		return false, nil
	}
	for _, c := range p.Status.Conditions {
		if c.Type == "Ready" {
			return c.Status == "True", nil
		}
	}
	return false, nil
}

// exec opens the session of the operation, with the parameters, and relays
// it until it ends. It returns the command's exit code as an exitCode,
// unless that's 0.
func (a *app) exec(ctx context.Context, op string, params map[string]string, query url.Values,
	open map[string]any) error {
	project, err := a.projectID(ctx)
	if err != nil {
		return err
	}
	c, err := a.api()
	if err != nil {
		return err
	}
	params["project_id"] = project
	conn, err := c.Dial(ctx, client.Request{Op: api.ByID(op), Params: params, Query: query}, sessionProtocol)
	if err != nil {
		return err
	}
	defer func() { _ = conn.CloseNow() }()
	conn.SetReadLimit(1 << 20)
	tty := open["tty"] == true
	if tty {
		if cols, rows, err := a.Terminal.Size(); err == nil {
			open["cols"], open["rows"] = cols, rows
		}
	}
	if err := writeMessage(ctx, conn, open); err != nil {
		return err
	}
	if tty {
		restore, err := a.Terminal.Raw()
		if err != nil {
			return err
		}
		// Before anything else is printed.
		restoreOnce := sync.OnceFunc(restore)
		defer restoreOnce()
		stop := watchSize(a.Terminal, func(cols, rows int) {
			_ = writeMessage(ctx, conn, map[string]any{"type": "resize", "cols": cols, "rows": rows})
		})
		defer stop()
	}
	go sendStdin(ctx, conn, a.Stdin)
	return a.receive(ctx, conn)
}

// sendStdin sends the input, then its end.
func sendStdin(ctx context.Context, conn *websocket.Conn, in io.Reader) {
	buf := make([]byte, 1+maxStdin)
	buf[0] = channelStdin
	for {
		n, err := in.Read(buf[1:])
		if n > 0 && conn.Write(ctx, websocket.MessageBinary, buf[:1+n]) != nil {
			return
		}
		if err != nil {
			_ = writeMessage(ctx, conn, map[string]any{"type": "eof"})
			return
		}
	}
}

// receive prints the session's output until its end.
func (a *app) receive(ctx context.Context, conn *websocket.Conn) error {
	for {
		typ, data, err := conn.Read(ctx)
		if err != nil {
			if cause := context.Cause(ctx); cause != nil {
				return cause
			}
			return fmt.Errorf("the session was lost: %w", err)
		}
		if typ == websocket.MessageBinary {
			if len(data) == 0 {
				continue
			}
			w := a.Stdout
			if data[0] == channelStderr {
				w = a.Stderr
			}
			if _, err := w.Write(data[1:]); err != nil {
				return err
			}
			continue
		}
		var m struct {
			Type     string `json:"type"`
			Reason   string `json:"reason"`
			ExitCode *int   `json:"exit_code"`
			Error    *struct{ Code, Message string }
		}
		if err := json.Unmarshal(data, &m); err != nil || m.Type != "end" {
			continue
		}
		_ = conn.Close(websocket.StatusNormalClosure, "")
		switch {
		case m.Reason == "exited" && m.ExitCode != nil && *m.ExitCode == 0:
			return nil
		case m.Reason == "exited" && m.ExitCode != nil:
			return exitCode(*m.ExitCode)
		case m.Reason == "session_ended":
			return &client.ClosedError{Reason: m.Reason}
		case m.Error != nil:
			return fmt.Errorf("the session ended: %s: %s", m.Error.Code, m.Error.Message)
		}
		return errors.New("the session ended: " + m.Reason)
	}
}

func writeMessage(ctx context.Context, conn *websocket.Conn, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return conn.Write(ctx, websocket.MessageText, b)
}

// kubeKinds are the kinds that logs and exec take as <kind>/<name> in a
// Kubernetes project (K8S-08): a pod, or a workload, whose pods' logs
// labctl logs prints.
var kubeKinds = []string{"pod", "deployment", "statefulset", "daemonset", "replicaset", "job", "cronjob"}

// kubeTarget parses a pod's or a workload's <kind>/<name>. A Swarm
// service's name has no slash: ok is false for one.
func kubeTarget(s string) (kind, name string, ok bool, err error) {
	kind, name, ok = strings.Cut(s, "/")
	if !ok {
		return "", "", false, nil
	}
	kind = strings.ToLower(kind)
	if !slices.Contains(kubeKinds, kind) || name == "" || strings.Contains(name, "/") {
		return "", "", false, usagef("%q is neither a service nor <kind>/<name>, where kind is one of %s", s,
			strings.Join(kubeKinds, ", "))
	}
	return kind, name, true, nil
}

// kubeFlags defines the flags of a pod's or a workload's namespace and
// container.
func kubeFlags(fs *flag.FlagSet, namespace, container *string) {
	fs.StringVar(namespace, "namespace", "", "the Kubernetes `namespace` of pod/<pod> or <kind>/<name>")
	fs.StringVar(container, "container", "", "the pod's `container`, which a pod of several containers needs")
	fs.StringVar(container, "c", "", "short for --container")
}
