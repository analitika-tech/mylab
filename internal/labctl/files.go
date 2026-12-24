package labctl

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"maps"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"go.yaml.in/yaml/v4"

	"github.com/analitika-tech/myLab/internal/labctl/api"
	"github.com/analitika-tech/myLab/internal/labctl/client"
)

// extraVars returns the extra vars of a run: those of the file, a JSON or
// YAML mapping, and the name=text pairs.
func (a *app) extraVars(file string, pairs []string) (map[string]any, error) {
	out := map[string]any{}
	if file != "" {
		b, err := a.readFile(file)
		if err != nil {
			return nil, err
		}
		if err := yaml.Unmarshal(b, &out); err != nil {
			return nil, fmt.Errorf("%s isn't a JSON or YAML mapping: %w", sourceName(file), err)
		}
		if _, err := json.Marshal(out); err != nil {
			return nil, fmt.Errorf("%s has what JSON can't hold: use text for every key", sourceName(file))
		}
	}
	for _, p := range pairs {
		k, v, ok := strings.Cut(p, "=")
		if !ok || k == "" {
			return nil, usagef("-e takes name=text")
		}
		out[k] = v
	}
	return out, nil
}

// report is what a validation found.
type report struct {
	Valid    bool                 `json:"valid"`
	Errors   []client.ProblemItem `json:"errors"`
	Warnings []client.ProblemItem `json:"warnings"`
}

// problems prints the problems of a file, each at its place in it, as
// compilers do: compose.yaml:4:7: services.web.image: is missing.
func (a *app) problems(file, level string, items []client.ProblemItem) {
	for _, p := range items {
		at := file
		if p.Line > 0 {
			at += fmt.Sprintf(":%d", p.Line)
			if p.Column > 0 {
				at += fmt.Sprintf(":%d", p.Column)
			}
		}
		msg := p.Message
		if p.Location != "" {
			msg = p.Location + ": " + msg
		}
		a.notef("%s: %s%s", at, level, msg)
	}
}

// fileProblem prints the problem err of a file's validation, whose errors are
// at places in the file, and reports whether it was one.
func (a *app) fileProblem(file string, err error) bool {
	p, ok := errors.AsType[*client.Problem](err)
	if !ok || p.Code != "stack_invalid" && p.Code != "playbook_invalid" && p.Code != "resource_invalid" || len(p.Errors) == 0 {
		return false
	}
	a.problems(file, "", p.Errors)
	bare := *p
	bare.Errors = nil
	_ = a.report(&bare)
	return true
}

// validateCommand validates a file, with the operation.
func validateCommand(id, summary string) *command {
	var file, stackName string
	op := api.ByID(id)
	_, hasName := op.BodyField("stack_name")
	return &command{
		name: "validate", nargs: 0, summary: summary, ops: []string{id},
		doc: "It exits with 0 when the file is valid, and 1 when it isn't.",
		flags: func(fs *flag.FlagSet) {
			fs.StringVar(&file, "file", "", "the `file` to validate, or - for stdin (required)")
			fs.StringVar(&file, "f", "", "the same as --file")
			if hasName {
				fs.StringVar(&stackName, "stack", "", "the stack's `name`, which checks the lengths of the names that Swarm makes from it")
			}
		},
		run: func(ctx context.Context, a *app, _ call) error {
			if file == "" {
				return usagef("--file is required")
			}
			b, err := a.readFile(file)
			if err != nil {
				return err
			}
			body := map[string]any{"content": string(b)}
			if stackName != "" {
				body["stack_name"] = stackName
			}
			res, err := a.do(ctx, id, nil, nil, body, "")
			if err != nil {
				return err
			}
			var r report
			if err := res.Decode(&r); err != nil {
				return err
			}
			done, err := a.printJSON(res.Body)
			if err != nil {
				return err
			}
			if !done {
				a.problems(sourceName(file), "warning: ", r.Warnings)
				a.problems(sourceName(file), "", r.Errors)
			}
			if !r.Valid {
				return exitCode(exitFailed)
			}
			if !done {
				_, err = fmt.Fprintf(a.Stdout, "%s is valid.\n", plain(sourceName(file)))
			}
			return err
		},
	}
}

func stackApplyCommand() *command {
	var (
		f                             followFlags
		timeout                       time.Duration
		file, stack, description, rev string
		deploy, dryRun                bool
	)
	return &command{
		name: "apply", nargs: 0, summary: "Save a Compose file as a stack's new revision, and deploy it with --deploy",
		ops: []string{"create-stack", "create-stack-revision"},
		doc: `It creates the stack when the project has none of its name. A file that's
the same as the latest revision saves nothing, and --deploy deploys that
revision. Without --stack, the stack is called after the directory that the
file is in, as with Docker Compose.

With --deploy, the revision and its deployment are saved together, or
neither is: a deploy that the master refuses, such as while another
deployment of the stack runs, saves no revision.

--dry-run validates the file and previews a deploy of it, as labctl stack
diff does, and saves nothing: it exits with 0 when a deploy would change
nothing, 1 when the file isn't valid, and 2 when a deploy would change
something. A stack that the project doesn't have yet can't be previewed:
the file is validated, and it exits with 2.`,
		flags: func(fs *flag.FlagSet) {
			fs.StringVar(&file, "file", "", "the Compose `file`, or - for stdin (required)")
			fs.StringVar(&file, "f", "", "the same as --file")
			fs.StringVar(&stack, "stack", "", "the stack's `name`; the name of the file's directory without it")
			fs.StringVar(&description, "description", "", "the description of a stack that it creates")
			fs.StringVar(&rev, "message", "", "what the revision changes")
			fs.BoolVar(&deploy, "deploy", false, "deploy the revision too")
			fs.BoolVar(&dryRun, "dry-run", false, "validate and preview the file, and save nothing")
			timeoutFlag(fs, &timeout)
			f.define(fs)
		},
		run: func(ctx context.Context, a *app, _ call) error {
			if err := f.check(); err != nil {
				return err
			}
			if file == "" {
				return usagef("--file is required")
			}
			if !deploy && (f.follow || timeout != 0) {
				return usagef("--follow and --timeout need --deploy")
			}
			if dryRun && (deploy || description != "" || rev != "") {
				return usagef("--dry-run saves nothing: it takes no --deploy, --description or --message")
			}
			// The deploy's fields, which the save takes; --timeout is checked
			// before anything is sent.
			dep := map[string]any{"deploy": true, "trigger": "cli"}
			if err := setDeployTimeout(dep, timeout); err != nil {
				return err
			}
			if !deploy {
				dep = nil
			}
			if stack == "" {
				var err error
				if stack, err = stackNameOf(file); err != nil {
					return err
				}
			}
			b, err := a.readFile(file)
			if err != nil {
				return err
			}
			if dryRun {
				return a.dryRun(ctx, stack, file, string(b))
			}
			fl, done := a.newFollower(deploymentKind, f)
			defer done()
			id, number, body, err := a.applyStack(ctx, stack, string(b), description, rev, dep)
			if err != nil {
				if a.fileProblem(sourceName(file), err) {
					return exitCode(exitError)
				}
				return err
			}
			switch {
			case deploy && body == nil:
				// Nothing was saved: the latest revision, which has the
				// file, is deployed.
				return a.startDeploy(ctx, fl, id, number, timeout, f)
			case deploy:
				var r struct {
					Deployment raw `json:"deployment"`
				}
				if err := json.Unmarshal(body, &r); err != nil {
					return err
				}
				fl.stack = id
				return fl.started(ctx, r.Deployment, f.follow)
			}
			if body == nil {
				// Nothing was saved: the stack as it is.
				res, err := a.do(ctx, "get-stack", map[string]string{"stack_id": id}, nil, nil, "")
				if err != nil {
					return err
				}
				body = res.Body
			}
			_, err = a.printJSON(body)
			return err
		},
	}
}

// stackName is the form of a stack's name.
var stackName = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,22}[a-z0-9])?$`)

// stackNameOf returns the name of the stack of a Compose file without --stack:
// that of the directory that it's in, in lower case.
func stackNameOf(file string) (string, error) {
	if file == "-" {
		return "", usagef("--stack is required for a file from stdin")
	}
	path, err := filepath.Abs(file)
	if err != nil {
		return "", err
	}
	n := strings.ToLower(filepath.Base(filepath.Dir(path)))
	if !stackName.MatchString(n) {
		return "", usagef("--stack is required: the file's directory, %q, can't name a stack, which takes 1 to 24 lower-case letters, digits and hyphens", n)
	}
	return n, nil
}

// stackAnswer is what apply reads of a stack.
type stackAnswer struct {
	ID             string `json:"id"`
	Content        string `json:"content"`
	LatestRevision struct {
		Number int64 `json:"number"`
	} `json:"latest_revision"`
}

// applyStack saves the content as a new revision of the project's stack with
// the name, or as a new stack, unless it's the latest revision's already, and
// deploys it too, in the same request, with dep's fields, when dep isn't nil:
// the master saves both, or neither (#244). It returns the stack's ID, the
// number of the revision that has the content, and the API's answer, or nil
// when nothing was saved.
func (a *app) applyStack(ctx context.Context, stack, content, description, message string, dep map[string]any) (id string,
	number int64, body []byte, _ error) {
	id, err := a.resolve(ctx, "stack", stack)
	if _, missing := errors.AsType[*notFoundError](err); missing {
		in := map[string]any{"name": stack, "content": content, "source": "cli"}
		maps.Copy(in, dep)
		if description != "" {
			in["description"] = description
		}
		if message != "" {
			in["revision_description"] = message
		}
		res, err := a.do(ctx, "create-stack", nil, nil, in, "labctl stack get "+stack)
		if err != nil {
			return "", 0, nil, err
		}
		var st stackAnswer
		if err := res.Decode(&st); err != nil {
			return "", 0, nil, err
		}
		a.notef("Stack %s created, with revision %d.", stack, st.LatestRevision.Number)
		return st.ID, st.LatestRevision.Number, res.Body, nil
	}
	if err != nil {
		return "", 0, nil, err
	}
	res, err := a.do(ctx, "get-stack", map[string]string{"stack_id": id}, nil, nil, "")
	if err != nil {
		return "", 0, nil, err
	}
	var st stackAnswer
	if err := res.Decode(&st); err != nil {
		return "", 0, nil, err
	}
	latest := st.LatestRevision.Number
	if st.Content == content {
		a.notef("Stack %s is unchanged, at revision %d.", stack, latest)
		return id, latest, nil, nil
	}
	// Based on the latest, so that a revision that someone saved meanwhile
	// is never covered unseen.
	in := map[string]any{"content": content, "base_revision": latest, "source": "cli"}
	maps.Copy(in, dep)
	if message != "" {
		in["description"] = message
	}
	res, err = a.do(ctx, "create-stack-revision", map[string]string{"stack_id": id}, nil, in, "labctl revision list "+stack)
	if err != nil {
		return "", 0, nil, err
	}
	var r struct {
		Number int64 `json:"number"`
	}
	if err := res.Decode(&r); err != nil {
		return "", 0, nil, err
	}
	a.notef("Revision %d of the stack %s saved.", r.Number, stack)
	return id, r.Number, res.Body, nil
}

func inviteCreateCommand() *command {
	var grants stringList
	return &command{
		name: "create", args: "<email>", nargs: 1, summary: "Invite someone by email", ops: []string{"create-invite"},
		flags: func(fs *flag.FlagSet) {
			fs.Var(&grants, "grant", "a platform `role` that the invite gives, or project=role for a role in a project (required, may be given more than once)")
		},
		run: func(ctx context.Context, a *app, in call) error {
			if len(grants) == 0 {
				return usagef("--grant is required: an invite gives at least one role")
			}
			var out []map[string]string
			for _, g := range grants {
				project, role, inProject := strings.Cut(g, "=")
				grant := map[string]string{}
				if !inProject {
					role = g
				} else {
					id, err := a.resolve(ctx, "project", project)
					if err != nil {
						return err
					}
					grant["project_id"] = id
				}
				id, err := a.resolve(ctx, "role", role)
				if err != nil {
					return err
				}
				grant["role_id"] = id
				out = append(out, grant)
			}
			res, err := a.do(ctx, "create-invite", nil, nil, map[string]any{"email": in.args[0], "grants": out}, "labctl invite list")
			if err != nil {
				return err
			}
			return a.printResource(res.Body, inviteInfo, nil)
		},
	}
}

// auditCommand lists the audit log: the project's, or the platform's with
// list --platform or list-all.
func auditCommand() *command {
	return group("audit", "The audit log",
		spec{name: "list", op: "list-project-audit-events", platform: "list-audit-events", doc: "With --platform, it lists the platform's log, as list-all does: every project's events, deleted projects' too, such as project.deleted, and the platform's own.", cols: auditCols}.command(),
		spec{name: "list-all", op: "list-audit-events", summary: "List the audit events of every project, and of none", cols: auditCols}.command(),
	)
}

// printOnce prints the field of an answer that the API shows this once, alone
// on stdout, so that it can be piped, and says so on stderr.
func printOnce(field, what string) func(*app, any) error {
	return func(a *app, v any) error {
		s, _ := lookup(v, field).(string)
		if s == "" {
			return fmt.Errorf("the master's answer has no %s", what)
		}
		a.notef("This is the only time that the %s is shown:", what)
		_, err := fmt.Fprintln(a.Stdout, s)
		return err
	}
}

// webhookCreateCommand creates or rotates a service's webhook: the API has
// one operation for both, so the command checks first which it would be.
func webhookCreateCommand(verb, summary string) *command {
	var namespace string
	return &command{
		name: verb, args: "<service|kind/name>", nargs: 1, summary: summary,
		ops: []string{"create-service-webhook", "create-workload-webhook"},
		doc: `It prints the URL alone to stdout. Keep it secret: anyone who has it can
refresh the service, or the Kubernetes workload, named as deployment/whoami,
with --namespace.`,
		flags: func(fs *flag.FlagSet) { namespaceFlag(fs, &namespace) },
		run: func(ctx context.Context, a *app, in call) error {
			getOp, params, what, err := webhookTarget(in.args[0], namespace, "get")
			if err != nil {
				return err
			}
			createOp := strings.Replace(getOp, "get-", "create-", 1)
			again := in.args[0]
			if namespace != "" {
				again += " --namespace " + namespace
			}
			res, err := a.do(ctx, getOp, params, nil, nil, "")
			if err != nil {
				return err
			}
			exists, err := hasWebhook(res.Body)
			switch {
			case err != nil:
				return err
			case exists && verb == "create":
				return fmt.Errorf("%s has a webhook: labctl webhook rotate %s replaces it, and the old URL stops working", what, again)
			case !exists && verb == "rotate":
				return fmt.Errorf("%s has no webhook: labctl webhook create %s creates one", what, again)
			}
			res, err = a.do(ctx, createOp, params, nil, nil, "labctl webhook get "+again+". Its URL is lost either way: rotate it if it exists")
			if err != nil {
				return err
			}
			return a.printResource(res.Body, nil, printOnce("url", "webhook's URL"))
		},
	}
}

// printOwn prints a list that isn't the API's, such as the contexts.
func (a *app) printOwn(items []any, cs []column) error {
	if a.opts.output == "table" {
		return a.table(cs, items)
	}
	if items == nil {
		items = []any{}
	}
	b, err := json.Marshal(map[string]any{"items": items})
	if err != nil {
		return err
	}
	_, err = a.printJSON(b)
	return err
}

// eventsCommand prints the live events of the projects.
func eventsCommand() *command {
	var projects, kinds stringList
	return &command{
		name: "events", nargs: 0, summary: "Print what happens in your projects, as it happens, until Ctrl-C", ops: []string{"stream-events"},
		doc: "Each line is an event's name and its JSON data. With --output json, each line is a JSON object.",
		flags: func(fs *flag.FlagSet) {
			fs.Var(&projects, "of-project", "only this `project`'s events, by its name or ID (may be given more than once)")
			fs.Var(&kinds, "type", "only the events whose names start with this `prefix`, such as deployment. (may be given more than once)")
		},
		run: func(ctx context.Context, a *app, _ call) error {
			q := url.Values{}
			for _, p := range projects {
				id, err := a.resolve(ctx, "project", p)
				if err != nil {
					return err
				}
				q.Add("project_id", id)
			}
			for _, k := range kinds {
				q.Add("type", k)
			}
			c, err := a.api()
			if err != nil {
				return err
			}
			return c.Stream(ctx, client.Request{Op: api.ByID("stream-events"), Query: q}, func(e client.Event) error {
				if e.Name == client.Resumed {
					return nil
				}
				if a.opts.output == "table" {
					_, err := fmt.Fprintf(a.Stdout, "%s %s\n", plain(e.Name), plain(string(e.Data)))
					return err
				}
				b, err := json.Marshal(map[string]any{"event": e.Name, "data": raw(e.Data)})
				if err != nil {
					return err
				}
				_, err = a.printJSON(b)
				return err
			})
		},
	}
}

// hasWebhook reports whether the answer of get-service-webhook has a webhook.
func hasWebhook(body []byte) (bool, error) {
	v, err := decode(body)
	return lookup(v, "token") != nil, err
}

// printWorker prints a worker, and warns on stderr when its Kubernetes
// cluster's version is outside those that the worker supports (K8S-03),
// which it still serves.
func printWorker(a *app, v any) error {
	if err := a.details(withNotes(workerInfo), v); err != nil {
		return err
	}
	version, _ := lookup(v, "facts.kubernetes.server_version").(string)
	if supported, _ := lookup(v, "facts.kubernetes.version_supported").(bool); version != "" && !supported {
		_, err := fmt.Fprintf(a.Stderr, "Warning: the cluster's Kubernetes %s is outside the versions that the worker "+
			"supports. The worker still serves it, but some of what it reads may be missing: upgrade myLab, or the "+
			"cluster, to a supported version.\n", version)
		return err
	}
	return nil
}

// printWebhook prints a service's webhook, without its URL, which the API
// showed once.
func printWebhook(a *app, v any) error {
	t := lookup(v, "token")
	if t == nil {
		_, err := fmt.Fprintln(a.Stdout, "It has no webhook.")
		return err
	}
	if err := a.details(webhookInfo, t); err != nil {
		return err
	}
	// The notes that reference the webhook (NOTE-03), beside its token.
	return a.details(cols("Notes notes"), v)
}
