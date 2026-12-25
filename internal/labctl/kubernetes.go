package labctl

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"net/url"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/analitika-tech/mylab/internal/labctl/api"
)

// The columns of resources (K8S-05).
var (
	resourceCols    = cols("NAME name, REVISION latest_revision.number, NAMESPACE namespace, GIT managed_by_git, DESCRIPTION description, UPDATED updated_at, ID id")
	resourceInfo    = cols("Name name, ID id, Description description, Namespace namespace, Revision latest_revision.number, Updated updated_at, " + gitInfo)
	resourceGitInfo = cols("Name name, ID id, Namespace namespace, Revision latest_revision.number, Updated updated_at, " + gitInfo)
	resourceSummary = cols("Name name, ID id, Description description, Namespace namespace, Revision latest_revision.number, Updated updated_at")
	objectCols      = cols("KIND kind, NAMESPACE namespace, NAME name, GROUP group, VERSION version, MISSING missing")
)

// resourceCommands are a Kubernetes project's resources (K8S-05): files of
// Kubernetes objects, with revisions.
func resourceCommands() *command {
	resource := []arg{{"resource", "resource_id", "resource"}}
	return group("resource", "The Kubernetes project's resources: files of Kubernetes objects, with revisions",
		resourceApplyCommand(),
		resourceValidateCommand(),
		resourceDiffCommand(),
		resourceDeployCommand(),
		resourceUndeployCommand(),
		spec{name: "list", op: "list-resources", cols: resourceCols}.command(),
		spec{name: "get", op: "get-resource", args: resource, cols: withNotes(resourceInfo), print: printResourceDetail}.command(),
		spec{name: "update", op: "update-resource", args: resource, cols: resourceSummary, check: "labctl resource get"}.command(),
		spec{name: "delete", op: "delete-resource", args: resource, done: "Resource deleted.",
			doc: "It deletes the resource from mylab, with its revisions: never anything in the cluster."}.command(),
		spec{name: "detach", op: "detach-resource", args: resource, cols: resourceGitInfo, check: "labctl resource get"}.command(),
		spec{name: "attach", op: "attach-resource", args: resource, cols: resourceGitInfo, check: "labctl resource get"}.command(),
	)
}

// printResourceDetail prints a resource, with the notes that reference it
// when its get answered them, then its objects.
func printResourceDetail(a *app, v any) error {
	cs := resourceInfo
	if m, ok := v.(map[string]any); ok && m["notes"] != nil {
		cs = withNotes(cs)
	}
	if err := a.details(cs, v); err != nil {
		return err
	}
	objs, _ := lookup(v, "objects").([]any)
	if len(objs) == 0 {
		return nil
	}
	if _, err := fmt.Fprintln(a.Stdout); err != nil {
		return err
	}
	return a.table(objectCols, objs)
}

// resourceName is the form of a resource's name.
var resourceName = regexp.MustCompile(`^[a-z][a-z0-9-]{0,62}$`)

// resourceNameOf returns the name of the resource of a file without
// --resource: the file's, without its extension, in lower case.
func resourceNameOf(file string) (string, error) {
	if file == "-" {
		return "", usagef("--resource is required for a file from stdin")
	}
	base := filepath.Base(file)
	n := strings.ToLower(strings.TrimSuffix(base, filepath.Ext(base)))
	if !resourceName.MatchString(n) {
		return "", usagef("--resource is required: the file's name, %q, can't name a resource, which takes 1 to 63 lower-case "+
			"letters, digits and hyphens, starting with a letter", n)
	}
	return n, nil
}

// resourceApplyCommand saves a file as a resource's new revision, and
// deploys it with --deploy, or previews it with --dry-run (K8S-06).
func resourceApplyCommand() *command {
	var (
		f                                           followFlags
		timeout                                     time.Duration
		file, name, namespace, description, message string
		deploy, dryRun, adopt                       bool
	)
	return &command{
		name: "apply", nargs: 0, summary: "Save a file of Kubernetes objects as a resource's new revision, and deploy it with --deploy",
		ops: []string{"create-resource", "create-resource-revision", "get-resource", "deploy-resource"},
		doc: `It creates the resource when the project has none of its name, and otherwise
saves the file as its next revision, based on its latest. A file that's the
same as the latest revision saves nothing, and --deploy deploys that
revision. Without --resource, the resource is called after the file, without
its extension: whoami.yaml is whoami.

With --deploy, the revision and its deployment are saved together, or
neither is: a deploy that the master refuses, such as while another
deployment of the resource runs, saves no revision.

--dry-run validates the file and previews a deploy of it, as labctl resource
diff does, and saves nothing: it exits with 0 when a deploy would change
nothing, 1 when the file isn't valid, or the cluster would refuse an object,
and 2 when a deploy would change something. A resource that the project
doesn't have yet can't be previewed: the file is validated, and it exits
with 2.`,
		flags: func(fs *flag.FlagSet) {
			fs.StringVar(&file, "file", "", "the YAML `file` of Kubernetes objects, or - for stdin (required)")
			fs.StringVar(&file, "f", "", "the same as --file")
			fs.StringVar(&name, "resource", "", "the resource's `name`; the file's name, without its extension, without it")
			fs.StringVar(&namespace, "namespace", "", "the default `namespace` of a resource that it creates, for the objects that name none")
			fs.StringVar(&description, "description", "", "the description of a resource that it creates")
			fs.StringVar(&message, "message", "", "what the revision changes")
			fs.BoolVar(&deploy, "deploy", false, "deploy the revision too")
			fs.BoolVar(&adopt, "adopt", false, "with --deploy, take over the file's cluster-scoped objects that the cluster has without mylab's labels")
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
			if !deploy && (f.follow || timeout != 0 || adopt) {
				return usagef("--follow, --timeout and --adopt need --deploy")
			}
			if dryRun && (deploy || description != "" || message != "") {
				return usagef("--dry-run saves nothing: it takes no --deploy, --description or --message")
			}
			// The deploy's fields, which the save takes; --timeout is checked
			// before anything is sent.
			dep := map[string]any{"deploy": true, "trigger": "cli"}
			if err := setDeployTimeout(dep, timeout); err != nil {
				return err
			}
			if adopt {
				dep["adopt"] = true
			}
			if !deploy {
				dep = nil
			}
			if name == "" {
				var err error
				if name, err = resourceNameOf(file); err != nil {
					return err
				}
			}
			b, err := a.readFile(file)
			if err != nil {
				return err
			}
			if dryRun {
				return a.dryRunResource(ctx, name, namespace, file, string(b))
			}
			fl, done := a.newFollower(deploymentKind, f)
			defer done()
			body, deployment, err := a.applyResource(ctx, name, string(b), namespace, description, message, dep)
			if err != nil {
				if a.fileProblem(sourceName(file), err) {
					return exitCode(exitError)
				}
				return err
			}
			switch {
			case deployment != nil:
				return fl.started(ctx, deployment, f.follow)
			case deploy:
				// Nothing was saved: the latest revision, which has the
				// file, is deployed.
				var r struct {
					ID             string `json:"id"`
					LatestRevision struct {
						Number int64 `json:"number"`
					} `json:"latest_revision"`
				}
				if err := json.Unmarshal(body, &r); err != nil {
					return err
				}
				return a.startResourceDeploy(ctx, fl, r.ID, r.LatestRevision.Number, timeout, adopt, f)
			}
			return a.printResource(body, resourceInfo, printResourceDetail)
		},
	}
}

// deployResource deploys the latest revision of the resource with the ID,
// which must be expected unless that's 0 (K8S-06), and, with adopt, takes
// over its cluster-scoped objects that the cluster has without mylab's
// labels (K8S-14).
func (a *app) deployResource(ctx context.Context, resourceID string, expected int64, timeout time.Duration, adopt bool,
	f followFlags) error {
	fl, done := a.newFollower(deploymentKind, f)
	defer done()
	return a.startResourceDeploy(ctx, fl, resourceID, expected, timeout, adopt, f)
}

// startResourceDeploy is deployResource, with the follower that handles the
// interrupts.
func (a *app) startResourceDeploy(ctx context.Context, fl *follower, resourceID string, expected int64, timeout time.Duration,
	adopt bool, f followFlags) error {
	body := map[string]any{"trigger": "cli"}
	if expected != 0 {
		body["expected_revision"] = expected
	}
	if adopt {
		body["adopt"] = true
	}
	if err := setDeployTimeout(body, timeout); err != nil {
		return err
	}
	res, err := a.do(ctx, "deploy-resource", map[string]string{"resource_id": resourceID}, nil, body,
		"labctl deployment list <resource>")
	if err != nil {
		return err
	}
	return fl.started(ctx, res.Body, f.follow)
}

// resourcePreview is what labctl reads of a resource's deploy's preview.
type resourcePreview struct {
	Objects []struct {
		Group     string `json:"group"`
		Kind      string `json:"kind"`
		Namespace string `json:"namespace"`
		Name      string `json:"name"`
		Action    string `json:"action"`
		Changes   []struct {
			Path   string `json:"path"`
			Before string `json:"before"`
			After  string `json:"after"`
		} `json:"changes"`
		Keys     []string `json:"keys"`
		Error    *string  `json:"error"`
		Warnings []string `json:"warnings"`
	} `json:"objects"`
	Pruned   []objectRef `json:"pruned"`
	Kept     []objectRef `json:"kept"`
	Warnings []struct {
		Code     string `json:"code"`
		Location string `json:"location"`
		Message  string `json:"message"`
	} `json:"warnings"`
}

type objectRef struct {
	Group     string `json:"group"`
	Kind      string `json:"kind"`
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
}

// String names the object as the worker's output does: Kind namespace/name,
// or Kind name for a cluster-scoped one (K8S-14).
func (o objectRef) String() string { return objectName(o.Kind, o.Namespace, o.Name) }

// objectName names an object: Kind namespace/name, or Kind name without a
// namespace.
func objectName(kind, namespace, name string) string {
	if namespace == "" {
		return kind + " " + name
	}
	return kind + " " + namespace + "/" + name
}

// changes reports whether a deploy would change something: an object that
// isn't unchanged, or one that it would prune. Kept PVCs stay as they are.
func (p resourcePreview) changes() bool {
	for _, o := range p.Objects {
		if o.Action != "unchanged" {
			return true
		}
	}
	return len(p.Pruned) > 0
}

// fails reports whether the cluster would refuse an object.
func (p resourcePreview) fails() bool {
	for _, o := range p.Objects {
		if o.Action == "failed" {
			return true
		}
	}
	return false
}

// print prints the preview: a line per object, with what a deploy would do
// to it, then each changed field, before (-) and after (+), a Secret's
// keys, the objects that it would prune and keep, and the warnings.
func (p resourcePreview) print(w io.Writer) error {
	var b strings.Builder
	for _, o := range p.Objects {
		fmt.Fprintf(&b, "%s: %s", plain(objectName(o.Kind, o.Namespace, o.Name)), o.Action)
		if o.Error != nil {
			fmt.Fprintf(&b, ": %s", plain(*o.Error))
		}
		if len(o.Keys) > 0 {
			fmt.Fprintf(&b, ", the values of %s", plain(strings.Join(o.Keys, ", ")))
		}
		b.WriteString("\n")
		for _, w := range o.Warnings {
			fmt.Fprintf(&b, "  warning: %s\n", plain(w))
		}
		for _, c := range o.Changes {
			fmt.Fprintf(&b, "  %s\n", plain(c.Path))
			if c.Before != "" {
				fmt.Fprintf(&b, "    - %s\n", plain(c.Before))
			}
			if c.After != "" {
				fmt.Fprintf(&b, "    + %s\n", plain(c.After))
			}
		}
	}
	for _, o := range p.Pruned {
		fmt.Fprintf(&b, "%s: pruned: the file no longer has it\n", plain(o.String()))
	}
	for _, o := range p.Kept {
		if o.Group == "apiextensions.k8s.io" && o.Kind == "CustomResourceDefinition" {
			fmt.Fprintf(&b, "%s: kept, with every object of its kind: only an admin's labctl resource undeploy --delete-crds "+
				"deletes it\n", plain(o.String()))
			continue
		}
		fmt.Fprintf(&b, "%s: kept, with its data: only labctl resource undeploy --delete-volumes removes it\n", plain(o.String()))
	}
	for _, warn := range p.Warnings {
		fmt.Fprintf(&b, "warning: %s: %s\n", plain(warn.Location), plain(warn.Message))
	}
	if !p.changes() {
		b.WriteString("A deploy would change nothing.\n")
	}
	_, err := io.WriteString(w, mask(b.String()))
	return err
}

// previewResource asks the master what a deploy of the resource with the
// ID would do, of its latest revision, of the revision with the number
// when it isn't 0, or of content when it's set, prints it, and returns
// exitChanges when something would change, and exitFailed when the
// cluster would refuse an object.
func (a *app) previewResource(ctx context.Context, id string, number int64, content *string, file string) error {
	body := map[string]any{}
	if content != nil {
		body["content"] = *content
	}
	if number != 0 {
		body["revision"] = number
	}
	res, err := a.do(ctx, "preview-resource-deploy", map[string]string{"resource_id": id}, nil, body, "")
	if err != nil {
		if file != "" && a.fileProblem(sourceName(file), err) {
			return exitCode(exitFailed)
		}
		return err
	}
	var p resourcePreview
	if err := res.Decode(&p); err != nil {
		return err
	}
	done, err := a.printJSON(res.Body)
	if err != nil {
		return err
	}
	if !done {
		if err := p.print(a.Stdout); err != nil {
			return err
		}
	}
	switch {
	case p.fails():
		return exitCode(exitFailed)
	case p.changes():
		return exitCode(exitChanges)
	}
	return nil
}

// resourceDiffCommand previews a resource's deploy (K8S-06).
func resourceDiffCommand() *command {
	var (
		file     string
		revision int64
	)
	return &command{
		name: "diff", args: "<resource>", nargs: 1, summary: "Preview what a deploy of a resource would do, and change nothing",
		ops: []string{"preview-resource-deploy"},
		doc: `It previews a deploy of the resource's latest revision, of --revision, or of
--file, which it doesn't save: a server-side dry run of each object, one line
each, with what the deploy would do to it, created, changed, unchanged or
failed, then each changed field, before (-) and after (+), as JSON; a changed
Secret names its keys whose values change, never a value, and an object what
the API server warned of, such as Pod Security's refusal of its pods; then the
objects that the deploy would prune, and the PVCs that it would keep. It exits with
0 when a deploy would change nothing, 1 when the cluster would refuse an
object, and 2 when it would change something.`,
		flags: func(fs *flag.FlagSet) {
			fs.StringVar(&file, "file", "", "a `file` to preview instead of the latest revision, or - for stdin")
			fs.StringVar(&file, "f", "", "the same as --file")
			fs.Int64Var(&revision, "revision", 0, "the `number` of the revision to preview, instead of the latest")
		},
		run: func(ctx context.Context, a *app, in call) error {
			if file != "" && revision != 0 {
				return usagef("--file and --revision are one or the other")
			}
			id, err := a.resolve(ctx, "resource", in.args[0])
			if err != nil {
				return err
			}
			var content *string
			if file != "" {
				b, err := a.readFile(file)
				if err != nil {
					return err
				}
				content = new(string(b))
			}
			return a.previewResource(ctx, id, revision, content, file)
		},
	}
}

// dryRunResource validates and previews the file as the resource's next
// revision, and saves nothing (K8S-06). A resource that the project doesn't
// have yet can't be previewed: the file is validated, and the note says
// how to preview it.
func (a *app) dryRunResource(ctx context.Context, name, namespace, file, content string) error {
	id, err := a.resolve(ctx, "resource", name)
	if _, missing := errors.AsType[*notFoundError](err); missing {
		body := map[string]any{"content": content}
		if namespace != "" {
			body["namespace"] = namespace
		}
		res, err := a.do(ctx, "validate-resource", nil, nil, body, "")
		if err != nil {
			return err
		}
		var r report
		if err := res.Decode(&r); err != nil {
			return err
		}
		a.problems(sourceName(file), "warning: ", r.Warnings)
		a.problems(sourceName(file), "", r.Errors)
		if !r.Valid {
			return exitCode(exitFailed)
		}
		a.notef("The project has no resource %s, so the master can't preview a deploy of it: labctl resource apply "+
			"saves it without deploying it, and labctl resource diff %s then previews the deploy. Nothing was saved.",
			name, name)
		return exitCode(exitChanges)
	}
	if err != nil {
		return err
	}
	err = a.previewResource(ctx, id, 0, &content, file)
	var ec exitCode
	if err == nil || errors.As(err, &ec) {
		a.notef("Nothing was saved.")
	}
	return err
}

// resourceDeployCommand deploys a resource's latest revision (K8S-06), as
// labctl deploy does, and takes over its cluster-scoped objects that the
// cluster has without mylab's labels with --adopt (K8S-14).
func resourceDeployCommand() *command {
	var (
		f        followFlags
		timeout  time.Duration
		expected int64
		adopt    bool
	)
	return &command{
		name: "deploy", args: "<resource>", nargs: 1, summary: "Deploy a resource's latest revision to the cluster",
		ops: []string{"deploy-resource"},
		doc: `It's labctl deploy, for a resource. A cluster-scoped object of the file,
of a kind that the project allows, which the cluster has already without
mylab's labels, as a connected cluster may, is refused with
object_not_managed: --adopt takes it over. Another project's never is
(owned_by_another_project).`,
		flags: func(fs *flag.FlagSet) {
			fs.Int64Var(&expected, "expected-revision", 0, "refuse to deploy unless this `number` is the latest revision's")
			fs.BoolVar(&adopt, "adopt", false, "take over the file's cluster-scoped objects that the cluster has without mylab's labels")
			timeoutFlag(fs, &timeout)
			f.define(fs)
		},
		run: func(ctx context.Context, a *app, in call) error {
			if err := f.check(); err != nil {
				return err
			}
			id, err := a.resolve(ctx, "resource", in.args[0])
			if err != nil {
				return err
			}
			return a.deployResource(ctx, id, expected, timeout, adopt, f)
		},
	}
}

// resourceUndeployCommand removes a resource's objects from the cluster
// (K8S-06).
func resourceUndeployCommand() *command {
	var (
		f                                 followFlags
		timeout                           time.Duration
		confirm                           string
		forget, deleteVolumes, deleteCRDs bool
	)
	return &command{
		name: "undeploy", args: "<resource>", nargs: 1, summary: "Remove a resource's objects from the cluster",
		ops: []string{"undeploy-resource"},
		doc: `It deletes the resource's objects, by their label mylab.resource_id, and
waits until they're gone. Its PVCs stay, with their data, unless
--delete-volumes, and its CustomResourceDefinitions, with every object of
their kinds, unless --delete-crds, which only an admin may give (K8S-14).
The resource's definition and revisions stay: labctl resource delete
deletes them, once it's undeployed.`,
		flags: func(fs *flag.FlagSet) {
			fs.StringVar(&confirm, "confirm", "", "the resource's `name`, which confirms the removal (required)")
			fs.BoolVar(&deleteVolumes, "delete-volumes", false, "delete the resource's PVCs too, with their data")
			fs.BoolVar(&deleteCRDs, "delete-crds", false, "delete the resource's CustomResourceDefinitions too, missing ones included, with every object of their kinds; an admin's")
			fs.BoolVar(&forget, "forget", false, "only record the removal, for a cluster that's gone for good: nothing is removed")
			timeoutFlag(fs, &timeout)
			f.define(fs)
		},
		run: func(ctx context.Context, a *app, in call) error {
			if err := f.check(); err != nil {
				return err
			}
			if confirm == "" {
				return usagef("--confirm is required: give the resource's name")
			}
			body := map[string]any{"trigger": "cli", "confirm": confirm}
			if forget {
				body["forget"] = true
			}
			if deleteVolumes {
				body["delete_volumes"] = true
			}
			if deleteCRDs {
				body["delete_crds"] = true
			}
			if err := setDeployTimeout(body, timeout); err != nil {
				return err
			}
			id, err := a.resolve(ctx, "resource", in.args[0])
			if err != nil {
				return err
			}
			fl, done := a.newFollower(deploymentKind, f)
			defer done()
			res, err := a.do(ctx, "undeploy-resource", map[string]string{"resource_id": id}, nil, body,
				"labctl deployment list <resource>")
			if err != nil {
				return err
			}
			return fl.started(ctx, res.Body, f.follow)
		},
	}
}

// applyResource saves the content as a new revision of the project's
// resource with the name, or as a new resource, unless it's the latest
// revision's already, and deploys it too, in the same request, with dep's
// fields, when dep isn't nil: the master saves both, or neither (#244). It
// returns the resource as the API shows it, or nil once it deployed a new
// revision, and the deployment, when it deployed one.
func (a *app) applyResource(ctx context.Context, name, content, namespace, description, message string,
	dep map[string]any) ([]byte, raw, error) {
	deployment := func(body []byte) (raw, error) {
		if dep == nil {
			return nil, nil
		}
		var r struct {
			Deployment raw `json:"deployment"`
		}
		err := json.Unmarshal(body, &r)
		return r.Deployment, err
	}
	id, err := a.resolve(ctx, "resource", name)
	if _, missing := errors.AsType[*notFoundError](err); missing {
		in := map[string]any{"name": name, "content": content}
		for k, v := range map[string]string{"namespace": namespace, "description": description, "revision_description": message} {
			if v != "" {
				in[k] = v
			}
		}
		maps.Copy(in, dep)
		res, err := a.do(ctx, "create-resource", nil, nil, in, "labctl resource get "+name)
		if err != nil {
			return nil, nil, err
		}
		a.notef("Resource %s created, with revision 1.", name)
		d, err := deployment(res.Body)
		return res.Body, d, err
	}
	if err != nil {
		return nil, nil, err
	}
	if namespace != "" {
		a.notef("--namespace sets the default namespace of a resource that apply creates: change %s's with labctl resource update.", name)
	}
	res, err := a.do(ctx, "get-resource", map[string]string{"resource_id": id}, nil, nil, "")
	if err != nil {
		return nil, nil, err
	}
	var r struct {
		Content        string `json:"content"`
		LatestRevision struct {
			Number int64 `json:"number"`
		} `json:"latest_revision"`
	}
	if err := res.Decode(&r); err != nil {
		return nil, nil, err
	}
	if r.Content == content {
		a.notef("Resource %s is unchanged, at revision %d.", name, r.LatestRevision.Number)
		return res.Body, nil, nil
	}
	// Based on the latest, so that a revision that someone saved meanwhile
	// is never covered unseen.
	in := map[string]any{"content": content, "base_revision": r.LatestRevision.Number}
	maps.Copy(in, dep)
	if message != "" {
		in["description"] = message
	}
	rev, err := a.do(ctx, "create-resource-revision", map[string]string{"resource_id": id}, nil, in, "labctl revision list "+name)
	if err != nil {
		return nil, nil, err
	}
	var saved struct {
		Number int64 `json:"number"`
	}
	if err := rev.Decode(&saved); err != nil {
		return nil, nil, err
	}
	a.notef("Revision %d of the resource %s saved.", saved.Number, name)
	if dep != nil {
		d, err := deployment(rev.Body)
		return nil, d, err
	}
	res, err = a.do(ctx, "get-resource", map[string]string{"resource_id": id}, nil, nil, "")
	if err != nil {
		return nil, nil, err
	}
	return res.Body, nil, nil
}

// resourceValidateCommand validates a file of Kubernetes objects.
func resourceValidateCommand() *command {
	var file, name, namespace string
	return &command{
		name: "validate", nargs: 0, summary: "Validate a file of Kubernetes objects, without saving it",
		ops: []string{"validate-resource"},
		doc: `Its problems print at their places in the file, each with its code:
whoami.yaml:12:9: documents[0].spec…: namespace_unknown: … It exits with 0
when the file is valid, and 1 when it isn't.`,
		flags: func(fs *flag.FlagSet) {
			fs.StringVar(&file, "file", "", "the `file` to validate, or - for stdin (required)")
			fs.StringVar(&file, "f", "", "the same as --file")
			fs.StringVar(&name, "resource", "", "the resource's `name`, whose own objects aren't another's; the file's name without it")
			fs.StringVar(&namespace, "namespace", "", "the default `namespace`, for the objects that name none")
		},
		run: func(ctx context.Context, a *app, _ call) error {
			if file == "" {
				return usagef("--file is required")
			}
			if name == "" && file != "-" {
				name, _ = resourceNameOf(file)
			}
			b, err := a.readFile(file)
			if err != nil {
				return err
			}
			body := map[string]any{"content": string(b)}
			if name != "" {
				body["name"] = name
			}
			if namespace != "" {
				body["namespace"] = namespace
			}
			res, err := a.do(ctx, "validate-resource", nil, nil, body, "")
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

// kubernetes reports whether the command's project is a Kubernetes
// project, whose revisions are its resources', not its stacks'.
func (a *app) kubernetes(ctx context.Context) (bool, error) {
	id, err := a.projectID(ctx)
	if err != nil {
		return false, err
	}
	res, err := a.do(ctx, "get-project", map[string]string{"project_id": id}, nil, nil, "")
	if err != nil {
		return false, err
	}
	var p struct {
		ClusterType string `json:"cluster_type"`
	}
	if err := res.Decode(&p); err != nil {
		return false, err
	}
	return p.ClusterType == "kubernetes", nil
}

// revisionTarget returns, for the command's project, the kind of what has
// the revisions, a stack or a resource, its path parameter, and the
// operation of the stack's or the resource's.
func (a *app) revisionTarget(ctx context.Context, stackOp, resourceOp string) (kind, param, op string, err error) {
	k8s, err := a.kubernetes(ctx)
	if err != nil {
		return "", "", "", err
	}
	if k8s {
		return "resource", "resource_id", resourceOp, nil
	}
	return "stack", "stack_id", stackOp, nil
}

// revisionCommands are the revisions of a stack, in a Swarm project, or of a
// resource, in a Kubernetes project (K8S-05): the CLI reads the project's
// cluster type.
func revisionCommands() *command {
	return group("revision", "The revisions of a stack, or of a resource in a Kubernetes project: apply saves one",
		revisionListCommand(),
		revisionGetCommand(),
		restoreCommand(),
	)
}

func revisionListCommand() *command {
	var (
		limit  int
		cursor string
	)
	return &command{
		name: "list", args: "<stack|resource>", nargs: 1, summary: "List a stack's or a resource's revisions, newest first",
		ops: []string{"list-stack-revisions", "list-resource-revisions"}, shows: revisionCols,
		flags: func(fs *flag.FlagSet) {
			fs.IntVar(&limit, "limit", 0, "print one page, of up to this `number` of items, from 1 to 200; a table has every page without it")
			fs.StringVar(&cursor, "cursor", "", "start after the page whose next_cursor this `cursor` was")
		},
		run: func(ctx context.Context, a *app, in call) error {
			kind, param, op, err := a.revisionTarget(ctx, "list-stack-revisions", "list-resource-revisions")
			if err != nil {
				return err
			}
			id, err := a.resolve(ctx, kind, in.args[0])
			if err != nil {
				return err
			}
			return spec{cols: revisionCols}.list(ctx, a, api.ByID(op), map[string]string{param: id}, url.Values{}, in, limit, cursor)
		},
	}
}

func revisionGetCommand() *command {
	return &command{
		name: "get", args: "<stack|resource> <number>", nargs: 2, summary: "Get a stack's or a resource's revision, with its content",
		ops: []string{"get-stack-revision", "get-resource-revision"}, shows: revisionInfo,
		run: func(ctx context.Context, a *app, in call) error {
			kind, param, op, err := a.revisionTarget(ctx, "get-stack-revision", "get-resource-revision")
			if err != nil {
				return err
			}
			id, err := a.resolve(ctx, kind, in.args[0])
			if err != nil {
				return err
			}
			if n, err := strconv.ParseInt(in.args[1], 10, 64); err != nil || n < 1 {
				return usagef("<number> is a revision's number, from 1")
			}
			res, err := a.do(ctx, op, map[string]string{param: id, "number": in.args[1]}, nil, nil, "")
			if err != nil {
				return err
			}
			return a.printResource(res.Body, revisionInfo, nil)
		},
	}
}

// restoreResource saves an older revision of a resource as a new one, and,
// with deploy, deploys it too, in the same request: the master saves both,
// or neither (#253). body has the deploy's timeout, which the caller
// checked before anything was sent.
func (a *app) restoreResource(ctx context.Context, name, number, description string, deploy bool, body map[string]any,
	f followFlags) error {
	id, err := a.resolve(ctx, "resource", name)
	if err != nil {
		return err
	}
	if description != "" {
		body["description"] = description
	}
	if deploy {
		body["deploy"], body["trigger"] = true, "cli"
	}
	fl, done := a.newFollower(deploymentKind, f)
	defer done()
	res, err := a.do(ctx, "restore-resource-revision", map[string]string{"resource_id": id, "number": number}, nil, body,
		"labctl revision list "+name)
	if err != nil {
		return err
	}
	if !deploy {
		return a.printResource(res.Body, revisionInfo, nil)
	}
	var r struct {
		Number     int64 `json:"number"`
		Deployment raw   `json:"deployment"`
	}
	if err := res.Decode(&r); err != nil {
		return err
	}
	a.notef("Revision %d saved.", r.Number)
	return fl.started(ctx, r.Deployment, f.follow)
}

// deploymentListCommand lists a stack's or, in a Kubernetes project, a
// resource's deployments (K8S-06): the CLI reads the project's cluster
// type.
func deploymentListCommand() *command {
	var (
		limit          int
		cursor         string
		status, action string
	)
	return &command{
		name: "list", args: "<stack|resource>", nargs: 1, summary: "List a stack's or a resource's deployments, newest first",
		ops: []string{"list-stack-deployments", "list-resource-deployments"}, shows: deploymentCols,
		flags: func(fs *flag.FlagSet) {
			fs.StringVar(&status, "status", "", "only the deployments with this `status`: queued, running, succeeded, failed or cancelled")
			fs.StringVar(&action, "action", "", "only the deployments with this `action`: deploy, remove or refresh")
			fs.IntVar(&limit, "limit", 0, "print one page, of up to this `number` of items, from 1 to 200; a table has every page without it")
			fs.StringVar(&cursor, "cursor", "", "start after the page whose next_cursor this `cursor` was")
		},
		run: func(ctx context.Context, a *app, in call) error {
			kind, param, op, err := a.revisionTarget(ctx, "list-stack-deployments", "list-resource-deployments")
			if err != nil {
				return err
			}
			id, err := a.resolve(ctx, kind, in.args[0])
			if err != nil {
				return err
			}
			q := url.Values{}
			if status != "" {
				q.Set("status", status)
			}
			if action != "" {
				q.Set("action", action)
			}
			return spec{cols: deploymentCols}.list(ctx, a, api.ByID(op), map[string]string{param: id}, q, in, limit, cursor)
		},
	}
}
