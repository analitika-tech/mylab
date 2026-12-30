package web

import (
	"cmp"
	"net/url"
	"slices"
	"strings"
	"time"
)

// A note's references (NOTE-01): the types of the resources that notes
// reference, how a reference shows and where it links, and the lists of a
// scope's resources that the editor's reference picker chooses from.

// noteRefType is a type of resource that notes reference, by the target
// type of its audit events, as the API names it.
type noteRefType struct {
	name, label string
	// project and platform say whether a project's notes, and the
	// platform's, reference it.
	project, platform bool
	// read is the permission that lists a project's resources of the
	// type, or the platform permission that lists the platform's; "" for
	// every signed-in user.
	read string
	// cluster limits the type to the projects of that cluster type: the
	// stacks to a Swarm project's, the resources and namespaces to a
	// Kubernetes project's. inCluster limits it to the projects whose type
	// has a cluster, of either type.
	cluster   string
	inCluster bool
}

// noteRefTypes are the types of the resources that notes reference, in
// the API's order: a project's notes' types, then the platform's own.
var noteRefTypes = []noteRefType{
	{name: "variable", label: "Variable", project: true, read: "variables.read"},
	{name: "registry", label: "Registry", project: true, read: "registries.read"},
	{name: "ssh_key", label: "SSH key", project: true, read: "ssh_keys.read"},
	{name: "server", label: "Server", project: true, read: "servers.read"},
	{name: "stack", label: "Stack", project: true, read: "stacks.read", cluster: clusterSwarm},
	{name: "resource", label: "Resource", project: true, read: "resources.read", cluster: clusterKubernetes},
	{name: "namespace", label: "Namespace", project: true, read: "namespaces.read", cluster: clusterKubernetes},
	{name: "playbook", label: "Playbook", project: true, read: "playbooks.read"},
	{name: "webhook_token", label: "Webhook", project: true, read: "webhooks.manage", inCluster: true},
	{name: "deployment", label: "Deployment", project: true, read: "deployments.read", inCluster: true},
	{name: "worker", label: "Worker", project: true, platform: true, read: "workers.read"},
	{name: "join_token", label: "Join token", project: true, platform: true, read: "join_tokens.manage"},
	{name: "platform_variable", label: "Platform variable", platform: true, read: "platform_variables.manage"},
	{name: "platform_playbook", label: "Platform playbook", platform: true},
	{name: "user", label: "User", platform: true, read: "users.read"},
	{name: "project", label: "Project", platform: true},
}

// refTypeNamed returns the type called name, or one labelled with its
// name, for a type that the UI doesn't know.
func refTypeNamed(name string) noteRefType {
	if i := slices.IndexFunc(noteRefTypes, func(t noteRefType) bool { return t.name == name }); i >= 0 {
		return noteRefTypes[i]
	}
	return noteRefType{name: name, label: upperFirst(strings.ReplaceAll(name, "_", " "))}
}

// refTypeLabel returns the label of the type called name, such as "SSH
// key".
func refTypeLabel(name string) string { return refTypeNamed(name).label }

// refTypes returns the types that the scope's notes reference, and that
// the viewer, whose permissions are perms, may list: a project's of its
// cluster type alone.
func (sc noteScope) refTypes(perms myPermissions) []noteRefType {
	var out []noteRefType
	for _, t := range noteRefTypes {
		switch {
		case sc.project == nil && !t.platform, sc.project != nil && !t.project:
		case sc.project != nil && t.cluster != "" && t.cluster != cmp.Or(sc.project.ClusterType, clusterSwarm):
		case sc.project != nil && t.inCluster && !sc.project.hasCluster():
		case sc.project != nil && t.read != "" && !perms.canInProject(t.read):
		case sc.project == nil && t.read != "" && !t.project && !perms.can(t.read):
		default:
			out = append(out, t)
		}
	}
	return out
}

// refKey returns the key of a reference, "type:id", which the editor's
// checkboxes post.
func refKey(typ, id string) string { return typ + ":" + id }

// parseRefKey returns the type and the ID of a reference's key.
func parseRefKey(key string) (apiNoteRefKey, bool) {
	typ, id, ok := strings.Cut(key, ":")
	if !ok || typ == "" || id == "" {
		return apiNoteRefKey{}, false
	}
	return apiNoteRefKey{Type: typ, ID: id}, true
}

// key returns the reference's key.
func (r apiNoteRef) key() string { return refKey(r.Type, r.ID) }

// name returns the reference's name, or "" when it's deleted or hidden.
func (r apiNoteRef) name() string {
	if r.Deleted || r.Hidden {
		return ""
	}
	return str(r.Name)
}

// refPath returns the path of the page of the resource that the reference
// names, of a note of the project with projectID, or "" for the
// platform's, or "" when it has none that the UI shows: a deleted or
// hidden one's.
func refPath(r apiNoteRef, projectID string) string {
	name := r.name()
	if name == "" {
		return ""
	}
	if r.ProjectID != nil {
		projectID = *r.ProjectID
	}
	in := func(rest string) string {
		if projectID == "" {
			return ""
		}
		return projectPath(projectID) + rest
	}
	id := url.PathEscape(r.ID)
	switch r.Type {
	case "variable":
		return in("/variables/" + url.PathEscape(name))
	case "registry":
		return in("/registries/" + id)
	case "ssh_key":
		return in("/ssh-keys/" + id)
	case "server":
		return in("/servers/" + id)
	case "stack":
		return in("/stacks/" + id)
	case "resource":
		return in("/resources/" + id)
	case "namespace":
		return in("/namespaces/" + id)
	case "playbook":
		return in("/playbooks/" + id)
	case "webhook_token":
		return in("/webhooks")
	case "deployment":
		return in("/deployments/" + id)
	case "worker":
		return in("/workers/" + id)
	case "join_token":
		return in("/join-tokens")
	case "platform_variable":
		return adminVariablesPath + "/" + url.PathEscape(name)
	case "platform_playbook":
		return adminPlaybooksPath + "/" + id
	case "user":
		return usersPath + "/" + id
	case "project":
		return projectPath(r.ID)
	}
	return ""
}

// refItem is a resource that the reference picker lists: its type, its ID
// and its name, and its project's name, for a platform note's worker or
// join token.
type refItem struct {
	typ, id, name, project string
}

func (it refItem) key() string { return refKey(it.typ, it.id) }

// label is the item's name, after its project's, if it has one.
func (it refItem) label() string {
	if it.project != "" {
		return it.project + " / " + it.name
	}
	return it.name
}

// refCatalog lists the resources of a scope that notes may reference, for
// the reference picker, a type at a time, which it keeps for the rest of
// the request.
type refCatalog struct {
	v     *viewer
	scope noteScope
	lists map[string][]refItem
	errs  map[string]error
}

func newRefCatalog(v *viewer, sc noteScope) *refCatalog {
	return &refCatalog{v: v, scope: sc, lists: map[string][]refItem{}, errs: map[string]error{}}
}

// deploymentsPerParent is how many of the latest deployments of each stack
// or resource the picker lists: a project may have thousands.
const deploymentsPerParent = 20

// list returns the scope's resources of the type, by name, or the error of
// the call that lists them.
func (c *refCatalog) list(typ string) ([]refItem, error) {
	if items, ok := c.lists[typ]; ok {
		return items, c.errs[typ]
	}
	items, err := c.load(typ)
	slices.SortStableFunc(items, func(a, b refItem) int {
		return cmp.Or(strings.Compare(a.project, b.project), strings.Compare(strings.ToLower(a.name), strings.ToLower(b.name)))
	})
	c.lists[typ], c.errs[typ] = items, err
	return items, err
}

// load calls the API for the scope's resources of the type.
func (c *refCatalog) load(typ string) ([]refItem, error) {
	api := c.v.api
	if c.scope.isPlatform() {
		return c.loadPlatform(typ)
	}
	pid := c.scope.project.ID
	var out []refItem
	add := func(id, name string) { out = append(out, refItem{typ: typ, id: id, name: name}) }
	switch typ {
	case "variable":
		list, err := api.variables(pid, false)
		for _, x := range list {
			add(x.ID, x.Name)
		}
		return out, err
	case "registry":
		list, err := api.registries(pid)
		for _, x := range list {
			add(x.ID, x.Name)
		}
		return out, err
	case "ssh_key":
		list, err := api.sshKeys(pid)
		for _, x := range list {
			add(x.ID, x.Name)
		}
		return out, err
	case "server":
		list, err := api.servers(pid)
		for _, x := range list {
			add(x.ID, x.Name)
		}
		return out, err
	case "stack":
		list, err := listAll[apiStack](api, stacksAPIPath(pid))
		for _, x := range list {
			add(x.ID, x.Name)
		}
		return out, err
	case "resource":
		list, err := listAll[apiResource](api, resourcesAPIPath(pid))
		for _, x := range list {
			add(x.ID, x.Name)
		}
		return out, err
	case "namespace":
		list, err := api.namespaces(pid)
		for _, x := range list {
			add(x.ID, x.Name)
		}
		return out, err
	case "playbook":
		list, err := api.playbookSummaries(pid)
		for _, x := range list {
			add(x.ID, x.Name)
		}
		return out, err
	case "webhook_token":
		list, err := api.webhooks(pid)
		for _, x := range list {
			add(x.ID, x.name())
		}
		return out, err
	case "deployment":
		return c.deployments(pid)
	case "worker":
		return workerItems(api, pid, "")
	case "join_token":
		return joinTokenItems(api, pid, "")
	}
	return nil, nil
}

// loadPlatform calls the API for the platform's resources of the type: a
// worker or a join token of any project that the viewer sees.
func (c *refCatalog) loadPlatform(typ string) ([]refItem, error) {
	api := c.v.api
	var out []refItem
	add := func(id, name string) { out = append(out, refItem{typ: typ, id: id, name: name}) }
	switch typ {
	case "platform_variable":
		list, err := api.platformVariables()
		for _, x := range list {
			add(x.ID, x.Name)
		}
		return out, err
	case "platform_playbook":
		list, err := api.platformPlaybooks()
		for _, x := range list {
			add(x.ID, x.Name)
		}
		return out, err
	case "user":
		list, err := api.users("")
		for _, x := range list {
			if x.Status != "removed" {
				add(x.ID, x.Email)
			}
		}
		return out, err
	case "project":
		list, err := api.projects()
		for _, x := range list {
			add(x.ID, x.Name)
		}
		return out, err
	case "worker", "join_token":
		projects, err := api.projects()
		if err != nil {
			return nil, err
		}
		for _, p := range projects {
			var items []refItem
			if typ == "worker" {
				items, err = workerItems(api, p.ID, p.Name)
			} else {
				items, err = joinTokenItems(api, p.ID, p.Name)
			}
			if err != nil && !refused(err) {
				return out, err
			}
			out = append(out, items...)
		}
		return out, nil
	}
	return nil, nil
}

// workerItems lists the project's workers, revoked ones too, each named
// after its server, or its host, as notes name them.
func workerItems(api *apiClient, projectID, project string) ([]refItem, error) {
	list, err := listAll[apiWorker](api, workersAPIPath(projectID))
	var out []refItem
	for _, x := range list {
		out = append(out, refItem{typ: "worker", id: x.ID, name: cmp.Or(str(x.ServerName), x.Hostname), project: project})
	}
	return out, err
}

// joinTokenItems lists the project's join tokens, revoked ones too, each
// named after its description, or when it was created.
func joinTokenItems(api *apiClient, projectID, project string) ([]refItem, error) {
	list, err := listAll[apiJoinToken](api, joinTokensAPIPath(projectID)+"?include_revoked=true")
	var out []refItem
	for _, x := range list {
		out = append(out, refItem{typ: "join_token", id: x.ID, name: joinTokenName(x.Description, x.CreatedAt), project: project})
	}
	return out, err
}

// joinTokenName names a join token as notes do: its description, or when
// it was created.
func joinTokenName(description string, created time.Time) string {
	if description != "" {
		return description
	}
	return "created " + created.UTC().Format(time.DateOnly)
}

// deployments lists the latest deployments of each of the project's stacks,
// or resources, each named as notes name it: its stack's or resource's
// name, its action, and when it was created.
func (c *refCatalog) deployments(projectID string) ([]refItem, error) {
	type parent struct{ name, path string }
	var parents []parent
	if c.scope.project.isKubernetes() {
		list, err := listAll[apiResource](c.v.api, resourcesAPIPath(projectID))
		if err != nil {
			return nil, err
		}
		for _, x := range list {
			parents = append(parents, parent{x.Name, resourceDeploymentsAPIPath(projectID, x.ID)})
		}
	} else {
		list, err := listAll[apiStack](c.v.api, stacksAPIPath(projectID))
		if err != nil {
			return nil, err
		}
		for _, x := range list {
			parents = append(parents, parent{x.Name, deploymentsAPIPath(projectID, x.ID)})
		}
	}
	var out []refItem
	for _, p := range parents {
		page, err := c.v.api.deploymentsAt(p.path, deploymentFilter{}, deploymentsPerParent)
		if err != nil {
			return out, err
		}
		for _, d := range page.Items {
			name := p.name + " " + d.Action + ", " + d.CreatedAt.UTC().Format("2006-01-02 15:04 UTC")
			out = append(out, refItem{typ: "deployment", id: d.ID, name: name})
		}
	}
	return out, nil
}

// find returns the item of the type with the ID, if the type's list has
// it.
func (c *refCatalog) find(typ, id string) (refItem, bool) {
	items, _ := c.list(typ)
	i := slices.IndexFunc(items, func(it refItem) bool { return it.id == id })
	if i < 0 {
		return refItem{}, false
	}
	return items[i], true
}
