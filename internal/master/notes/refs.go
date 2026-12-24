package notes

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/analitika-tech/mylab/internal/master/rbac"
	"github.com/analitika-tech/mylab/internal/master/store"
	"github.com/analitika-tech/mylab/internal/master/store/queries"
)

// The types of the resources that notes reference: each is the target type
// of the resource's audit events, so that a note's timeline finds them
// (NOTE-03).
const (
	RefVariable         = "variable"
	RefRegistry         = "registry"
	RefSSHKey           = "ssh_key"
	RefServer           = "server"
	RefStack            = "stack"
	RefResource         = "resource"
	RefNamespace        = "namespace"
	RefPlaybook         = "playbook"
	RefWebhook          = "webhook_token"
	RefDeployment       = "deployment"
	RefWorker           = "worker"
	RefJoinToken        = "join_token"
	RefPlatformVariable = "platform_variable"
	RefPlatformPlaybook = "platform_playbook"
	RefUser             = "user"
	RefProject          = "project"
)

// refType is a type of resource that notes reference: where, and who may
// read its resources' names.
type refType struct {
	name string
	// project and platform are whether a project's notes, and the
	// platform's, may reference it: a project's of its own resources, and
	// the platform's of any project's.
	project, platform bool
	// read is the permission that reads the resource's name: a project
	// permission, in the resource's project, or a platform one. everyone
	// is a resource that every signed-in user reads, as a platform
	// playbook; member, a project, which its members and admins see.
	read             rbac.Permission
	everyone, member bool
	// lookup returns the resources of the type with the IDs, by ID.
	lookup func(ctx context.Context, q *queries.Queries, ids []string) (map[string]found, error)
}

// found is a resource that a reference names: its project, "" for one of
// the platform, and its name.
type found struct {
	projectID, name string
}

// RefTypes returns the types of the resources that notes reference, in
// the order of the API's enum: a project's notes', then the platform's own.
func RefTypes() []string {
	out := make([]string, len(refTypes))
	for i, t := range refTypes {
		out[i] = t.name
	}
	return out
}

// ProjectRefTypes returns the types that a project's notes may reference.
func ProjectRefTypes() []string { return refTypesWhere(func(t refType) bool { return t.project }) }

// PlatformRefTypes returns the types that the platform's notes may
// reference.
func PlatformRefTypes() []string { return refTypesWhere(func(t refType) bool { return t.platform }) }

func refTypesWhere(keep func(refType) bool) []string {
	var out []string
	for _, t := range refTypes {
		if keep(t) {
			out = append(out, t.name)
		}
	}
	return out
}

// refTypeOf returns the type called name.
func refTypeOf(name string) (refType, bool) {
	i := slices.IndexFunc(refTypes, func(t refType) bool { return t.name == name })
	if i < 0 {
		return refType{}, false
	}
	return refTypes[i], true
}

// byID returns the rows by their IDs, as found resources.
func byID[R any](rows []R, of func(R) (string, found)) map[string]found {
	out := make(map[string]found, len(rows))
	for _, r := range rows {
		id, f := of(r)
		out[id] = f
	}
	return out
}

// refTypes are the types of the resources that notes reference.
var refTypes = []refType{
	{name: RefVariable, project: true, read: rbac.VariablesRead,
		lookup: func(ctx context.Context, q *queries.Queries, ids []string) (map[string]found, error) {
			rows, err := q.NoteRefVariables(ctx, ids)
			return byID(rows, func(r queries.NoteRefVariablesRow) (string, found) {
				return r.ID, found{r.ProjectID, r.Name}
			}), err
		}},
	{name: RefRegistry, project: true, read: rbac.RegistriesRead,
		lookup: func(ctx context.Context, q *queries.Queries, ids []string) (map[string]found, error) {
			rows, err := q.NoteRefRegistries(ctx, ids)
			return byID(rows, func(r queries.NoteRefRegistriesRow) (string, found) {
				return r.ID, found{r.ProjectID, r.Name}
			}), err
		}},
	{name: RefSSHKey, project: true, read: rbac.SSHKeysRead,
		lookup: func(ctx context.Context, q *queries.Queries, ids []string) (map[string]found, error) {
			rows, err := q.NoteRefSSHKeys(ctx, ids)
			return byID(rows, func(r queries.NoteRefSSHKeysRow) (string, found) {
				return r.ID, found{r.ProjectID, r.Name}
			}), err
		}},
	{name: RefServer, project: true, read: rbac.ServersRead,
		lookup: func(ctx context.Context, q *queries.Queries, ids []string) (map[string]found, error) {
			rows, err := q.NoteRefServers(ctx, ids)
			return byID(rows, func(r queries.NoteRefServersRow) (string, found) {
				return r.ID, found{r.ProjectID, r.Name}
			}), err
		}},
	{name: RefStack, project: true, read: rbac.StacksRead,
		lookup: func(ctx context.Context, q *queries.Queries, ids []string) (map[string]found, error) {
			rows, err := q.NoteRefStacks(ctx, ids)
			return byID(rows, func(r queries.NoteRefStacksRow) (string, found) {
				return r.ID, found{r.ProjectID, r.Name}
			}), err
		}},
	{name: RefResource, project: true, read: rbac.ResourcesRead,
		lookup: func(ctx context.Context, q *queries.Queries, ids []string) (map[string]found, error) {
			rows, err := q.NoteRefResources(ctx, ids)
			return byID(rows, func(r queries.NoteRefResourcesRow) (string, found) {
				return r.ID, found{r.ProjectID, r.Name}
			}), err
		}},
	{name: RefNamespace, project: true, read: rbac.NamespacesRead,
		lookup: func(ctx context.Context, q *queries.Queries, ids []string) (map[string]found, error) {
			rows, err := q.NoteRefNamespaces(ctx, ids)
			return byID(rows, func(r queries.NoteRefNamespacesRow) (string, found) {
				return r.ID, found{r.ProjectID, r.Name}
			}), err
		}},
	{name: RefPlaybook, project: true, read: rbac.PlaybooksRead,
		lookup: func(ctx context.Context, q *queries.Queries, ids []string) (map[string]found, error) {
			rows, err := q.NoteRefPlaybooks(ctx, ids)
			return byID(rows, func(r queries.NoteRefPlaybooksRow) (string, found) {
				return r.ID, found{r.ProjectID, r.Name}
			}), err
		}},
	{name: RefWebhook, project: true, read: rbac.WebhooksManage,
		lookup: func(ctx context.Context, q *queries.Queries, ids []string) (map[string]found, error) {
			rows, err := q.NoteRefWebhooks(ctx, ids)
			return byID(rows, func(r queries.NoteRefWebhooksRow) (string, found) {
				return r.ID, found{r.ProjectID, r.Name}
			}), err
		}},
	{name: RefDeployment, project: true, read: rbac.DeploymentsRead,
		lookup: func(ctx context.Context, q *queries.Queries, ids []string) (map[string]found, error) {
			rows, err := q.NoteRefDeployments(ctx, ids)
			return byID(rows, func(r queries.NoteRefDeploymentsRow) (string, found) {
				// Such as "shop deploy, 2026-12-16 10:00 UTC".
				at := store.TimeFromDB(r.CreatedAt).UTC().Format("2006-01-02 15:04 UTC")
				name := r.Action + ", " + at
				if r.Name != "" {
					name = r.Name + " " + name
				}
				return r.ID, found{r.ProjectID, name}
			}), err
		}},
	{name: RefWorker, project: true, platform: true, read: rbac.WorkersRead,
		lookup: func(ctx context.Context, q *queries.Queries, ids []string) (map[string]found, error) {
			rows, err := q.NoteRefWorkers(ctx, ids)
			return byID(rows, func(r queries.NoteRefWorkersRow) (string, found) {
				return r.ID, found{r.ProjectID, r.Name}
			}), err
		}},
	{name: RefJoinToken, project: true, platform: true, read: rbac.JoinTokensManage,
		lookup: func(ctx context.Context, q *queries.Queries, ids []string) (map[string]found, error) {
			rows, err := q.NoteRefJoinTokens(ctx, ids)
			return byID(rows, func(r queries.NoteRefJoinTokensRow) (string, found) {
				name := r.Description
				if name == "" {
					name = "created " + store.TimeFromDB(r.CreatedAt).UTC().Format(time.DateOnly)
				}
				return r.ID, found{r.ProjectID, name}
			}), err
		}},
	{name: RefPlatformVariable, platform: true, read: rbac.PlatformVariablesManage,
		lookup: func(ctx context.Context, q *queries.Queries, ids []string) (map[string]found, error) {
			rows, err := q.NoteRefPlatformVariables(ctx, ids)
			return byID(rows, func(r queries.NoteRefPlatformVariablesRow) (string, found) {
				return r.ID, found{"", r.Name}
			}), err
		}},
	{name: RefPlatformPlaybook, platform: true, everyone: true,
		lookup: func(ctx context.Context, q *queries.Queries, ids []string) (map[string]found, error) {
			rows, err := q.NoteRefPlatformPlaybooks(ctx, ids)
			return byID(rows, func(r queries.NoteRefPlatformPlaybooksRow) (string, found) {
				return r.ID, found{"", r.Name}
			}), err
		}},
	{name: RefUser, platform: true, read: rbac.UsersRead,
		lookup: func(ctx context.Context, q *queries.Queries, ids []string) (map[string]found, error) {
			rows, err := q.NoteRefUsers(ctx, ids)
			return byID(rows, func(r queries.NoteRefUsersRow) (string, found) {
				return r.ID, found{"", r.Email}
			}), err
		}},
	{name: RefProject, platform: true, member: true,
		lookup: func(ctx context.Context, q *queries.Queries, ids []string) (map[string]found, error) {
			rows, err := q.NoteRefProjects(ctx, ids)
			// A project is its own project, for the check of who sees it.
			return byID(rows, func(r queries.NoteRefProjectsRow) (string, found) {
				return r.ID, found{r.ID, r.Name}
			}), err
		}},
}

// allowed reports whether a note of the project, or of the platform for
// "", may reference resources of the type.
func (t refType) allowed(projectID string) bool {
	if projectID == "" {
		return t.platform
	}
	return t.project
}

// reads reports whether the reader whose permissions are e reads the name
// of a resource of the type, of the project, or of the platform for "".
func (t refType) reads(e rbac.Effective, projectID string) bool {
	switch {
	case t.everyone:
		return true
	case t.member:
		return e.SeesProject(projectID)
	case projectID == "":
		return e.HasPlatform(t.read)
	}
	return e.HasProject(projectID, t.read)
}

// resolve fills in the references of the notes: each one's name, or
// whether it's deleted, as the reader whose permissions are e may see them.
// A project's note references only its own project's resources: another
// project's is deleted, as it can't be the one it named.
func resolve(ctx context.Context, q *queries.Queries, e rbac.Effective, notes []Note) error {
	wanted := map[string][]string{}
	for _, n := range notes {
		for _, r := range n.Refs {
			wanted[r.Type] = append(wanted[r.Type], r.ID)
		}
	}
	got := map[string]map[string]found{}
	for _, t := range refTypes {
		ids := wanted[t.name]
		if len(ids) == 0 {
			continue
		}
		slices.Sort(ids)
		m, err := t.lookup(ctx, q, slices.Compact(ids))
		if err != nil {
			return fmt.Errorf("notes: the %s references: %w", t.name, err)
		}
		got[t.name] = m
	}
	for i := range notes {
		n := &notes[i]
		for j := range n.Refs {
			r := &n.Refs[j]
			t, ok := refTypeOf(r.Type)
			if !ok {
				r.Deleted = true
				continue
			}
			f, exists := got[r.Type][r.ID]
			if exists && n.ProjectID != "" && f.projectID != n.ProjectID {
				exists = false
			}
			switch {
			case n.ProjectID != "" && !t.reads(e, n.ProjectID):
				// What the reader may not read: its type alone.
				r.Hidden = true
			case !exists:
				r.Deleted = true
			case !t.reads(e, f.projectID):
				r.Hidden = true
			default:
				r.Name = f.name
				if t.platform && f.projectID != "" {
					r.ProjectID = f.projectID
				}
			}
		}
	}
	return nil
}
