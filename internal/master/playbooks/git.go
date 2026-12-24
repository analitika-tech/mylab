package playbooks

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/analitika-tech/mylab/internal/master/audit"
	"github.com/analitika-tech/mylab/internal/master/gitops"
	"github.com/analitika-tech/mylab/internal/master/gitops/gitfetch"
	"github.com/analitika-tech/mylab/internal/master/ids"
	"github.com/analitika-tech/mylab/internal/master/projects"
	"github.com/analitika-tech/mylab/internal/master/rbac"
	"github.com/analitika-tech/mylab/internal/master/store"
	"github.com/analitika-tech/mylab/internal/master/store/queries"
)

// Playbooks from git (GIT-02, decided with the user on 2026-12-15): each
// *.yml or *.yaml file directly in a folder is the playbook named after the
// file, without its extension, as the shell's *.yml matches them, so that
// a hidden file isn't one. Subfolders, which hold the playbooks' support
// files, and other files are ignored. A project binding's folder is its
// playbooks/; the platform's playbooks' binding's is its own folder.
//
// Each sync of a binding reads its whole folder (gitops.Changes.Files),
// since the problems that it returns replace the last sync's: a file that
// fails the validation isn't applied, and shows its errors on the binding,
// sync after sync, while the others are. A playbook that has the name of a
// file and no binding is adopted, and gets a new version only when the
// file differs from its content; one that a user detached is skipped. A
// playbook whose file is gone is marked missing from git: nothing is
// deleted, and a push never runs anything.

// GitFolder is the folder of a project's playbooks, in its binding's
// folder.
const GitFolder = "playbooks/"

// maxGitErrors is how many errors of a file's validation its binding shows.
const maxGitErrors = 20

// GitFile is a playbook's file in a binding's folder: its Name is the
// playbook's, the file's without its extension.
type GitFile = gitops.NamedFile

// gitName returns the name of the playbook that the file at path holds, if
// it's a playbook's file of the folder: a *.yml or *.yaml directly in it,
// and not a hidden one.
func gitName(folder, path string) (string, bool) {
	rest, ok := strings.CutPrefix(path, folder)
	if !ok || rest == "" || strings.Contains(rest, "/") || strings.HasPrefix(rest, ".") {
		return "", false
	}
	for _, ext := range []string{".yml", ".yaml"} {
		if name, ok := strings.CutSuffix(rest, ext); ok {
			return name, true
		}
	}
	return "", false
}

// GitFiles returns the playbooks' files of the folder among files, the
// names that its files give, those that it refuses and those that the sync
// skipped included, and the problems of the files that it refuses: those
// whose names aren't a playbook's, and two files that give one name, as
// x.yml and x.yaml do, which are both refused. skipped are the paths that
// the sync didn't read, which the binding lists already.
func GitFiles(folder string, files []gitfetch.File, skipped []string) (found []GitFile, names map[string]bool, problems []gitops.Problem) {
	return gitops.NameFiles("playbook", files, skipped, func(path string) (string, string, bool) {
		name, ok := gitName(folder, path)
		if !ok {
			return "", "", false
		}
		if normalized, err := projects.NormalizeName(name); err != nil || normalized != name {
			return name, fmt.Sprintf("would be the playbook %q, which isn't a playbook's name: 1 to %d characters, "+
				"without control characters, or white space at either end", name, projects.MaxNameLength), true
		}
		return name, "", true
	})
}

// gitErrors returns the errors of a file's validation, r, as the problems
// of its binding: the first maxGitErrors, as labctl's validate prints them,
// and how many more there are.
func gitErrors(path string, r Result) []gitops.Problem {
	var ps []gitops.Problem
	for i, e := range r.Errors {
		if i == maxGitErrors {
			ps = append(ps, gitops.Problem{Path: path, Message: fmt.Sprintf("has %d more errors, which a validation of the file lists",
				len(r.Errors)-i)})
			break
		}
		ps = append(ps, gitops.Problem{Path: path, Message: fmt.Sprintf("%d:%d: %s: %s", e.Line, e.Column, e.Location, e.Message)})
	}
	return ps
}

// GitPlaybook is a playbook of a project or of the platform, without its
// content, as a sync of a binding sees it.
type GitPlaybook struct {
	ID          string
	Name        string
	ContentHash string
	Version     int64
	// BindingID is the binding whose folder holds its file, or "", and
	// Path the file.
	BindingID string
	Path      string
	Detached  bool
	Missing   bool
}

// GitWrite is a file of a binding's folder that a sync writes to a
// playbook.
type GitWrite struct {
	Binding gitops.Binding
	Commit  gitops.SyncedCommit
	File    GitFile
	// Hash is the SHA-256 of the file's content, and Version the
	// playbook's version with it.
	Hash    string
	Version int64
	// Fields are what the write changes, for the audit log: content, and
	// git, when the playbook comes under the binding, or moves to another
	// file of the same name, or its file is back.
	Fields []string
	// Adopted reports whether the playbook comes under the binding.
	Adopted bool
	// Now is the write's time.
	Now time.Time
}

// Details returns the audit log's details of the write to the playbook
// called name, at the version.
func (w GitWrite) Details() audit.Details {
	d := audit.Details{
		"name": w.File.Name, "version": w.Version, "binding_id": w.Binding.ID, "path": w.File.Path, "commit": w.Commit.Commit,
	}
	if w.Fields != nil {
		d["fields"] = w.Fields
	}
	if w.Adopted {
		d["adopted"] = true
	}
	return d
}

// MissingDetails returns the audit log's details of the playbook p, whose
// file is gone from the binding's folder.
func MissingDetails(p GitPlaybook) audit.Details {
	return audit.Details{"name": p.Name, "version": p.Version, "binding_id": p.BindingID, "path": p.Path,
		"fields": []string{"missing_from_git"}}
}

// GitScope is where a binding's playbooks are: a project's, or the
// platform's (package platformplaybooks). Each method runs in a sync's
// write transaction, and records what it writes.
type GitScope interface {
	// List returns the scope's playbooks.
	List(ctx context.Context, q *queries.Queries) ([]GitPlaybook, error)
	// Create stores the playbook of a new file, at version 1.
	Create(ctx context.Context, q *queries.Queries, w GitWrite) error
	// Apply writes a file to the playbook with the ID.
	Apply(ctx context.Context, q *queries.Queries, id string, w GitWrite) error
	// MarkMissing marks the playbook p as missing from git.
	MarkMissing(ctx context.Context, q *queries.Queries, p GitPlaybook) error
}

// GitMay says what a binding's sync may do on behalf of its user: each
// field is empty when the user may, and otherwise says why not.
type GitMay struct {
	// Create is about creating a playbook, and Update about a new version
	// of one, or adopting it.
	Create, Update string
}

// GitApplier applies a binding's folder to the playbooks of a scope.
type GitApplier struct {
	DB    *store.DB
	Scope GitScope
	// Validate validates a playbook's content: Validate, or
	// ValidatePlatform.
	Validate func(content string) Result
	Now      func() time.Time
}

// Apply applies the playbooks' files of the folder, in what the sync of
// the binding b at the commit c read, ch, to the scope's playbooks, as far
// as may allows, and returns the problems of the files that it didn't
// apply, by their paths. It writes in one transaction, which an error
// rolls back: the binding's next sync applies the folder again.
func (a GitApplier) Apply(ctx context.Context, folder string, may GitMay, b gitops.Binding, c gitops.SyncedCommit,
	ch gitops.Changes,
) ([]gitops.Problem, error) {
	found, names, problems := GitFiles(folder, ch.Files, ch.Skipped)
	// The files are validated before the transaction, which holds the
	// database's writer.
	var valid []GitFile
	for _, f := range found {
		switch {
		case !utf8.ValidString(f.Content):
			problems = append(problems, gitops.Problem{Path: f.Path, Message: "isn't UTF-8 text, which a playbook is"})
		case len(f.Content) > MaxContentBytes:
			problems = append(problems, gitops.Problem{Path: f.Path,
				Message: "is longer than " + strconv.Itoa(MaxContentBytes) + " bytes, a playbook's most"})
		default:
			if r := a.Validate(f.Content); !r.Valid() {
				problems = append(problems, gitErrors(f.Path, r)...)
				continue
			}
			valid = append(valid, f)
		}
	}
	var refused []gitops.Problem
	err := a.DB.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		refused = nil
		list, err := a.Scope.List(ctx, q)
		if err != nil {
			return err
		}
		byName := make(map[string]GitPlaybook, len(list))
		for _, p := range list {
			byName[p.Name] = p
		}
		now := a.Now()
		for _, f := range valid {
			w := GitWrite{Binding: b, Commit: c, File: f, Hash: ContentHash(f.Content), Version: 1, Now: now}
			p, exists := byName[f.Name]
			mine := exists && p.BindingID == b.ID
			switch {
			case mine && p.Detached:
				refused = append(refused, gitops.Problem{Path: f.Path, Message: "the playbook " + f.Name +
					" is detached from git: the binding skips its file until the playbook is attached again"})
			case mine && p.ContentHash == w.Hash && p.Path == f.Path && !p.Missing:
				// The playbook is the file already.
			case !exists:
				if may.Create != "" {
					refused = append(refused, gitops.Problem{Path: f.Path, Message: may.Create + ": the playbook " + f.Name +
						" isn't created"})
					continue
				}
				if err := a.Scope.Create(ctx, q, w); err != nil {
					return err
				}
			default:
				w.Version, w.Adopted = p.Version, !mine
				if p.ContentHash != w.Hash {
					w.Version++
					w.Fields = append(w.Fields, "content")
				}
				if (w.Adopted || w.Version != p.Version) && may.Update != "" {
					refused = append(refused, gitops.Problem{Path: f.Path, Message: may.Update + ": the playbook " + f.Name +
						" isn't updated"})
					continue
				}
				if w.Adopted || p.Path != f.Path || p.Missing {
					w.Fields = append(w.Fields, "git")
				}
				if err := a.Scope.Apply(ctx, q, p.ID, w); err != nil {
					return err
				}
			}
		}
		for _, p := range list {
			if p.BindingID == b.ID && !p.Detached && !p.Missing && !names[p.Name] {
				if err := a.Scope.MarkMissing(ctx, q, p); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("playbooks: apply the binding %s's folder %s: %w", b.ID, folder, err)
	}
	problems = append(problems, refused...)
	slices.SortStableFunc(problems, func(x, y gitops.Problem) int { return cmp.Compare(x.Path, y.Path) })
	return problems, nil
}

// FollowGit has the project's playbooks follow g's project bindings
// (GIT-02): each sync of one writes its playbooks/ folder to the project's
// playbooks, and Attach asks g to read a binding's folder again. The master
// calls it once, at startup.
func (s *Service) FollowGit(g *gitops.Service) {
	s.git = g
	g.AddHandler(gitops.KindProject, gitHandler{s: s})
}

// gitHandler writes a project binding's playbooks/ to the project's
// playbooks.
type gitHandler struct{ s *Service }

// Apply writes the playbooks of b's folder, as far as its user may: a new
// playbook needs playbooks.create in the project, and a new version, or an
// adoption, playbooks.update.
func (h gitHandler) Apply(ctx context.Context, b gitops.Binding, c gitops.SyncedCommit, ch gitops.Changes) ([]gitops.Problem, error) {
	if b.ProjectID == "" {
		return nil, nil
	}
	var may GitMay
	for _, check := range []struct {
		perm rbac.Permission
		why  *string
	}{{rbac.PlaybooksCreate, &may.Create}, {rbac.PlaybooksUpdate, &may.Update}} {
		why, err := h.s.git.Lacks(ctx, b, check.perm)
		if err != nil {
			return nil, err
		}
		*check.why = why
	}
	return GitApplier{DB: h.s.db, Scope: projectScope{s: h.s, projectID: b.ProjectID}, Validate: Validate, Now: h.s.now}.
		Apply(ctx, b.Path+GitFolder, may, b, c, ch)
}

// projectScope is a project's playbooks, as a binding's sync writes them.
type projectScope struct {
	s         *Service
	projectID string
}

func (p projectScope) List(ctx context.Context, q *queries.Queries) ([]GitPlaybook, error) {
	rows, err := q.ListGitPlaybooks(ctx, p.projectID)
	if err != nil {
		return nil, err
	}
	out := make([]GitPlaybook, len(rows))
	for i, r := range rows {
		out[i] = GitPlaybook{
			ID: r.ID, Name: r.Name, ContentHash: r.ContentHash, Version: r.Version, BindingID: deref(r.GitBindingID),
			Path: deref(r.GitPath), Detached: r.GitDetached != 0, Missing: r.MissingFromGit != 0,
		}
	}
	return out, nil
}

func (p projectScope) Create(ctx context.Context, q *queries.Queries, w GitWrite) error {
	id := ids.New()
	if _, err := q.CreateGitPlaybook(ctx, queries.CreateGitPlaybookParams{
		ID: id, ProjectID: p.projectID, Name: w.File.Name, Content: w.File.Content, ContentHash: w.Hash,
		CreatedAt: store.TimeToDB(w.Now), CreatedBy: w.Binding.UserID,
		GitBindingID: &w.Binding.ID, GitPath: &w.File.Path, GitCommit: &w.Commit.Commit, GitSubject: &w.Commit.Subject,
	}); err != nil {
		return playbookErrors.Translate(err)
	}
	return p.s.audit.Record(ctx, q, audit.Event{
		Action: audit.PlaybookCreated, Actor: audit.System, ProjectID: p.projectID, TargetType: TargetType, TargetID: id,
		Details: w.Details(),
	})
}

func (p projectScope) Apply(ctx context.Context, q *queries.Queries, id string, w GitWrite) error {
	if _, err := q.ApplyGitPlaybook(ctx, queries.ApplyGitPlaybookParams{
		ProjectID: p.projectID, ID: id, Content: w.File.Content, ContentHash: w.Hash, Version: w.Version,
		GitBindingID: &w.Binding.ID, GitPath: &w.File.Path, GitCommit: &w.Commit.Commit, GitSubject: &w.Commit.Subject,
		UpdatedAt: store.TimeToDB(w.Now), UpdatedBy: w.Binding.UserID,
	}); err != nil {
		return playbookErrors.Translate(err)
	}
	return p.s.audit.Record(ctx, q, audit.Event{
		Action: audit.PlaybookUpdated, Actor: audit.System, ProjectID: p.projectID, TargetType: TargetType, TargetID: id,
		Details: w.Details(),
	})
}

func (p projectScope) MarkMissing(ctx context.Context, q *queries.Queries, pb GitPlaybook) error {
	if err := q.SetPlaybookMissingFromGit(ctx, queries.SetPlaybookMissingFromGitParams{ProjectID: p.projectID, ID: pb.ID}); err != nil {
		return err
	}
	return p.s.audit.Record(ctx, q, audit.Event{
		Action: audit.PlaybookUpdated, Actor: audit.System, ProjectID: p.projectID, TargetType: TargetType, TargetID: pb.ID,
		Details: MissingDetails(pb),
	})
}
