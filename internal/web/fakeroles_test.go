package web

import (
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// fakePermission is a permission of the fake's catalog.
type fakePermission struct {
	name, scope, description string
	sensitive, restricted    bool
}

// fakeCatalog is the fake's catalog of permissions, in the API's order: a
// part of the API's, with its restricted permission, roles.manage, two of
// its sensitive ones, groups that the pages label their own way, such as
// ssh_keys, and the notes' (UI-41).
var fakeCatalog = []fakePermission{
	{name: "projects.create", scope: "platform", description: "Create projects. The creator becomes the project's owner."},
	{name: "users.read", scope: "platform", description: "List and read users."},
	{name: "users.invite", scope: "platform", description: "Create, list, revoke and resend invites."},
	{name: "users.manage", scope: "platform", description: "Disable, enable and remove users, revoke their sessions, and change their platform roles."},
	{name: "roles.read", scope: "platform", description: "Read role definitions."},
	{name: "roles.manage", scope: "platform", description: "Create, update and delete roles.", restricted: true},
	{name: "audit.read_all", scope: "platform", description: "Read the whole audit log."},
	{name: "platform_playbooks.manage", scope: "platform", description: "Create, update, delete and validate platform playbooks, which every project can run.", sensitive: true, restricted: true},
	{name: "platform_variables.manage", scope: "platform", description: "Create, read, update and delete platform variables, which every project can use.", sensitive: true, restricted: true},
	{name: "git_repositories.manage", scope: "platform", description: "Connect, change, sync and delete the git repositories that myLab follows, read their webhooks' deliveries, bind their folders to the platform's docs, and see every binding.", restricted: true},
	{name: "platform_notes.read", scope: "platform", description: "Read the platform's notes."},
	{name: "platform_notes.manage", scope: "platform", description: "Create, change, mark done, archive, reopen and delete the platform's notes."},
	{name: "settings.read", scope: "platform", description: "Read the platform's settings."},
	{name: "settings.manage", scope: "platform", description: "Change the platform's settings.", sensitive: true, restricted: true},
	{name: "project.read", scope: "project", description: "See the project. Every project role includes it."},
	{name: "project.update", scope: "project", description: "Rename the project and change its description."},
	{name: "project.delete", scope: "project", description: "Delete the project.", sensitive: true},
	{name: "members.read", scope: "project", description: "List the project's members and their roles."},
	{name: "members.manage", scope: "project", description: "Grant, change and revoke project roles."},
	{name: "audit.read", scope: "project", description: "Read the project's audit events."},
	{name: "ssh_keys.read", scope: "project", description: "List and read SSH keys. Private keys are never readable."},
	{name: "ssh_keys.create", scope: "project", description: "Create SSH keys."},
	{name: "ssh_keys.update", scope: "project", description: "Update SSH keys."},
	{name: "ssh_keys.delete", scope: "project", description: "Delete SSH keys."},
	{name: "servers.read", scope: "project", description: "List and read servers, and ping them."},
	{name: "servers.create", scope: "project", description: "Create servers."},
	{name: "servers.update", scope: "project", description: "Update servers, and accept a server's changed host key."},
	{name: "servers.delete", scope: "project", description: "Delete servers."},
	{name: "servers.exec", scope: "project", description: "Run commands on the project's servers over SSH, as root unless the command asks otherwise, and list your own.", sensitive: true},
	{name: "registries.read", scope: "project", description: "List and read registries, and test a saved registry."},
	{name: "registries.create", scope: "project", description: "Create registries, and test credentials before saving them."},
	{name: "registries.update", scope: "project", description: "Update registries."},
	{name: "registries.delete", scope: "project", description: "Delete registries."},
	{name: "variables.read", scope: "project", description: "List variables and read their metadata."},
	{name: "variables.read_values", scope: "project", description: "Read the values of non-secret variables."},
	{name: "variables.create", scope: "project", description: "Create variables."},
	{name: "variables.update", scope: "project", description: "Update variables."},
	{name: "variables.delete", scope: "project", description: "Delete variables."},
	{name: "playbooks.read", scope: "project", description: "List and read playbooks, and validate one without saving it."},
	{name: "playbooks.create", scope: "project", description: "Create playbooks."},
	{name: "playbooks.update", scope: "project", description: "Update playbooks."},
	{name: "playbooks.delete", scope: "project", description: "Delete playbooks."},
	{name: "playbook_runs.read", scope: "project", description: "List runs and read their output."},
	{name: "playbook_runs.execute", scope: "project", description: "Start playbook runs and dry runs.", sensitive: true},
	{name: "playbook_runs.cancel", scope: "project", description: "Cancel runs."},
	{name: "jobs.read", scope: "project", description: "List and read jobs, the project's playbooks on a schedule, without their extra vars' values."},
	{name: "jobs.manage", scope: "project", description: "Create, change, pause, resume and delete jobs, and read their extra vars' values: creating, changing and resuming a job also needs playbook_runs.execute, and makes you the owner whose permissions its runs use; approving its playbook's content, as a creation does, needs playbooks.read for a project's playbook.", sensitive: true},
	{name: "join_tokens.manage", scope: "project", description: "Create, list and revoke join tokens.", sensitive: true},
	{name: "workers.read", scope: "project", description: "Read workers, their status and their vitals."},
	{name: "workers.manage", scope: "project", description: "Revoke and delete workers."},
	{name: "stacks.read", scope: "project", description: "List and read stacks and their revisions."},
	{name: "stacks.create", scope: "project", description: "Create stacks."},
	{name: "stacks.update", scope: "project", description: "Update stacks: create revisions, and restore them."},
	{name: "stacks.delete", scope: "project", description: "Delete stack definitions."},
	{name: "stacks.undeploy", scope: "project", description: "Remove a stack from the cluster.", sensitive: true},
	{name: "deployments.read", scope: "project", description: "Read the deployment history and the deployments' output."},
	{name: "deployments.create", scope: "project", description: "Deploy stacks, and restore a revision and deploy it.", sensitive: true},
	{name: "deployments.cancel", scope: "project", description: "Cancel deployments."},
	{name: "monitoring.read", scope: "project", description: "See the live cluster: its nodes, stacks, services and tasks, and the overview."},
	{name: "logs.read", scope: "project", description: "Read service logs: live, from history, and as a download."},
	{name: "container_sessions.create", scope: "project", description: "Open container sessions, and list and end your own.", sensitive: true},
	{name: "container_sessions.manage", scope: "project", description: "List and end everyone's container sessions."},
	{name: "webhooks.manage", scope: "project", description: "Create, rotate, list and revoke the services' webhook URLs; creating and rotating also needs deployments.create.", sensitive: true},
	{name: "namespaces.read", scope: "project", description: "List and read a Kubernetes project's namespaces."},
	{name: "namespaces.manage", scope: "project", description: "Create, change and delete a Kubernetes project's namespaces; deleting one deletes everything in it.", sensitive: true},
	{name: "resources.read", scope: "project", description: "List and read a Kubernetes project's resources, their revisions and objects, and validate files."},
	{name: "resources.create", scope: "project", description: "Create a Kubernetes project's resources."},
	{name: "resources.update", scope: "project", description: "Save, and restore, a Kubernetes project's resources' revisions, and change their descriptions and default namespaces."},
	{name: "resources.delete", scope: "project", description: "Delete a Kubernetes project's resources."},
	{name: "resources.undeploy", scope: "project", description: "Remove a Kubernetes project's resources' objects from the cluster.", sensitive: true},
	{name: "alerts.read", scope: "project", description: "See the project's alerts and their history, as a list and as a live stream."},
	{name: "alerts.checks.manage", scope: "project", description: "Create and delete the project's custom checks, which raise alerts: a command check needs servers.exec too."},
	{name: "git_bindings.manage", scope: "project", description: "Bind the project's folder of a git repository to the project, and pause, resume and delete the binding."},
	{name: "notes.read", scope: "project", description: "Read the project's notes."},
	{name: "notes.manage", scope: "project", description: "Create, change, mark done, archive, reopen and delete the project's notes."},
}

// writeCatalog answers GET /permissions: the whole catalog, in one page.
func writeCatalog(w http.ResponseWriter) {
	items := make([]map[string]any, 0, len(fakeCatalog))
	for _, p := range fakeCatalog {
		items = append(items, map[string]any{
			"name": p.name, "scope": p.scope, "description": p.description, "sensitive": p.sensitive, "restricted": p.restricted,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items, "next_cursor": nil})
}

// inCatalogOrder returns the permissions of perms that are in the catalog,
// each once, in the catalog's order, as the API stores a role's.
func inCatalogOrder(perms []string) []string {
	ordered := []string{}
	for _, p := range fakeCatalog {
		if slices.Contains(perms, p.name) {
			ordered = append(ordered, p.name)
		}
	}
	return ordered
}

// fakeRole is a role of fakeAPI.
type fakeRole struct {
	id, name, description string
	// scope is platform or project, and kind builtin, seeded or custom.
	scope, kind string
	// permissions are the role's, in the catalog's order.
	permissions      []string
	created, updated time.Time
	// invites counts the pending invites that give the role.
	invites int
}

func (r *fakeRole) json() map[string]any {
	return map[string]any{
		"id": r.id, "name": r.name, "description": r.description, "scope": r.scope, "kind": r.kind,
		"permissions": r.permissions, "created_at": r.created, "created_by": nil, "updated_at": r.updated, "updated_by": nil,
	}
}

// fakeRoleID returns the ID of the fake's nth role, which sorts in the
// order that the roles were created, as the API's UUIDv7s do.
func fakeRoleID(n int) string {
	return fmt.Sprintf("role-%04d", n)
}

// fakeRoles returns the roles that the fake starts with, as the API's
// first startup creates them: the built-in admin and owner, which hold
// every permission of their scope, and the default project-creator,
// maintainer and viewer.
func fakeRoles() []*fakeRole {
	roles := []*fakeRole{
		{name: "admin", scope: "platform", kind: "builtin", permissions: fakeAdminPermissions,
			description: "Administers the platform: every platform permission, and owner of every project."},
		{name: "project-creator", scope: "platform", kind: "seeded", permissions: fakeCreatorPermissions,
			description: "Creates projects, and owns the projects they create."},
		{name: "owner", scope: "project", kind: "builtin", permissions: fakeProjectPermissions["owner"],
			description: "Owns a project: every project permission."},
		{name: "maintainer", scope: "project", kind: "seeded", permissions: fakeProjectPermissions["maintainer"],
			description: "Maintains a project: every project permission except deleting the project and managing its members."},
		{name: "viewer", scope: "project", kind: "seeded", permissions: fakeProjectPermissions["viewer"],
			description: "Sees a project and its resources, without changing them."},
	}
	for i, r := range roles {
		r.id = fakeRoleID(i + 1)
		r.permissions = slices.Clone(r.permissions)
		r.created, r.updated = fakeCreated, fakeCreated
	}
	return roles
}

// The fake's reader, who holds the custom platform role role-reader, which
// allows roles.read only: they may see the roles, but not change them.
const (
	readerEmail = "reader@lab.test"
	readerName  = "Rita Reader"
	readerRole  = "role-reader"
)

// withReader adds the fake's reader, and their role.
func (f *fakeAPI) withReader() *fakeAPI {
	f.addRole(readerRole, "platform", []string{"roles.read"})
	f.users[readerEmail] = fakeUser{displayName: readerName, platformRoles: []string{readerRole}}
	return f
}

// addRole adds a custom role named name, of scope, which holds perms,
// created at fakeCreated, and returns it.
func (f *fakeAPI) addRole(name, scope string, perms []string) *fakeRole {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.addRoleLocked(name, "", scope, perms, fakeCreated)
}

func (f *fakeAPI) addRoleLocked(name, description, scope string, perms []string, created time.Time) *fakeRole {
	f.roleSeq++
	r := &fakeRole{
		id: fakeRoleID(f.roleSeq), name: name, description: description, scope: scope, kind: "custom",
		permissions: inCatalogOrder(perms), created: created, updated: created,
	}
	f.roles = append(f.roles, r)
	return r
}

// roleNamed returns the role named name, or nil if there's none.
func (f *fakeAPI) roleNamed(name string) *fakeRole {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.roleNamedLocked(name)
}

func (f *fakeAPI) roleNamedLocked(name string) *fakeRole {
	for _, r := range f.roles {
		if r.name == name {
			return r
		}
	}
	return nil
}

// platformPermissionsLocked returns the platform permissions of the user
// with email: what their platform roles give, in the catalog's order.
func (f *fakeAPI) platformPermissionsLocked(email string) []string {
	u := f.users[email]
	var held []string
	if u.admin {
		held = append(held, fakeAdminPermissions...)
	}
	if u.creator {
		held = append(held, fakeCreatorPermissions...)
	}
	for _, name := range u.platformRoles {
		if r := f.roleNamedLocked(name); r != nil {
			held = append(held, r.permissions...)
		}
	}
	return inCatalogOrder(held)
}

// bindingsLocked counts the users who hold role on the platform, and the
// members who hold it in a project. The fake's users and members hold
// roles by name, so a role that a test renames loses them, as the API's,
// which hold them by ID, wouldn't.
func (f *fakeAPI) bindingsLocked(role *fakeRole) (platform, project int) {
	for _, u := range f.users {
		if u.admin && role.name == "admin" || u.creator && role.name == "project-creator" || slices.Contains(u.platformRoles, role.name) {
			platform++
		}
	}
	for _, p := range f.projects {
		for _, roles := range p.roles {
			if slices.Contains(roles, role.name) {
				project++
			}
		}
	}
	return platform, project
}

// fakeRoleRequest is the body of POST /roles, and of PUT /roles/{id}.
// Permissions is nil when the body's is null or missing, and Scope "" when
// it's missing.
type fakeRoleRequest struct {
	Name        string   `json:"name"`
	Description string   `json:"description"`
	Scope       string   `json:"scope"`
	Permissions []string `json:"permissions"`
}

// serveRoles answers the operations of the roles, of the user with email:
// GET and POST /roles, and when id isn't "", GET, PUT and DELETE
// /roles/{id}. As the API does, it lets every signed-in user read the
// roles, of both scopes, or of the one that the query's scope names; and
// to change them, it checks first that they hold roles.manage, and then
// that the role exists.
func (f *fakeAPI) serveRoles(w http.ResponseWriter, r *http.Request, email, id string, body []byte) {
	if r.Method != http.MethodGet && !slices.Contains(f.platformPermissionsLocked(email), "roles.manage") {
		writePermissionDenied(w, "roles.manage")
		return
	}
	var in fakeRoleRequest
	if len(body) > 0 {
		_ = json.Unmarshal(body, &in)
	}
	if id == "" {
		switch r.Method {
		case http.MethodGet:
			scope := r.URL.Query().Get("scope")
			if scope != "" && scope != "platform" && scope != "project" {
				writeProblem(w, http.StatusUnprocessableEntity, "validation_failed", "validation failed",
					fieldProblem{Location: "query.scope", Message: `expected value to be one of "platform, project"`})
				return
			}
			items := []map[string]any{}
			for _, role := range f.roles {
				if scope == "" || role.scope == scope {
					items = append(items, role.json())
				}
			}
			writePage(w, r, items)
		case http.MethodPost:
			f.createRole(w, in)
		default:
			writeProblem(w, http.StatusMethodNotAllowed, "method_not_allowed", "the method isn't allowed")
		}
		return
	}
	var role *fakeRole
	for _, r := range f.roles {
		if r.id == id {
			role = r
		}
	}
	switch {
	case role == nil:
		writeProblem(w, http.StatusNotFound, "role_not_found", "the role doesn't exist")
	case r.Method == http.MethodGet:
		writeJSON(w, http.StatusOK, role.json())
	case r.Method == http.MethodPut:
		f.replaceRole(w, role, in)
	case r.Method == http.MethodDelete:
		f.deleteRole(w, role)
	default:
		writeProblem(w, http.StatusMethodNotAllowed, "method_not_allowed", "the method isn't allowed")
	}
}

// fakeRoleNamePattern is the pattern of a role's name, in the API's
// schema.
const fakeRoleNamePattern = `^[a-z][a-z0-9-]{1,62}$`

var fakeRoleName = regexp.MustCompile(fakeRoleNamePattern)

// checkRoleRequest checks in, the body of POST /roles when create is set,
// or else of PUT /roles/{id}, as the API does, and answers what's wrong
// with a 422: first the API's schema, which finds every field at fault at
// once, with its own messages, and then the description's characters. It
// reports whether in is valid.
func checkRoleRequest(w http.ResponseWriter, in fakeRoleRequest, create bool) bool {
	var errs []fieldProblem
	if !fakeRoleName.MatchString(in.Name) {
		errs = append(errs, fieldProblem{Location: "body.name", Message: "expected string to match pattern " + fakeRoleNamePattern})
	}
	if utf8.RuneCountInString(in.Description) > 1000 {
		errs = append(errs, fieldProblem{Location: "body.description", Message: "expected length <= 1000"})
	}
	if create && in.Scope != "platform" && in.Scope != "project" {
		errs = append(errs, fieldProblem{Location: "body.scope", Message: `expected value to be one of "platform, project"`})
	}
	switch {
	case in.Permissions == nil:
		errs = append(errs, fieldProblem{Location: "body.permissions", Message: "expected array"})
	case len(in.Permissions) == 0:
		errs = append(errs, fieldProblem{Location: "body.permissions", Message: "expected array length >= 1"})
	case len(slices.Compact(slices.Sorted(slices.Values(in.Permissions)))) < len(in.Permissions):
		errs = append(errs, fieldProblem{Location: "body.permissions", Message: "expected array items to be unique"})
	}
	if errs != nil {
		writeProblem(w, http.StatusUnprocessableEntity, "validation_failed", "validation failed", errs...)
		return false
	}
	if strings.ContainsFunc(in.Description, func(r rune) bool { return unicode.IsControl(r) && !strings.ContainsRune("\t\n\r", r) }) {
		writeProblem(w, http.StatusUnprocessableEntity, "validation_failed", "the description is invalid",
			fieldProblem{Location: "body.description", Message: "has a control character other than a tab or a line break"})
		return false
	}
	return true
}

// checkRoleRules checks perms, the permissions of a role of scope, against
// the catalog's rules, as the API does, in its order, and answers the
// first that they break with a 422, which names each permission at fault
// by its index. It reports whether they follow every rule.
func checkRoleRules(w http.ResponseWriter, scope string, perms []string) bool {
	var unknown, mismatched, restricted []fieldProblem
	for i, name := range perms {
		at := "body.permissions[" + strconv.Itoa(i) + "]"
		j := slices.IndexFunc(fakeCatalog, func(p fakePermission) bool { return p.name == name })
		switch {
		case j < 0:
			unknown = append(unknown, fieldProblem{Location: at, Message: name + " isn't in the catalog"})
		case fakeCatalog[j].scope != scope:
			mismatched = append(mismatched, fieldProblem{Location: at,
				Message: fmt.Sprintf("%s is a %s permission, and the role a %s role", name, fakeCatalog[j].scope, scope)})
		case fakeCatalog[j].restricted:
			restricted = append(restricted, fieldProblem{Location: at, Message: name + " belongs to the built-in admin role only"})
		}
	}
	switch {
	case len(unknown) > 0:
		writeProblem(w, http.StatusUnprocessableEntity, "unknown_permission", "a permission isn't in the catalog", unknown...)
	case len(mismatched) > 0:
		writeProblem(w, http.StatusUnprocessableEntity, "permission_scope_mismatch", "a permission isn't of the role's scope", mismatched...)
	case len(restricted) > 0:
		writeProblem(w, http.StatusUnprocessableEntity, "permission_restricted", "a permission is restricted to the built-in admin role", restricted...)
	case scope == "project" && !slices.Contains(perms, "project.read"):
		writeProblem(w, http.StatusUnprocessableEntity, "project_read_required", "a project role must hold project.read",
			fieldProblem{Location: "body.permissions", Message: "lacks project.read"})
	default:
		return true
	}
	return false
}

func writeRoleNameTaken(w http.ResponseWriter) {
	writeProblem(w, http.StatusConflict, "role_name_taken", "a role with this name already exists",
		fieldProblem{Location: "body.name", Message: "is taken"})
}

func writeRoleImmutable(w http.ResponseWriter) {
	writeProblem(w, http.StatusConflict, "role_immutable", "a built-in role can't be changed or deleted")
}

// createRole answers POST /roles, in the API's order: the request must be
// valid, its permissions follow the catalog's rules, and its name be free.
// The new role is a custom one.
func (f *fakeAPI) createRole(w http.ResponseWriter, in fakeRoleRequest) {
	if !checkRoleRequest(w, in, true) || !checkRoleRules(w, in.Scope, in.Permissions) {
		return
	}
	if f.roleNamedLocked(in.Name) != nil {
		writeRoleNameTaken(w)
		return
	}
	writeJSON(w, http.StatusCreated, f.addRoleLocked(in.Name, in.Description, in.Scope, in.Permissions, time.Now()).json())
}

// replaceRole answers PUT /roles/{id} of role, in the API's order: the
// request must be valid, the role not a built-in one, the request's scope,
// if it has one, the role's, its permissions follow the catalog's rules,
// and its name be free. A replacement that changes nothing writes nothing.
func (f *fakeAPI) replaceRole(w http.ResponseWriter, role *fakeRole, in fakeRoleRequest) {
	if !checkRoleRequest(w, in, false) {
		return
	}
	switch {
	case role.kind == "builtin":
		writeRoleImmutable(w)
		return
	case in.Scope != "" && in.Scope != role.scope:
		writeProblem(w, http.StatusUnprocessableEntity, "scope_immutable", "a role's scope can't change",
			fieldProblem{Location: "body.scope", Message: "can't change"})
		return
	case !checkRoleRules(w, role.scope, in.Permissions):
		return
	}
	if other := f.roleNamedLocked(in.Name); other != nil && other != role {
		writeRoleNameTaken(w)
		return
	}
	perms := inCatalogOrder(in.Permissions)
	if in.Name != role.name || in.Description != role.description || !slices.Equal(perms, role.permissions) {
		role.name, role.description, role.permissions, role.updated = in.Name, in.Description, perms, time.Now()
	}
	writeJSON(w, http.StatusOK, role.json())
}

// deleteRole answers DELETE /roles/{id} of role. A built-in role stays,
// and so does one that a user holds, or that a pending invite gives, with a
// 409 role_in_use, whose errors count them.
func (f *fakeAPI) deleteRole(w http.ResponseWriter, role *fakeRole) {
	if role.kind == "builtin" {
		writeRoleImmutable(w)
		return
	}
	if platform, project := f.bindingsLocked(role); platform > 0 || project > 0 || role.invites > 0 {
		writeProblem(w, http.StatusConflict, "role_in_use", fmt.Sprintf(
			"the role is granted by %d platform bindings and %d project bindings, and given by %d pending invites: revoke them first",
			platform, project, role.invites),
			fieldProblem{Location: "platform_bindings", Message: strconv.Itoa(platform)},
			fieldProblem{Location: "project_bindings", Message: strconv.Itoa(project)},
			fieldProblem{Location: "pending_invites", Message: strconv.Itoa(role.invites)})
		return
	}
	f.roles = slices.DeleteFunc(f.roles, func(r *fakeRole) bool { return r == role })
	w.WriteHeader(http.StatusNoContent)
}
