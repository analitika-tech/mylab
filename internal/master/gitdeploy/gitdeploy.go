// Package gitdeploy is stacks and Kubernetes resources from git, with
// auto-deploy (GIT-03, decided with the user on 2026-12-15): the handler of
// the projects' git bindings that writes a Swarm project's stacks, or a
// Kubernetes project's resources, from its binding's folder, as revisions
// of the source git, and, with the binding's auto-deploy, deploys each
// revision that it writes, with the trigger gitops.
//
// In a project's binding's folder, docs/ and playbooks/ are never stacks
// nor namespaces, hidden folders and files are ignored, and so are the
// files directly in the folder and anything deeper than this:
//
//   - Swarm: each <stack>/compose.yaml is the stack named after its folder.
//     A folder without a compose.yaml, and the stack's folder's other
//     files, are ignored: a stack is one file. A folder whose name isn't a
//     stack's is a problem of the binding.
//   - Kubernetes: each <namespace>/<name>.yaml or .yml is the resource
//     named after the file, whose default namespace is its folder, which
//     must be one of the project's namespaces (K8S-04): myLab never
//     creates one from git. No Kustomize. Two files that give one name,
//     such as apps/web.yaml and tools/web.yaml, are both refused.
//
// Each sync reads the binding's whole folder (gitops.Changes.Files), since
// its problems replace the last sync's, and writes each file in a
// transaction of its own, on behalf of the binding's user, as the API
// would let them: a new object needs their stacks.create or
// resources.create, and a new revision, or an adoption, their stacks.update
// or resources.update. A file is validated as the API validates a revision
// (DEP-02, K8S-05). An object of the file's name is adopted: git manages it
// from then on, and it gets a revision only when the file differs from its
// latest one. Then a new revision comes when the file changes in git, as
// git's hash of it, which the object keeps, says: a restore of an older
// revision, which a user may still do in an emergency, so stays until the
// file changes, and pauses the object's auto-deploy until then. An object
// whose file is gone is marked missing from git: nothing is deleted or
// undeployed. myLab deploys revisions: it never puts back what changed in
// the cluster.
//
// The auto-deploy deploys each revision that a sync writes, unless the
// object's is paused, through deployments.Service.DeployFromGit, which
// waits for an active deployment, as a refresh does, and needs the
// binding's user's deployments.create: without it, the revisions are saved
// and not deployed, and the binding's problems name the permission. A push
// that changes only docs or playbooks writes no revision, so it deploys
// nothing.
package gitdeploy

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/analitika-tech/mylab/internal/master/apperr"
	"github.com/analitika-tech/mylab/internal/master/deployments"
	"github.com/analitika-tech/mylab/internal/master/gitops"
	"github.com/analitika-tech/mylab/internal/master/pats"
	"github.com/analitika-tech/mylab/internal/master/projects"
	"github.com/analitika-tech/mylab/internal/master/rbac"
	"github.com/analitika-tech/mylab/internal/master/resources"
	"github.com/analitika-tech/mylab/internal/master/stacks"
	"github.com/analitika-tech/mylab/internal/master/store"
	"github.com/analitika-tech/mylab/internal/master/store/queries"
)

// StackFile is the name of a stack's file in its folder.
const StackFile = "compose.yaml"

// maxErrors is how many errors of a file's validation its binding shows.
const maxErrors = 20

// reserved are the folders of a project's binding's folder that are never
// stacks nor namespaces: its docs (DOC-03) and its playbooks (GIT-02).
var reserved = map[string]bool{"docs": true, "playbooks": true}

// Deployer starts a binding's deploys: deployments.Service's.
type Deployer interface {
	DeployFromGit(ctx context.Context, projectID string, g deployments.GitDeploy) (deployments.RefreshResult, error)
}

// Deps are what the service uses.
type Deps struct {
	DB          *store.DB
	Git         *gitops.Service
	Projects    *projects.Service
	Stacks      *stacks.Service
	Resources   *resources.Service
	Deployments Deployer
	Log         *slog.Logger
}

// Service writes the projects' stacks and resources from their bindings'
// folders. It's safe for concurrent use.
type Service struct {
	Deps
	now func() time.Time
}

// New returns the service.
func New(d Deps) *Service {
	return &Service{Deps: d, now: time.Now}
}

// Follow has the projects' stacks and resources follow their bindings: it
// adds the handler of the project bindings, and what lists a binding's
// objects whose auto-deploy is paused, and lets the stacks and the
// resources attach to git again. The master calls it once, at startup,
// after the docs' and the playbooks' handlers.
func (s *Service) Follow() {
	s.Stacks.FollowGit(s.Git)
	s.Resources.FollowGit(s.Git)
	s.Git.AddHandler(gitops.KindProject, s)
	s.Git.AddPausedLister(s.paused)
}

// paused lists the binding's stacks and resources whose auto-deploy a
// restore paused.
func (s *Service) paused(ctx context.Context, b gitops.Binding) ([]gitops.PausedObject, error) {
	st, err := s.Stacks.PausedFromGit(ctx, b.ProjectID, b.ID)
	if err != nil {
		return nil, err
	}
	rs, err := s.Resources.PausedFromGit(ctx, b.ProjectID, b.ID)
	if err != nil {
		return nil, err
	}
	return slices.Concat(st, rs), nil
}

// hidden reports whether a folder's or a file's name is a hidden one's.
func hidden(name string) bool { return strings.HasPrefix(name, ".") }

// folderOf returns the folder of a path of the binding's folder base, and
// the rest of the path below it, or false for a path that isn't below a
// folder of base's that may hold stacks or resources.
func folderOf(base, path string) (folder, rest string, ok bool) {
	below, ok := strings.CutPrefix(path, base)
	if !ok {
		return "", "", false
	}
	folder, rest, ok = strings.Cut(below, "/")
	if !ok || folder == "" || reserved[folder] || hidden(folder) {
		return "", "", false
	}
	return folder, rest, true
}

// StackNamer names the stacks of a Swarm project's binding's folder base:
// each <stack>/compose.yaml is the stack named after its folder.
func StackNamer(base string) gitops.Namer {
	return func(path string) (string, string, bool) {
		folder, rest, ok := folderOf(base, path)
		if !ok || rest != StackFile {
			return "", "", false
		}
		if !stacks.ValidName(folder) {
			return folder, fmt.Sprintf("would be the stack %q, which isn't a stack's name: 1 to 24 lower-case letters, "+
				"digits and hyphens, starting and ending with a letter or a digit", folder), true
		}
		return folder, "", true
	}
}

// ResourceNamer names the resources of a Kubernetes project's binding's
// folder base: each <namespace>/<name>.yaml or .yml is the resource named
// after the file.
func ResourceNamer(base string) gitops.Namer {
	return func(path string) (string, string, bool) {
		_, file, ok := folderOf(base, path)
		if !ok || file == "" || strings.Contains(file, "/") || hidden(file) {
			return "", "", false
		}
		for _, ext := range []string{".yaml", ".yml"} {
			if name, ok := strings.CutSuffix(file, ext); ok {
				if !resources.ValidName(name) {
					return name, fmt.Sprintf("would be the resource %q, which isn't a resource's name: 1 to 63 lower-case "+
						"letters, digits and hyphens, starting with a letter", name), true
				}
				return name, "", true
			}
		}
		return "", "", false
	}
}

// Apply writes the stacks or the resources of b's folder, as far as its
// user may, by the project's cluster type, and deploys the revisions that
// it writes, with b's auto-deploy. A project of a type without a cluster
// deploys nothing (P44): its folder's files are left alone, as those of the
// other type's are in a Swarm's or a Kubernetes project's.
func (s *Service) Apply(ctx context.Context, b gitops.Binding, c gitops.SyncedCommit, ch gitops.Changes) ([]gitops.Problem, error) {
	if b.ProjectID == "" {
		return nil, nil
	}
	ct, err := s.Projects.ClusterType(ctx, b.ProjectID)
	if err != nil {
		return nil, err
	}
	if !ct.HasCluster() {
		return nil, nil
	}
	sy := &pass{s: s, b: b, c: c, kind: stacks.TargetType, create: rbac.StacksCreate, update: rbac.StacksUpdate}
	namer := StackNamer(b.Path)
	if ct == projects.Kubernetes {
		sy.kind, sy.create, sy.update = resources.TargetType, rbac.ResourcesCreate, rbac.ResourcesUpdate
		namer = ResourceNamer(b.Path)
		names, err := s.Resources.Namespaces(ctx, b.ProjectID)
		if err != nil {
			return nil, err
		}
		sy.namespaces = map[string]bool{}
		for _, n := range names {
			sy.namespaces[n] = true
		}
	}
	if err := sy.permissions(ctx); err != nil {
		return nil, err
	}
	found, names, problems := gitops.NameFiles(sy.kind, ch.Files, ch.Skipped, namer)
	sy.problems = problems
	for _, f := range found {
		if err := sy.file(ctx, f); err != nil {
			return nil, fmt.Errorf("gitdeploy: the binding %s's file %s: %w", b.ID, f.Path, err)
		}
	}
	if err := sy.missing(ctx, names); err != nil {
		return nil, fmt.Errorf("gitdeploy: the binding %s's missing files: %w", b.ID, err)
	}
	slices.SortStableFunc(sy.problems, func(x, y gitops.Problem) int { return strings.Compare(x.Path, y.Path) })
	return sy.problems, nil
}

// pass is a sync of a binding's stacks or resources.
type pass struct {
	s *Service
	b gitops.Binding
	c gitops.SyncedCommit
	// kind is stacks.TargetType or resources.TargetType, and create and
	// update the permissions that a new object and a new revision need.
	kind           string
	create, update rbac.Permission
	// namespaces are a Kubernetes project's.
	namespaces map[string]bool
	// mayCreate, mayUpdate and mayDeploy are "" when the binding's user
	// may, else why not.
	mayCreate, mayUpdate, mayDeploy string
	problems                        []gitops.Problem
}

// permissions finds what the binding's user may do.
func (sy *pass) permissions(ctx context.Context) error {
	checks := []struct {
		perm rbac.Permission
		why  *string
	}{{sy.create, &sy.mayCreate}, {sy.update, &sy.mayUpdate}}
	if sy.b.AutoDeploy {
		checks = append(checks, struct {
			perm rbac.Permission
			why  *string
		}{rbac.DeploymentsCreate, &sy.mayDeploy})
	}
	for _, c := range checks {
		why, err := sy.s.Git.Lacks(ctx, sy.b, c.perm)
		if err != nil {
			return err
		}
		*c.why = why
	}
	return nil
}

func (sy *pass) problem(path, message string) {
	sy.problems = append(sy.problems, gitops.Problem{Path: path, Message: message})
}

// what names the object, for people: "the stack web".
func (sy *pass) what(name string) string { return "the " + sy.kind + " " + name }

// plan is what a sync writes to an object of a file that exists.
type plan struct {
	// skip says that the object is the file already.
	skip bool
	// detached says that a user detached the object: the binding skips it.
	detached bool
	// revision says to write the file as a new revision; adopted that the
	// object comes under the binding; paused that its auto-deploy stays
	// paused; fields what else changes, for the audit log.
	revision, adopted, paused bool
	fields                    []string
}

// needsUpdate reports whether the plan needs the update permission: a
// revision, or an adoption, as through the API.
func (p plan) needsUpdate() bool { return p.revision || p.adopted }

// decide plans the write of the file at path, whose content's SHA-256 is
// hash, to an object, which the binding's folder holds at git, with git's
// hash of its file as the last sync read it, known, and its latest
// revision's, latest. changed says that something else changes, such as a
// resource's default namespace.
func (sy *pass) decide(git *gitops.Source, known, latest, path, hash string, changed bool) plan {
	mine := git != nil && git.BindingID == sy.b.ID
	if mine && git.Detached {
		return plan{detached: true}
	}
	// A file changed in git, or that git never wrote to the object, is
	// written as a revision when it differs from the latest one. A restore,
	// which differs from the file, so stays until the file changes.
	fileChanged := !mine || known == "" || known != hash
	p := plan{adopted: !mine, revision: fileChanged && hash != latest}
	pausedBefore := mine && git.AutoDeployPaused()
	p.paused = pausedBefore && !fileChanged
	if p.adopted || git.Path != path || git.Missing {
		p.fields = append(p.fields, "git")
	}
	if pausedBefore && !p.paused {
		p.fields = append(p.fields, "auto_deploy_paused")
	}
	p.skip = !fileChanged && !changed && len(p.fields) == 0
	return p
}

// check validates the file's text, and returns whether it may be written,
// with its hash.
func (sy *pass) check(f gitops.NamedFile, maxBytes int) (string, bool) {
	switch {
	case !utf8.ValidString(f.Content):
		sy.problem(f.Path, "isn't UTF-8 text, which "+sy.what(f.Name)+"'s file is")
		return "", false
	case len(f.Content) > maxBytes:
		sy.problem(f.Path, fmt.Sprintf("is longer than %d bytes, %s's most", maxBytes, sy.kind))
		return "", false
	}
	sum := sha256.Sum256([]byte(f.Content))
	return hex.EncodeToString(sum[:]), true
}

// invalid adds the errors of a file's validation to the problems: the
// first maxErrors, as labctl's validate prints them, and how many more
// there are.
func (sy *pass) invalid(path string, errs []validationError) {
	for i, e := range errs {
		if i == maxErrors {
			sy.problem(path, fmt.Sprintf("has %d more errors, which a validation of the file lists", len(errs)-i))
			return
		}
		at := e.location
		if e.line > 0 {
			at = fmt.Sprintf("%d:%d: %s", e.line, e.column, e.location)
		}
		if at == "" {
			sy.problem(path, e.message)
			continue
		}
		sy.problem(path, at+": "+e.message)
	}
}

// validationError is an error of a file's validation.
type validationError struct {
	location, message string
	line, column      int
}

// file writes one file of the folder to its stack or resource.
func (sy *pass) file(ctx context.Context, f gitops.NamedFile) error {
	if sy.kind == resources.TargetType {
		return sy.resourceFile(ctx, f)
	}
	return sy.stackFile(ctx, f)
}

// write is a file's write's outcome.
type write struct {
	// id is the object's, revision the number of the revision that it
	// wrote, 0 for none, and paused whether its auto-deploy stays paused.
	id       string
	revision int64
	paused   bool
	// refused says why the file isn't written, or is "".
	refused string
}

// stackFile writes a file to its stack.
func (sy *pass) stackFile(ctx context.Context, f gitops.NamedFile) error {
	hash, ok := sy.check(f, stacks.MaxContentBytes)
	if !ok {
		return nil
	}
	r, err := sy.s.Stacks.CheckFile(ctx, sy.b.ProjectID, f.Name, f.Content)
	if err != nil {
		return err
	}
	if !r.Valid {
		errs := make([]validationError, len(r.Errors))
		for i, e := range r.Errors {
			errs[i] = validationError{location: e.Location, message: e.Message, line: e.Line, column: e.Column}
		}
		sy.invalid(f.Path, errs)
		return nil
	}
	w := gitops.Write{Binding: sy.b, Commit: sy.c, File: f, Hash: hash, Now: sy.s.now()}
	var out write
	err = sy.s.DB.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		out = write{}
		st, exists, err := sy.s.Stacks.GitStackByName(ctx, q, sy.b.ProjectID, f.Name)
		if err != nil {
			return err
		}
		if !exists {
			if sy.mayCreate != "" {
				out.refused = sy.mayCreate + ": " + sy.what(f.Name) + " isn't created"
				return nil
			}
			created, rev, err := sy.s.Stacks.CreateFromGit(ctx, q, sy.b.ProjectID, w)
			out.id, out.revision = created.ID, rev.Number
			return err
		}
		out.id = st.ID
		p := sy.decide(st.Git, st.Hash, st.Latest.ContentHash, f.Path, hash, false)
		switch {
		case p.detached:
			out.refused = sy.what(f.Name) + " is detached from git: the binding skips its file until it's attached again"
			return nil
		case p.skip:
			out.paused = st.Git.AutoDeployPaused()
			return nil
		case p.needsUpdate() && sy.mayUpdate != "":
			out.refused = sy.mayUpdate + ": " + sy.what(f.Name) + " isn't updated"
			return nil
		}
		rev, err := sy.s.Stacks.ApplyFromGit(ctx, q, sy.b.ProjectID, st, stacks.GitApply{
			Write: w, Revision: p.revision, Paused: p.paused, Fields: p.fields, Adopted: p.adopted,
		})
		if rev != nil {
			out.revision = rev.Number
		}
		out.paused = p.paused
		return err
	})
	return sy.written(ctx, f, out, err)
}

// resourceFile writes a file to its resource.
func (sy *pass) resourceFile(ctx context.Context, f gitops.NamedFile) error {
	namespace, _, _ := folderOf(sy.b.Path, f.Path)
	if !sy.namespaces[namespace] {
		sy.problem(f.Path, "namespace_unknown: the folder "+namespace+" isn't one of the project's namespaces: "+
			"myLab never creates a namespace from git, so create it first")
		return nil
	}
	hash, ok := sy.check(f, resources.MaxContentBytes)
	if !ok {
		return nil
	}
	// The file is validated against the other resources' objects, as they
	// are now, so after the files that this sync wrote before it.
	self, exists, err := sy.s.Resources.GitResourceByName(ctx, sy.s.DB.Read(), sy.b.ProjectID, f.Name)
	if err != nil {
		return err
	}
	selfID := ""
	if exists {
		selfID = self.ID
	}
	r, err := sy.s.Resources.CheckFile(ctx, sy.b.ProjectID, selfID, namespace, f.Content)
	if err != nil {
		return err
	}
	if !r.Valid {
		errs := make([]validationError, len(r.Errors))
		for i, e := range r.Errors {
			errs[i] = validationError{location: e.Location, message: e.Message, line: e.Line, column: e.Column}
		}
		sy.invalid(f.Path, errs)
		return nil
	}
	w := gitops.Write{Binding: sy.b, Commit: sy.c, File: f, Hash: hash, Now: sy.s.now()}
	var out write
	err = sy.s.DB.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		out = write{}
		res, exists, err := sy.s.Resources.GitResourceByName(ctx, q, sy.b.ProjectID, f.Name)
		if err != nil {
			return err
		}
		if !exists {
			if sy.mayCreate != "" {
				out.refused = sy.mayCreate + ": " + sy.what(f.Name) + " isn't created"
				return nil
			}
			created, rev, err := sy.s.Resources.CreateFromGit(ctx, q, sy.b.ProjectID, namespace, w, r.Objects)
			out.id, out.revision = created.ID, rev.Number
			return err
		}
		out.id = res.ID
		moved := res.Namespace != namespace
		p := sy.decide(res.Git, res.Hash, res.Latest.ContentHash, f.Path, hash, moved)
		if moved && !p.detached {
			// A new default namespace is a new revision when it moves an
			// object of the file, else the resource's field alone.
			same, err := sy.s.Resources.SameObjects(ctx, q, sy.b.ProjectID, res.ID, r.Objects)
			if err != nil {
				return err
			}
			p.revision = p.revision || !same
			p.fields = append(p.fields, "namespace")
		}
		switch {
		case p.detached:
			out.refused = sy.what(f.Name) + " is detached from git: the binding skips its file until it's attached again"
			return nil
		case p.skip:
			out.paused = res.Git.AutoDeployPaused()
			return nil
		case (p.needsUpdate() || moved) && sy.mayUpdate != "":
			out.refused = sy.mayUpdate + ": " + sy.what(f.Name) + " isn't updated"
			return nil
		}
		rev, err := sy.s.Resources.ApplyFromGit(ctx, q, sy.b.ProjectID, res, resources.GitApply{
			Write: w, Namespace: namespace, Revision: p.revision, Objects: r.Objects, Paused: p.paused, Fields: p.fields,
			Adopted: p.adopted,
		})
		if rev != nil {
			out.revision = rev.Number
		}
		out.paused = p.paused
		return err
	})
	return sy.written(ctx, f, out, err)
}

// written records the outcome of a file's write, err its transaction's:
// a refusal, or an error of the API's kinds, such as an object that another
// resource took meanwhile, is the file's problem; another error fails the
// binding's sync. A revision that it wrote is deployed, with the binding's
// auto-deploy, unless the object's is paused.
func (sy *pass) written(ctx context.Context, f gitops.NamedFile, out write, err error) error {
	if ae, ok := errors.AsType[*apperr.Error](err); ok && ae.Kind != apperr.Unavailable {
		sy.problem(f.Path, errorText(ae))
		return nil
	}
	if err != nil {
		return err
	}
	if out.refused != "" {
		sy.problem(f.Path, out.refused)
		return nil
	}
	if out.revision == 0 || !sy.b.AutoDeploy || out.paused {
		return nil
	}
	notDeployed := fmt.Sprintf("the revision %d of %s isn't deployed", out.revision, sy.what(f.Name))
	if sy.mayDeploy != "" {
		sy.problem(f.Path, sy.mayDeploy+": "+notDeployed)
		return nil
	}
	g := deployments.GitDeploy{BindingID: sy.b.ID, UserID: sy.b.UserID, Path: f.Path, Commit: sy.c.Commit,
		Subject: sy.c.Subject}
	if sy.kind == stacks.TargetType {
		g.StackID = out.id
	} else {
		g.ResourceID = out.id
	}
	g.Check = sy.s.stillDeploys(sy.b.ID, sy.b.ProjectID, g)
	if _, err := sy.s.Deployments.DeployFromGit(ctx, sy.b.ProjectID, g); err != nil {
		ae, ok := errors.AsType[*apperr.Error](err)
		if !ok {
			sy.s.Log.Error("can't start a binding's deploy", "binding_id", sy.b.ID, "path", f.Path, "error", err.Error())
			sy.problem(f.Path, notDeployed+": the master couldn't start the deploy: its log says why")
			return nil
		}
		sy.problem(f.Path, notDeployed+": "+errorText(ae))
	}
	return nil
}

// errorText returns an error of the API's kinds as a binding's problem
// says it: its code, its message, and its details.
func errorText(e *apperr.Error) string {
	text := e.Code + ": " + e.Message
	var details []string
	for i, d := range e.Details {
		if i == maxErrors {
			details = append(details, fmt.Sprintf("and %d more", len(e.Details)-i))
			break
		}
		at := d.Location
		if d.Line > 0 {
			at = fmt.Sprintf("%d:%d: %s", d.Line, d.Column, d.Location)
		}
		details = append(details, strings.TrimPrefix(at+": "+d.Message, ": "))
	}
	if len(details) > 0 {
		text += " (" + strings.Join(details, "; ") + ")"
	}
	return text
}

// errNoLongerDeploys is a binding's deploy that waited for another
// deployment, and may no longer start, as its check says.
var errNoLongerDeploys = errors.New("gitdeploy: the deploy may no longer start")

// stillDeploys returns the check of a binding's deploy, before it starts:
// the binding's auto-deploy is on, it isn't paused, its user holds
// deployments.create in the project, and the binding still manages the
// stack or the resource, whose auto-deploy isn't paused.
func (s *Service) stillDeploys(bindingID, projectID string, g deployments.GitDeploy) func(context.Context) error {
	return func(ctx context.Context) error {
		q := s.DB.Read()
		row, err := q.GetGitBinding(ctx, bindingID)
		if err != nil {
			return fmt.Errorf("%w: the binding %s: %w", errNoLongerDeploys, bindingID, err)
		}
		if row.AutoDeploy == 0 || row.Status == gitops.StatusPaused {
			return fmt.Errorf("%w: the binding's auto-deploy is off, or the binding is paused", errNoLongerDeploys)
		}
		// The token that set the binding up may have ended while the
		// deploy waited, by its expiry too (LATER-01).
		if row.PatID != nil {
			ended, err := pats.Ended(ctx, q, *row.PatID, time.Now())
			if err != nil {
				return err
			}
			if ended != "" {
				return fmt.Errorf("%w: %s", errNoLongerDeploys, pats.Stopped(ended))
			}
		}
		why, err := s.Git.Lacks(ctx, gitops.Binding{UserID: row.UserID, ProjectID: projectID}, rbac.DeploymentsCreate)
		if err != nil {
			return err
		}
		if why != "" {
			return fmt.Errorf("%w: %s", errNoLongerDeploys, why)
		}
		var src *gitops.Source
		if g.StackID != "" {
			st, err := q.GetStack(ctx, queries.GetStackParams{ProjectID: projectID, ID: g.StackID})
			if err != nil {
				return fmt.Errorf("%w: the stack: %w", errNoLongerDeploys, err)
			}
			src = stackSource(st)
		} else {
			r, err := q.GetResource(ctx, queries.GetResourceParams{ProjectID: projectID, ID: g.ResourceID})
			if err != nil {
				return fmt.Errorf("%w: the resource: %w", errNoLongerDeploys, err)
			}
			src = resourceSource(r)
		}
		if src == nil || src.BindingID != bindingID || !src.Managed() || src.AutoDeployPaused() {
			return fmt.Errorf("%w: git no longer manages it, or its auto-deploy is paused", errNoLongerDeploys)
		}
		return nil
	}
}

// stackSource returns what the check needs of where git keeps a stack.
func stackSource(row queries.Stack) *gitops.Source {
	if row.GitBindingID == nil {
		return nil
	}
	g := &gitops.Source{BindingID: *row.GitBindingID, Detached: row.GitDetached != 0}
	if row.GitPausedAt != nil {
		g.PausedAt = store.TimeFromDB(*row.GitPausedAt)
	}
	return g
}

// resourceSource returns what the check needs of where git keeps a
// resource.
func resourceSource(row queries.Resource) *gitops.Source {
	if row.GitBindingID == nil {
		return nil
	}
	g := &gitops.Source{BindingID: *row.GitBindingID, Detached: row.GitDetached != 0}
	if row.GitPausedAt != nil {
		g.PausedAt = store.TimeFromDB(*row.GitPausedAt)
	}
	return g
}

// missing marks the binding's stacks or resources whose files are gone,
// those that no name of the folder's files names, as missing from git, in
// one transaction.
func (sy *pass) missing(ctx context.Context, names map[string]bool) error {
	return sy.s.DB.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		if sy.kind == resources.TargetType {
			list, err := sy.s.Resources.GitOf(ctx, q, sy.b.ProjectID, sy.b.ID)
			if err != nil {
				return err
			}
			for _, r := range list {
				if !r.Git.Detached && !r.Git.Missing && !names[r.Name] {
					if err := sy.s.Resources.MarkMissingFromGit(ctx, q, sy.b.ProjectID, r); err != nil {
						return err
					}
				}
			}
			return nil
		}
		list, err := sy.s.Stacks.GitOf(ctx, q, sy.b.ProjectID, sy.b.ID)
		if err != nil {
			return err
		}
		for _, st := range list {
			if !st.Git.Detached && !st.Git.Missing && !names[st.Name] {
				if err := sy.s.Stacks.MarkMissingFromGit(ctx, q, sy.b.ProjectID, st); err != nil {
					return err
				}
			}
		}
		return nil
	})
}
