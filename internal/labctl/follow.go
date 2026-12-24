package labctl

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/analitika-tech/myLab/internal/labctl/api"
	"github.com/analitika-tech/myLab/internal/labctl/client"
)

// kind is a long-running operation, whose output is streamed: a playbook run
// or a deployment.
type kind struct {
	// what is what it's called, command the command of its resource, and
	// param its ID's name in the API's paths.
	what, command, param string
	// get, output and cancel are its operations.
	get, output, cancel string
	cols                []column
}

var (
	runKind = kind{
		what: "run", command: "playbook-run", param: "run_id", get: "get-playbook-run", output: "stream-playbook-run-output",
		cancel: "cancel-playbook-run", cols: runInfo,
	}
	deploymentKind = kind{
		what: "deployment", command: "deployment", param: "deployment_id", get: "get-deployment", output: "stream-deployment-output",
		cancel: "cancel-deployment", cols: deploymentInfo,
	}
)

// followFlags are the flags of the commands that start something and can
// follow it.
type followFlags struct {
	follow, cancelOnInterrupt bool
}

func (f *followFlags) define(fs *flag.FlagSet) {
	fs.BoolVar(&f.follow, "follow", false, "stream the output until the end, and exit with 0, 1 or 2 for succeeded, failed or cancelled")
	fs.BoolVar(&f.cancelOnInterrupt, "cancel-on-interrupt", false, "with --follow, Ctrl-C cancels it, rather than only stop following")
}

func (f *followFlags) check() error {
	if f.cancelOnInterrupt && !f.follow {
		return usagef("--cancel-on-interrupt needs --follow")
	}
	return nil
}

// follower follows one run or deployment. It handles the interrupts from
// before the request that starts it, so that one that comes in between isn't
// lost.
type follower struct {
	a       *app
	kind    kind
	cancelP bool // cancel on an interrupt
	// stack is the ID of the stack whose deploy it follows, or "": after a
	// deploy that fails, it prints the restore that the inventory suggests
	// (#243).
	stack string

	mu          sync.Mutex
	id          string
	interrupted int
	// stop ends the following.
	stop context.CancelFunc
}

// newFollower returns a follower that handles the interrupts until done is
// called.
func (a *app) newFollower(k kind, f followFlags) (fl *follower, done func()) {
	fl = &follower{a: a, kind: k, cancelP: f.cancelOnInterrupt}
	if !f.follow {
		return fl, func() {}
	}
	h := fl.interrupt
	a.onInterrupt.Store(&h)
	return fl, func() { a.onInterrupt.Store(nil) }
}

// interrupt handles Ctrl-C: the first one cancels, when it should, and
// otherwise, or the second time, the following stops.
func (f *follower) interrupt() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.interrupted++
	if f.id == "" {
		return
	}
	f.act()
}

// act does what the interrupts so far ask for, with f.mu held.
func (f *follower) act() {
	if f.cancelP && f.interrupted == 1 {
		f.a.notef("Cancelling the %s. Press Ctrl-C again to stop following it.", f.kind.what)
		id := f.id
		go func() {
			_, err := f.a.do(context.Background(), f.kind.cancel, map[string]string{f.kind.param: id}, nil, nil, "")
			// One that finished meanwhile says how by itself.
			if err != nil && !strings.HasSuffix(codeOf(err), "_finished") {
				f.a.notef("%s: can't cancel the %s: %v", name, f.kind.what, err)
			}
		}()
		return
	}
	f.stop()
}

func codeOf(err error) string {
	if p, ok := errors.AsType[*client.Problem](err); ok {
		return p.Code
	}
	return ""
}

// follow streams the output of the run or deployment with the ID to stdout,
// until it ends, and returns nil when it succeeded, or the exit code. With
// --output json or yaml, stdout is for the resource as it ended, and the
// output goes to stderr.
func (f *follower) follow(ctx context.Context, id string) error {
	a := f.a
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	// Looked up before, for the messages.
	project, err := a.projectID(ctx)
	if err != nil {
		return err
	}
	f.mu.Lock()
	f.id, f.stop = id, stop
	if f.interrupted > 0 {
		f.act()
	}
	f.mu.Unlock()

	w := a.Stdout
	if a.opts.output != "table" {
		w = a.Stderr
	}
	c, err := a.api()
	if err != nil {
		return err
	}
	status, newline := "", true
	params := map[string]string{"project_id": project, f.kind.param: id}
	err = c.Stream(ctx, client.Request{Op: api.ByID(f.kind.output), Params: params}, func(e client.Event) error {
		var d struct {
			Text   string `json:"text"`
			Status string `json:"status"`
		}
		switch e.Name {
		case "output":
			if err := json.Unmarshal(e.Data, &d); err != nil {
				return err
			}
			if d.Text != "" {
				newline = strings.HasSuffix(d.Text, "\n")
			}
			_, err := io.WriteString(w, d.Text)
			return err
		case "end":
			if err := json.Unmarshal(e.Data, &d); err != nil {
				return err
			}
			status = d.Status
			return client.ErrStop
		}
		return nil
	})
	if !newline {
		_, _ = io.WriteString(w, "\n")
	}
	again := fmt.Sprintf("labctl %s output %s --follow --project %s", f.kind.command, id, project)
	if a.opts.context != "" {
		again += " --context " + a.opts.context
	}
	f.mu.Lock()
	interrupted := f.interrupted > 0
	f.mu.Unlock()
	if err != nil {
		if interrupted && errors.Is(err, context.Canceled) {
			a.notef("Stopped following: the %s goes on. Follow it again with: %s", f.kind.what, again)
			return exitCode(exitInterrupted)
		}
		a.notef("The %s may still go on. Follow it again with: %s", f.kind.what, again)
		return err
	}
	if a.opts.output != "table" || status == "failed" && f.kind.what == "run" {
		res, err := c.Call(context.WithoutCancel(ctx), client.Request{Op: api.ByID(f.kind.get), Params: params})
		if err != nil {
			return err
		}
		if _, err := a.printJSON(res.Body); err != nil {
			return err
		}
		var r struct {
			Error *struct{ Code, Message string } `json:"error"`
		}
		if json.Unmarshal(res.Body, &r) == nil && r.Error != nil {
			a.notef("%s: %s", r.Error.Code, r.Error.Message)
		}
	}
	a.notef("The %s %s: %s.", f.kind.what, id, status)
	if status == "failed" && f.stack != "" {
		f.suggestRestore(context.WithoutCancel(ctx), project)
	}
	return statusCode(status)
}

// suggestRestore prints, after the stack's deploy that failed, the restore
// that the project's inventory suggests in its deployment_failed: when the
// failed revision is the stack's latest, and an older one is the last that
// deployed, which the next deploy would otherwise not take (#243, #254). It prints nothing when
// there's no such restore, or the inventory can't be read: the deploy's
// output has said why it failed.
func (f *follower) suggestRestore(ctx context.Context, project string) {
	a := f.a
	c, err := a.api()
	if err != nil {
		return
	}
	res, err := c.Call(ctx, client.Request{Op: api.ByID("get-project-inventory"), Params: map[string]string{"project_id": project}})
	if err != nil {
		a.debugf("the inventory, for the restore that it suggests: %v", err)
		return
	}
	var inv struct {
		Attention struct {
			Items []struct {
				Code     string `json:"code"`
				Message  string `json:"message"`
				Resource *struct {
					Type string `json:"type"`
					ID   string `json:"id"`
				} `json:"resource"`
				Command *string `json:"command"`
			} `json:"items"`
		} `json:"attention"`
	}
	if err := res.Decode(&inv); err != nil {
		a.debugf("the inventory, for the restore that it suggests: %v", err)
		return
	}
	for _, it := range inv.Attention.Items {
		if it.Code != "deployment_failed" || it.Resource == nil || it.Resource.Type != "stack" || it.Resource.ID != f.stack ||
			it.Command == nil || !strings.HasPrefix(*it.Command, "labctl revision restore ") {
			continue
		}
		command := *it.Command
		if a.opts.context != "" {
			command += " --context " + a.opts.context
		}
		a.notef("%s", it.Message)
		a.notef("Restore it with: %s", command)
		return
	}
}

// statusCode returns the exit code of how a run or a deployment ended, or nil
// when it succeeded.
func statusCode(status string) error {
	switch status {
	case "succeeded":
		return nil
	case "failed":
		return exitCode(exitFailed)
	case "cancelled":
		return exitCode(exitCancelled)
	}
	return fmt.Errorf("it ended with the status %q, which this labctl doesn't know", status)
}

// started prints what a request started, or follows it.
func (f *follower) started(ctx context.Context, body []byte, follow bool) error {
	a := f.a
	var r struct {
		ID string `json:"id"`
	}
	if err := (client.Response{Body: body}).Decode(&r); err != nil {
		return err
	}
	if follow {
		a.notef("The %s %s started.", f.kind.what, r.ID)
		return f.follow(ctx, r.ID)
	}
	if err := a.printResource(body, f.kind.cols, nil); err != nil {
		return err
	}
	a.notef("Follow it with: labctl %s output %s --follow", f.kind.command, r.ID)
	return nil
}

// outputCommand prints the output of a run or a deployment.
func outputCommand(k kind) *command {
	var f followFlags
	return &command{
		name: "output", args: "<" + k.what + ">", nargs: 1, summary: "Print a " + k.what + "'s output, or follow it", ops: []string{k.output},
		flags: f.define,
		run: func(ctx context.Context, a *app, in call) error {
			if err := f.check(); err != nil {
				return err
			}
			if f.follow {
				fl, done := a.newFollower(k, f)
				defer done()
				return fl.follow(ctx, in.args[0])
			}
			project, err := a.projectID(ctx)
			if err != nil {
				return err
			}
			c, err := a.api()
			if err != nil {
				return err
			}
			return c.Copy(ctx, client.Request{
				Op: api.ByID(k.output), Params: map[string]string{"project_id": project, k.param: in.args[0]},
				Query: url.Values{"format": {"text"}},
			}, a.Stdout)
		},
	}
}

// timeoutFlag is a flag for a field timeout_seconds, as a duration.
func timeoutFlag(fs *flag.FlagSet, d *time.Duration) {
	fs.DurationVar(d, "timeout", 0, "the longest `duration` that it may take, such as 10m; the master's default without it")
}

func setTimeout(body map[string]any, d time.Duration) error {
	if d == 0 {
		return nil
	}
	if d < time.Second || d%time.Second != 0 {
		return usagef("--timeout must be whole seconds, such as 90s or 10m")
	}
	body["timeout_seconds"] = int64(d / time.Second)
	return nil
}

// The timeouts that the master takes for a deployment: from 60 to 3600
// seconds.
const (
	minDeployTimeout = time.Minute
	maxDeployTimeout = time.Hour
)

// setDeployTimeout is setTimeout for a deployment's timeout, which it checks
// against the master's range before anything is sent (#244).
func setDeployTimeout(body map[string]any, d time.Duration) error {
	if d != 0 && (d < minDeployTimeout || d > maxDeployTimeout) {
		return usagef("--timeout must be from 60s to 1h")
	}
	return setTimeout(body, d)
}

func runCommand() *command {
	var (
		f                        followFlags
		timeout                  time.Duration
		servers, vars            stringList
		varsFile                 string
		check, platform, builtin bool
	)
	return &command{
		name: "run", args: "<playbook>", nargs: 1, summary: "Run a playbook on the project's servers", ops: []string{"start-playbook-run"},
		doc: `The playbook is the project's, or the platform's with --platform, or a
built-in one, by its key, with --builtin. Extra vars are plain text, never
templates: one with {{, {% or {# is refused. -e sends text, and
--extra-vars-file numbers, booleans, lists and mappings too. A secret doesn't
belong in an extra var: keep it in a variable, which the playbook references
as {{ mylab_vars.NAME }}. A
built-in's extra vars are its parameters, of their types, which
labctl builtin-playbook get lists: keep them in a file, for
--extra-vars-file, where a secret parameter names a secret variable.`,
		flags: func(fs *flag.FlagSet) {
			fs.BoolVar(&platform, "platform", false, "run the platform's playbook with this name")
			fs.BoolVar(&builtin, "builtin", false, "run the built-in playbook with this key")
			fs.BoolVar(&check, "check", false, "a dry run, with --check --diff, which still runs code on the master")
			fs.Var(&servers, "server", "limit the run to this `server`, by its name or ID (may be given more than once)")
			fs.Var(&vars, "e", "set an extra var, as `name=text` (may be given more than once)")
			fs.StringVar(&varsFile, "extra-vars-file", "", "read the extra vars from this `file`, a JSON or YAML mapping, or from stdin for -")
			timeoutFlag(fs, &timeout)
			f.define(fs)
		},
		run: func(ctx context.Context, a *app, in call) error {
			if err := f.check(); err != nil {
				return err
			}
			body := map[string]any{}
			if err := setTimeout(body, timeout); err != nil {
				return err
			}
			if platform && builtin {
				return usagef("give --platform or --builtin, not both")
			}
			extra, err := a.extraVars(varsFile, vars)
			if err != nil {
				return err
			}
			if len(extra) > 0 {
				body["extra_vars"] = extra
			}
			if check {
				body["mode"] = "check"
			}
			switch {
			case builtin:
				body["builtin"] = in.args[0]
			case platform:
				id, err := a.resolve(ctx, "platform-playbook", in.args[0])
				if err != nil {
					return err
				}
				body["platform_playbook_id"] = id
			default:
				id, err := a.resolve(ctx, "playbook", in.args[0])
				if _, missing := errors.AsType[*notFoundError](err); missing {
					return fmt.Errorf("%w: for the platform's, add --platform, and for a built-in one --builtin", err)
				}
				if err != nil {
					return err
				}
				body["playbook_id"] = id
			}
			if len(servers) > 0 {
				ids := make([]string, len(servers))
				for i, s := range servers {
					if ids[i], err = a.resolve(ctx, "server", s); err != nil {
						return err
					}
				}
				body["server_ids"] = ids
			}
			fl, done := a.newFollower(runKind, f)
			defer done()
			res, err := a.do(ctx, "start-playbook-run", nil, nil, body, "labctl playbook-run list")
			if err != nil {
				return err
			}
			return fl.started(ctx, res.Body, f.follow)
		},
	}
}

func deployCommand() *command {
	var (
		f        followFlags
		timeout  time.Duration
		expected int64
		adopt    bool
	)
	return &command{
		name: "deploy", args: "<stack|resource>", nargs: 1,
		summary: "Deploy a stack's, or in a Kubernetes project a resource's, latest revision to the cluster",
		ops:     []string{"deploy-stack", "deploy-resource"},
		flags: func(fs *flag.FlagSet) {
			fs.Int64Var(&expected, "expected-revision", 0, "refuse to deploy unless this `number` is the latest revision's")
			fs.BoolVar(&adopt, "adopt", false, "a resource's: take over its cluster-scoped objects that the cluster has without myLab's labels")
			timeoutFlag(fs, &timeout)
			f.define(fs)
		},
		run: func(ctx context.Context, a *app, in call) error {
			if err := f.check(); err != nil {
				return err
			}
			kind, _, _, err := a.revisionTarget(ctx, "", "")
			if err != nil {
				return err
			}
			id, err := a.resolve(ctx, kind, in.args[0])
			if err != nil {
				return err
			}
			if kind == "resource" {
				return a.deployResource(ctx, id, expected, timeout, adopt, f)
			}
			if adopt {
				return usagef("--adopt is a resource's: a stack has no cluster-scoped objects")
			}
			return a.deploy(ctx, id, expected, timeout, f)
		},
	}
}

// deploy deploys the latest revision of the stack with the ID, which must be
// expected unless that's 0.
func (a *app) deploy(ctx context.Context, stackID string, expected int64, timeout time.Duration, f followFlags) error {
	fl, done := a.newFollower(deploymentKind, f)
	defer done()
	return a.startDeploy(ctx, fl, stackID, expected, timeout, f)
}

// startDeploy is deploy, with the follower that handles the interrupts.
func (a *app) startDeploy(ctx context.Context, fl *follower, stackID string, expected int64, timeout time.Duration,
	f followFlags) error {
	body := map[string]any{"trigger": "cli"}
	if expected != 0 {
		body["expected_revision"] = expected
	}
	if err := setDeployTimeout(body, timeout); err != nil {
		return err
	}
	res, err := a.do(ctx, "deploy-stack", map[string]string{"stack_id": stackID}, nil, body, "labctl deployment list <stack>")
	if err != nil {
		return err
	}
	fl.stack = stackID
	return fl.started(ctx, res.Body, f.follow)
}

func undeployCommand() *command {
	var (
		f       followFlags
		timeout time.Duration
		confirm string
		forget  bool
	)
	return &command{
		name: "undeploy", args: "<stack>", nargs: 1, summary: "Remove a stack from the cluster", ops: []string{"undeploy-stack"},
		doc: "It removes the stack's services, networks, configs and secrets. Volumes and the stack's definition stay.",
		flags: func(fs *flag.FlagSet) {
			fs.StringVar(&confirm, "confirm", "", "the stack's `name`, which confirms the removal (required)")
			fs.BoolVar(&forget, "forget", false, "only record the removal, for a cluster that's gone for good: nothing is removed")
			timeoutFlag(fs, &timeout)
			f.define(fs)
		},
		run: func(ctx context.Context, a *app, in call) error {
			if err := f.check(); err != nil {
				return err
			}
			if confirm == "" {
				return usagef("--confirm is required: give the stack's name")
			}
			body := map[string]any{"trigger": "cli", "confirm": confirm}
			if forget {
				body["forget"] = true
			}
			if err := setDeployTimeout(body, timeout); err != nil {
				return err
			}
			id, err := a.resolve(ctx, "stack", in.args[0])
			if err != nil {
				return err
			}
			fl, done := a.newFollower(deploymentKind, f)
			defer done()
			res, err := a.do(ctx, "undeploy-stack", map[string]string{"stack_id": id}, nil, body, "labctl deployment list <stack>")
			if err != nil {
				return err
			}
			return fl.started(ctx, res.Body, f.follow)
		},
	}
}

func restoreCommand() *command {
	var (
		f           followFlags
		timeout     time.Duration
		deploy      bool
		description string
	)
	return &command{
		name: "restore", args: "<stack|resource> <number>", nargs: 2,
		summary: "Save an older revision of a stack, or of a resource in a Kubernetes project, as a new one",
		ops:     []string{"restore-stack-revision", "restore-resource-revision"},
		flags: func(fs *flag.FlagSet) {
			fs.StringVar(&description, "description", "", "the new revision's description")
			fs.BoolVar(&deploy, "deploy", false, "deploy the new revision too: both are saved, or neither")
			timeoutFlag(fs, &timeout)
			f.define(fs)
		},
		run: func(ctx context.Context, a *app, in call) error {
			if err := f.check(); err != nil {
				return err
			}
			if !deploy && (f.follow || timeout != 0) {
				return usagef("--follow and --timeout need --deploy")
			}
			// Before anything is sent.
			body := map[string]any{}
			if err := setDeployTimeout(body, timeout); err != nil {
				return err
			}
			if k8s, err := a.kubernetes(ctx); err != nil {
				return err
			} else if k8s {
				return a.restoreResource(ctx, in.args[0], in.args[1], description, deploy, body, f)
			}
			if description != "" {
				body["description"] = description
			}
			if deploy {
				body["deploy"], body["trigger"] = true, "cli"
			}
			id, err := a.resolve(ctx, "stack", in.args[0])
			if err != nil {
				return err
			}
			fl, done := a.newFollower(deploymentKind, f)
			defer done()
			res, err := a.do(ctx, "restore-stack-revision", map[string]string{"stack_id": id, "number": in.args[1]}, nil, body,
				"labctl revision list <stack>")
			if err != nil {
				return err
			}
			var r struct {
				Revision struct {
					Number int64 `json:"number"`
				} `json:"revision"`
				Deployment raw `json:"deployment"`
			}
			if err := res.Decode(&r); err != nil {
				return err
			}
			if f.follow {
				a.notef("Revision %d saved.", r.Revision.Number)
				fl.stack = id
				return fl.started(ctx, r.Deployment, true)
			}
			return a.printResource(res.Body, cols("Revision revision.number, Restored_from revision.restored_from, Deployment deployment.id, Status deployment.status"), nil)
		},
	}
}

// queuedRefreshPoll is how often a refresh that waits for another deployment
// is looked for.
const queuedRefreshPoll = 2 * time.Second

func refreshCommand() *command {
	return serviceDeploymentCommand("refresh", "Update a service to the image that its tag names now",
		"The service is named as the cluster names it, such as hello_web.")
}

// restartCommand is labctl service restart (DEP-12).
func restartCommand() *command {
	return serviceDeploymentCommand("restart", "Start a service's tasks again",
		`The service is named as the cluster names it, such as hello_web. Swarm
replaces its tasks as its update_config says, as docker service update
--force does, and nothing else of it changes. A restart is a deployment of
the stack, which --follow follows. A service with 0 replicas, or a job, has
nothing to restart.`)
}

// serviceDeploymentCommand is a service's command whose operation,
// <action>-service, is a deployment of its stack: refresh (DEP-07), or
// restart (DEP-12).
func serviceDeploymentCommand(action, summary, doc string) *command {
	var f followFlags
	op := action + "-service"
	return &command{
		name: action, args: "<service>", nargs: 1, summary: summary, ops: []string{op},
		doc:   doc,
		flags: f.define,
		run: func(ctx context.Context, a *app, in call) error {
			if err := f.check(); err != nil {
				return err
			}
			fl, done := a.newFollower(deploymentKind, f)
			defer done()
			res, err := a.do(ctx, op, map[string]string{"service_name": in.args[0]}, nil, map[string]string{"trigger": "cli"},
				"labctl deployment list <stack>")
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
				a.notef("The %s waits for the stack's active deployment.", action)
				since, err := http.ParseTime(res.Header.Get("Date"))
				if err != nil {
					since = a.Now().Add(-time.Minute)
				}
				if r.DeploymentID, err = a.queuedRefresh(ctx, fl, action, in.args[0], since); err != nil {
					return err
				}
			}
			a.notef("The deployment %s started.", r.DeploymentID)
			return fl.follow(ctx, r.DeploymentID)
		},
	}
}

// queuedRefresh waits until the refresh, or the restart, as action says,
// of the service that waits for its stack's active deployment starts, and
// returns its deployment's ID: it's the service's deployment of the action
// that was created at since, by the master's clock, or later. An interrupt
// ends the wait: there's nothing to cancel yet.
func (a *app) queuedRefresh(ctx context.Context, fl *follower, action, service string, since time.Time) (string, error) {
	items, err := a.listAll(ctx, api.ByID("list-cluster-services"), nil, nil)
	if err != nil {
		return "", err
	}
	stack := ""
	for _, it := range items {
		if lookup(it, "name") == service {
			stack, _ = lookup(it, "stack").(string)
		}
	}
	id, err := a.resolve(ctx, "stack", stack)
	if err != nil {
		return "", err
	}
	for {
		res, err := a.do(ctx, "list-stack-deployments", map[string]string{"stack_id": id},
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
			if err == nil && !t.Before(since) && lookup(it, "service_name") == service {
				dID, _ := lookup(it, "id").(string)
				return dID, nil
			}
		}
		fl.mu.Lock()
		interrupted := fl.interrupted > 0
		fl.mu.Unlock()
		if interrupted {
			a.notef("Stopped waiting: the %s still starts by itself. See it with: labctl deployment list %s", action, stack)
			return "", exitCode(exitInterrupted)
		}
		if err := a.Sleep(ctx, queuedRefreshPoll); err != nil {
			return "", err
		}
	}
}
