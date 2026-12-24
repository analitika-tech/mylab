package gitops

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/analitika-tech/myLab/internal/master/audit"
	"github.com/analitika-tech/myLab/internal/master/gitops/gitfetch"
	"github.com/analitika-tech/myLab/internal/master/rbac"
)

// What the handlers that write myLab's objects from a binding's files share:
// GIT-02's playbooks, and GIT-03's stacks and resources. Each file names one
// object of a kind, by a rule of its own; two files that give one name are
// both refused; an object whose file is gone is marked missing from git;
// and a binding acts on behalf of its user, whose permissions decide what
// it may write.

// NamedFile is a file of a binding's folder that names one of myLab's
// objects: a playbook, a stack or a resource.
type NamedFile struct {
	// Name is the object's.
	Name string
	// Path is the file's, from the repository's root.
	Path    string
	Content string
}

// Namer says what a file of a binding's folder names: the object's name and
// true for one of the kind's files, with a problem, for people, when the
// name isn't one that the kind's objects may have; false for a file that
// isn't one of the kind's.
type Namer func(path string) (name, problem string, ok bool)

// NameFiles returns the files among files that name objects of the kind,
// called noun, such as "stack", by nameOf, with their names; the names that
// its files give, those that it refuses and those that the sync skipped
// included, but those that aren't the kind's; and the problems of the files
// that it refuses: those whose names nameOf refuses, and two files that give
// one name, which are both refused. skipped are the paths that the sync
// didn't read, which the binding lists already.
func NameFiles(noun string, files []gitfetch.File, skipped []string, nameOf Namer) (found []NamedFile, names map[string]bool, problems []Problem) {
	names = map[string]bool{}
	paths := map[string][]string{}
	contents := map[string]string{}
	add := func(path string) bool {
		name, problem, ok := nameOf(path)
		if !ok {
			return false
		}
		if problem != "" {
			problems = append(problems, Problem{Path: path, Message: problem})
			return false
		}
		paths[name] = append(paths[name], path)
		return true
	}
	for _, f := range files {
		if add(f.Path) {
			contents[f.Path] = string(f.Content)
		}
	}
	for _, p := range skipped {
		add(p)
	}
	for _, name := range slices.Sorted(maps.Keys(paths)) {
		names[name] = true
		ps := paths[name]
		if len(ps) > 1 {
			slices.Sort(ps)
			for _, p := range ps {
				others := slices.DeleteFunc(slices.Clone(ps), func(o string) bool { return o == p })
				problems = append(problems, Problem{Path: p, Message: "would be the " + noun + " " + name + ", as " +
					strings.Join(others, " and ") + " would: neither is applied until one of them is renamed or removed"})
			}
			continue
		}
		if content, ok := contents[ps[0]]; ok {
			found = append(found, NamedFile{Name: name, Path: ps[0], Content: content})
		}
	}
	return found, names, problems
}

// Lacks returns why the binding's syncs may not do, on behalf of its user,
// what the project permission allows, for people, or "" when its user holds
// it: a file that needs it is a problem of the binding, and the rest of the
// binding syncs (GIT-02, GIT-03).
func (s *Service) Lacks(ctx context.Context, b Binding, perm rbac.Permission) (string, error) {
	ok, err := s.RBAC.Holds(ctx, b.UserID, perm, b.ProjectID)
	if err != nil || ok {
		return "", err
	}
	return "the binding acts on behalf of its user, who doesn't hold " + string(perm) + " in the project", nil
}

// Source is where git keeps an object: a binding's folder holds its file
// (GIT-02's playbooks, GIT-03's stacks and resources).
type Source struct {
	// BindingID is the binding's, and Path the file's, from the
	// repository's root.
	BindingID string
	Path      string
	// Commit is the commit of the last sync that wrote the object's
	// content, or adopted it, and Subject the first line of its message.
	Commit  string
	Subject string
	// Detached reports whether a user detached the object from git: it's a
	// normal one then, whose file the binding skips until it's attached
	// again.
	Detached bool
	// Missing reports whether its file is gone from git.
	Missing bool
	// PausedAt is when a restore of an older revision paused the binding's
	// auto-deploy for a stack or a resource, PausedBy who restored it, and
	// PausedReason why, for people; zero when it isn't paused (GIT-03).
	PausedAt     time.Time
	PausedBy     string
	PausedReason string
}

// Managed reports whether git manages the object: it has a source, and
// isn't detached.
func (g *Source) Managed() bool { return g != nil && !g.Detached }

// AutoDeployPaused reports whether a restore paused the binding's
// auto-deploy for the object, which git manages.
func (g *Source) AutoDeployPaused() bool { return g.Managed() && !g.PausedAt.IsZero() }

// CodeManagedByGit is the code of the 409 that refuses a change of an
// object that git manages, through the API: a playbook (GIT-02), a stack
// or a resource (GIT-03).
const CodeManagedByGit = "managed_by_git"

// Write is a file of a binding's folder that a sync writes to an object.
type Write struct {
	Binding Binding
	Commit  SyncedCommit
	File    NamedFile
	// Hash is the SHA-256 of the file's content, in lower-case hex.
	Hash string
	Now  time.Time
}

// Details returns the audit log's details of the write, by system: the
// binding, the file and the commit.
func (w Write) Details() audit.Details {
	return audit.Details{"binding_id": w.Binding.ID, "path": w.File.Path, "commit": w.Commit.Commit}
}

// PauseReason says why a restore paused the auto-deploy of a stack or a
// resource that git manages (GIT-03), for people: who restored the revision
// numbered from, as the revision number, and what resumes it, a change of
// its file at path.
func PauseReason(from, number int64, who, path string) string {
	if who == "" {
		who = "a user"
	}
	return fmt.Sprintf("%s restored revision %d, as revision %d: auto-deploy resumes with the next push that changes %s",
		who, from, number, path)
}
