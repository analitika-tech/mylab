package web

import (
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// rolesPath is the path of the list of roles, below which are the roles'
// pages.
const rolesPath = "/admin/roles"

// The messages of the 403 pages of the roles' pages, which say what each
// takes.
const (
	rolesNotAllowed       = "Seeing the roles requires the permission roles.read."
	createRoleNotAllowed  = "Creating a role requires the permission roles.manage, which only the admin role holds."
	deleteRoleNotAllowed  = "Deleting a role requires the permission roles.manage, which only the admin role holds."
	builtinRoleNotAllowed = "The built-in roles, admin and owner, can't be changed or deleted."
)

// The scopes of roles and permissions: the whole platform, or one project.
const (
	scopePlatform = "platform"
	scopeProject  = "project"
)

// The kinds of roles: built-in roles come with the master and never change;
// seeded roles, the default ones, are created at its first startup, and
// admins may change and delete them; admins create custom roles.
const (
	kindBuiltin = "builtin"
	kindSeeded  = "seeded"
	kindCustom  = "custom"
)

// apiRole is a role, as the API returns it. The UI leaves out who created
// and last changed it: they're user IDs, which only the holders of
// users.read can look up.
type apiRole struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// Description is "" for none.
	Description string `json:"description"`
	// Scope is where the role is granted: platform or project. It never
	// changes.
	Scope string `json:"scope"`
	// Kind is builtin, seeded or custom.
	Kind string `json:"kind"`
	// Permissions are what the role holds, in the catalog's order: every
	// permission of its scope, for a built-in role.
	Permissions []string  `json:"permissions"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

// rolePath returns the path of the page of the role with id.
func rolePath(id string) string {
	return rolesPath + "/" + url.PathEscape(id)
}

// path and deletePath return the paths of the role's page and of the form
// that deletes it.
func (r apiRole) path() string       { return rolePath(r.ID) }
func (r apiRole) deletePath() string { return r.path() + "/delete" }

// builtin reports whether the role is admin or owner, which can't change.
func (r apiRole) builtin() bool { return r.Kind == kindBuiltin }

// summary says what the role is: "A default project role, with 12
// permissions."
func (r apiRole) summary() string {
	return sentence("a " + strings.ToLower(kindLabel(r.Kind)) + " " + strings.ToLower(scopeLabel(r.Scope)) +
		" role, with " + plural(len(r.Permissions), "permission", "permissions"))
}

// apiPermission is a permission of the catalog, as GET /permissions returns
// it.
type apiPermission struct {
	// Name is the permission's, such as servers.read: its group, then
	// what it allows.
	Name        string `json:"name"`
	Scope       string `json:"scope"`
	Description string `json:"description"`
	// Sensitive permissions are root-equivalent or destructive, and
	// restricted ones only the built-in admin role holds (DESIGN §7.1).
	Sensitive  bool `json:"sensitive"`
	Restricted bool `json:"restricted"`
}

// roleRequest is the body of POST /roles, and of PUT /roles/{id}, which
// takes no scope: it can't change. Permissions is never nil, since the API
// wants a list, even an empty one.
type roleRequest struct {
	Name        string   `json:"name"`
	Description string   `json:"description"`
	Scope       string   `json:"scope,omitempty"`
	Permissions []string `json:"permissions"`
}

// roles returns the roles, of both scopes, in the order that they were
// created.
func (c *apiClient) roles() ([]apiRole, error) {
	return listAll[apiRole](c, "/roles")
}

// role returns the role with id. One that doesn't exist is a 404
// role_not_found.
func (c *apiClient) role(id string) (apiRole, error) {
	var r apiRole
	err := c.call(http.MethodGet, "/roles/"+url.PathEscape(id), nil, &r)
	return r, err
}

// permissions returns the catalog of permissions, of both scopes, in its
// order. The API returns it in one page, to any signed-in user.
func (c *apiClient) permissions() ([]apiPermission, error) {
	var page apiPage[apiPermission]
	err := c.call(http.MethodGet, "/permissions", nil, &page)
	return page.Items, err
}

// createRole creates a role.
func (c *apiClient) createRole(in roleRequest) (apiRole, error) {
	var r apiRole
	err := c.call(http.MethodPost, "/roles", in, &r)
	return r, err
}

// replaceRole replaces the name, the description and the permissions of
// the role with id.
func (c *apiClient) replaceRole(id string, in roleRequest) error {
	return c.call(http.MethodPut, "/roles/"+url.PathEscape(id), in, nil)
}

// deleteRole deletes the role with id, which nothing may grant.
func (c *apiClient) deleteRole(id string) error {
	return c.call(http.MethodDelete, "/roles/"+url.PathEscape(id), nil, nil)
}

// scopeLabel names a scope, such as platform: "Platform".
func scopeLabel(scope string) string {
	switch scope {
	case scopePlatform:
		return "Platform"
	case scopeProject:
		return "Project"
	}
	return scope
}

// kindLabel names a kind of role, as the pages call it: a seeded role is a
// default one.
func kindLabel(kind string) string {
	switch kind {
	case kindBuiltin:
		return "Built-in"
	case kindSeeded:
		return "Default"
	case kindCustom:
		return "Custom"
	}
	return kind
}

// kindHint says what a kind of role means, under its type.
func kindHint(kind string) string {
	switch kind {
	case kindBuiltin:
		return "It comes with the master and holds every permission of its scope, new ones too."
	case kindSeeded:
		return "The master created it at its first startup, and admins may change or delete it."
	case kindCustom:
		return "An admin created it."
	}
	return ""
}

// permissionGroup is the permissions of a group of the catalog, whose
// names start with the same word, such as servers.
type permissionGroup struct {
	label       string
	permissions []permissionItem
}

// permissionItem is a permission on a role's page: a checkbox in its form,
// which is checked if the role holds the permission, or a permission that
// the role holds, in the role's view.
type permissionItem struct {
	apiPermission
	held bool
}

// field returns the permission's checkbox, whose hint is its description.
func (p permissionItem) field() checkField {
	return checkField{
		id: "permission-" + strings.ReplaceAll(p.Name, ".", "-"), name: "permissions", value: p.Name,
		checked: p.held, hint: p.Description,
	}
}

// restrictedHint is the hint of a restricted permission, which the form
// shows without a checkbox.
func (p permissionItem) restrictedHint() string {
	return p.Description + " Only the built-in admin role holds it."
}

// groupLabels are the labels of the groups whose names, the start of their
// permissions' names, don't make one as they are.
var groupLabels = map[string]string{
	"audit":    "Audit log",
	"ssh_keys": "SSH keys",
}

// groupLabel returns the label of the group of permissions named name, the
// start of their names: "Playbook runs" for playbook_runs.
func groupLabel(name string) string {
	if label, ok := groupLabels[name]; ok {
		return label
	}
	return upperFirst(strings.ReplaceAll(name, "_", " "))
}

// upperFirst returns s with its first letter in upper case.
func upperFirst(s string) string {
	r, size := utf8.DecodeRuneInString(s)
	return string(unicode.ToUpper(r)) + s[size:]
}

// groupPermissions returns the permissions of catalog that have scope, in
// their groups, in the catalog's order, with those of held marked held.
// When onlyHeld is set, it leaves out the others, and the groups left
// empty.
func groupPermissions(catalog []apiPermission, scope string, held []string, onlyHeld bool) []permissionGroup {
	var groups []permissionGroup
	index := map[string]int{}
	for _, p := range catalog {
		isHeld := slices.Contains(held, p.Name)
		if p.Scope != scope || onlyHeld && !isHeld {
			continue
		}
		name, _, _ := strings.Cut(p.Name, ".")
		i, ok := index[name]
		if !ok {
			i = len(groups)
			index[name] = i
			groups = append(groups, permissionGroup{label: groupLabel(name)})
		}
		groups[i].permissions = append(groups[i].permissions, permissionItem{apiPermission: p, held: isHeld})
	}
	return groups
}

// roleListView is the list of roles, with Create role for those who may
// create one.
type roleListView struct {
	roles     []apiRole
	canManage bool
}

// roleForm is the form of a role: Create role's, and a role's page's, for
// those who may change it.
type roleForm struct {
	// action is the path that the form posts to: its page's, with the
	// scope of the role that Create role creates.
	action string
	// scope is the role's, which Create role's switch chooses, and which
	// can't change once the role exists. kind is the role's, or "" for
	// Create role's form.
	scope, kind       string
	name, description formField
	// groups are the permissions of the scope, with those that the role
	// holds checked.
	groups []permissionGroup
	// permissionsErr says what's wrong with the permissions, or is "".
	permissionsErr string
	// failed is what the form's post failed with, or nil.
	failed *alert
}

func newRoleForm(action, scope, name, description string, catalog []apiPermission, held []string) roleForm {
	return roleForm{
		action: action,
		scope:  scope,
		name: formField{
			id: "name", name: "name", label: "Name", kind: "text", value: name, autocomplete: "off",
			hint: "2 to 63 lowercase letters, digits and hyphens, starting with a letter, such as deployer.", required: true,
		},
		description: formField{
			id: "description", name: "description", label: "Description", value: description,
			hint: "Optional. Up to 1,000 characters.",
		},
		groups: groupPermissions(catalog, scope, held, false),
	}
}

// The ids of the hint and of the error of the permissions, which their
// fieldset's aria-describedby names.
const (
	permissionsHintID = "permissions-hint"
	permissionsErrID  = "permissions-error"
)

// permissionsDescribedBy returns the id of what describes the permissions:
// their error, or else their hint.
func (f roleForm) permissionsDescribedBy() string {
	if f.permissionsErr != "" {
		return permissionsErrID
	}
	return permissionsHintID
}

// permissionsHint is the hint of the permissions, which says what a
// sensitive permission is, where the scope has any.
func (f roleForm) permissionsHint() string {
	if f.scope == scopePlatform {
		return "What the role allows on the whole platform."
	}
	return "What the role allows in the project that it's granted in. " +
		"Sensitive permissions are root-equivalent or destructive: no other permission implies them, and their denials are audited."
}

// switchLink is a link of a content switch of links (docs/GUIDE.md), such
// as Create role's scope, which loads the form of its scope. The link of
// the page that the browser is on is current.
type switchLink struct {
	label, href string
	current     bool
}

// scopeHint is the hint of Create role's scope switch.
const scopeHint = "A project role is granted in one project; a platform role on the whole platform. " +
	"The scope can't change once the role exists. Switching it clears the form."

// scopeChoices returns the links of the scope switch of f, Create role's
// form.
func (f roleForm) scopeChoices() []switchLink {
	choices := make([]switchLink, 0, 2)
	for _, scope := range []string{scopeProject, scopePlatform} {
		choices = append(choices, switchLink{label: scopeLabel(scope), href: newRolePath(scope), current: scope == f.scope})
	}
	return choices
}

// newRolePath returns the path of Create role's form for a role of scope.
func newRolePath(scope string) string {
	return rolesPath + "/new?" + url.Values{"scope": {scope}}.Encode()
}

// newRoleScope returns the scope that Create role's ?scope= names: project,
// unless it's platform.
func newRoleScope(r *http.Request) string {
	if r.URL.Query().Get("scope") == scopePlatform {
		return scopePlatform
	}
	return scopeProject
}

// defaultPermissions are what a new role of scope holds until the form says
// otherwise: project.read, which every project role holds, for a project
// role.
func defaultPermissions(scope string) []string {
	if scope == scopeProject {
		return []string{"project.read"}
	}
	return nil
}

// roleView is a role's page: its form, for those who may change it, or else
// what it is and holds.
type roleView struct {
	role apiRole
	// form is the role's form, or nil for those who may only see it, and
	// for a built-in role.
	form *roleForm
	// held are the permissions that the role holds, by group, which the
	// page shows without a form, and total is the number of permissions
	// of its scope.
	held  []permissionGroup
	total int
}

// intro is the line under the role's name.
func (v roleView) intro() string {
	switch {
	case v.form != nil:
		return "Changes apply at once to everyone who holds the role."
	case v.role.builtin():
		return "A built-in role can't be changed or deleted."
	}
	return "Changing roles requires the permission roles.manage, which only the admin role holds."
}

// heldSummary says how many of the permissions of its scope the role holds.
func (v roleView) heldSummary() string {
	n := len(v.role.Permissions)
	scope := strings.ToLower(scopeLabel(v.role.Scope))
	if n == v.total {
		return "It holds all " + strconv.Itoa(n) + " " + scope + " permissions."
	}
	return "It holds " + strconv.Itoa(n) + " of the " + strconv.Itoa(v.total) + " " + scope + " permissions."
}

// roleDeleteView is the form that deletes a role, and what its post failed
// with.
type roleDeleteView struct {
	role   apiRole
	failed *alert
}

// maxRoleDescription is the most characters that a role's description may
// have.
const maxRoleDescription = 1000

// roleFailed returns the notice above f, a role's form whose post failed
// with err, titled title, and the status to answer with. It puts the
// errors of the form's fields under them: a name that's taken, a project
// role without project.read, and the errors of the API's validation
// (placeErrors). The API's other refusals, which the form can't cause but
// a stale one can, such as a permission that left the catalog, get a
// notice that says why, and any other error formFailed's.
func (s *server) roleFailed(w http.ResponseWriter, r *http.Request, err error, title string, f *roleForm) (*alert, int) {
	switch {
	case hasCode(err, "role_name_taken"):
		f.name.err = fieldError(f.name.label, "is taken")
		return &alert{kind: noticeError, title: title, message: fixBelow(1)}, http.StatusConflict
	case hasCode(err, "project_read_required"):
		f.permissionsErr = "A project role must hold project.read."
		return &alert{kind: noticeError, title: title, message: fixBelow(1)}, http.StatusUnprocessableEntity
	}
	if errs, others, ok := validationErrors(err); ok && len(others) == 0 && len(errs) > 0 && f.placeErrors(errs) {
		return &alert{kind: noticeError, title: title, message: fixBelow(len(errs))}, http.StatusUnprocessableEntity
	}
	if e, ok := asAPIError(err); ok && (e.status == http.StatusConflict || e.status == http.StatusUnprocessableEntity) {
		return &alert{kind: noticeError, title: title, message: sentence(e.detail)}, e.status
	}
	return s.formFailed(w, r, err, title)
}

// placeErrors puts errs, the errors of the API's validation of f's post, by
// field, under f's fields, and reports whether it did: if one is of a field
// that f hasn't, it changes nothing. The messages of the API's schema are
// its own, such as "expected string to match pattern …", so the form says
// what the field takes instead: the name's, its pattern, the description's,
// its length, unless it's another error, which the API says well, and the
// permissions', that there are none, since the form posts each once.
func (f *roleForm) placeErrors(errs map[string]string) bool {
	for name := range errs {
		if name != "name" && name != "description" && name != "permissions" {
			return false
		}
	}
	for name, msg := range errs {
		switch name {
		case "name":
			f.name.err = "Name must be 2 to 63 lowercase letters, digits and hyphens, starting with a letter."
		case "description":
			f.description.err = fieldError(f.description.label, msg)
			if utf8.RuneCountInString(f.description.value) > maxRoleDescription {
				f.description.err = "Description must be at most 1,000 characters."
			}
		default:
			f.permissionsErr = "Choose at least one permission."
		}
	}
	return true
}

// roleInUse returns the message of the notice of a role that the API won't
// delete, err, a 409 role_in_use, from its errors, which count what still
// grants the role. It's the problem's detail should they be missing.
func roleInUse(err error) string {
	e, _ := asAPIError(err)
	counts := map[string]int{}
	for _, f := range e.fields {
		n, convErr := strconv.Atoi(f.Message)
		if convErr != nil {
			return sentence(e.detail)
		}
		counts[f.Location] = n
	}
	var holders []string
	if n := counts["platform_bindings"]; n > 0 {
		holders = append(holders, plural(n, "user", "users")+" on the platform")
	}
	if n := counts["project_bindings"]; n > 0 {
		holders = append(holders, plural(n, "project member", "project members"))
	}
	var says, todo []string
	if len(holders) > 0 {
		says = append(says, "it's held by "+strings.Join(holders, " and by "))
		todo = append(todo, "remove it from them")
	}
	switch invites := counts["pending_invites"]; {
	case invites == 1:
		says = append(says, "1 pending invite gives it")
		todo = append(todo, "revoke the invite")
	case invites > 1:
		says = append(says, strconv.Itoa(invites)+" pending invites give it")
		todo = append(todo, "revoke the invites")
	}
	if len(says) == 0 {
		return sentence(e.detail)
	}
	return sentence(strings.Join(says, ", and ")) + " " + sentence(strings.Join(todo, " and ")+" first")
}

// plural returns n with the noun that fits it: "1 user", "2 users".
func plural(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return strconv.Itoa(n) + " " + many
}

// roleList serves GET /admin/roles: the roles, of both scopes, with Create
// role for those who may create one.
func (s *server) roleList(w http.ResponseWriter, r *http.Request, v *viewer) {
	if !v.perms.can("roles.read") {
		s.notAllowed(w, r, v, rolesNotAllowed)
		return
	}
	roles, err := v.api.roles()
	if err != nil {
		s.failPage(w, r, v, err)
		return
	}
	s.render(w, r, http.StatusOK, roleListPage(s.newPage(r, v, "Roles"), roleListView{roles: roles, canManage: v.perms.can("roles.manage")}))
}

// newRole serves GET /admin/roles/new: the form that creates a role of the
// scope that ?scope= names, project unless it's platform.
func (s *server) newRole(w http.ResponseWriter, r *http.Request, v *viewer) {
	if !v.perms.can("roles.manage") {
		s.notAllowed(w, r, v, createRoleNotAllowed)
		return
	}
	catalog, err := v.api.permissions()
	if err != nil {
		s.failPage(w, r, v, err)
		return
	}
	scope := newRoleScope(r)
	f := newRoleForm(newRolePath(scope), scope, "", "", catalog, defaultPermissions(scope))
	s.render(w, r, http.StatusOK, newRolePage(s.newPage(r, v, "Create role"), f))
}

// createRole serves POST /admin/roles/new: it creates a role of the scope
// that ?scope= names, and sends the browser to its page.
func (s *server) createRole(w http.ResponseWriter, r *http.Request, v *viewer) {
	form, ok := readForm(w, r)
	if !ok {
		return
	}
	catalog, err := v.api.permissions()
	if err != nil {
		s.failPage(w, r, v, err)
		return
	}
	scope := newRoleScope(r)
	perms := postedPermissions(form)
	f := newRoleForm(newRolePath(scope), scope, form.Get("name"), lineFeeds(form.Get("description")), catalog, perms)
	role, err := v.api.createRole(roleRequest{Name: f.name.value, Description: f.description.value, Scope: scope, Permissions: perms})
	switch {
	case err == nil:
		s.setFlash(w, alert{kind: noticeSuccess, title: "Role created."})
		http.Redirect(w, r, role.path(), http.StatusSeeOther) //nolint:gosec // G710: rolePath escapes the ID, so the path stays below /admin/roles/ on this site.
		return
	case isUnauthenticated(err):
		s.toSignIn(w, r, true)
		return
	case refused(err):
		s.failPage(w, r, v, err)
		return
	}
	var status int
	f.failed, status = s.roleFailed(w, r, err, "Role not created.", &f)
	s.render(w, r, status, newRolePage(s.newPage(r, v, "Create role"), f))
}

// postedPermissions returns the permissions that a role's form posted, each
// once, in its order, which is the catalog's: an empty list, never nil, for
// none, as the API wants a list.
func postedPermissions(form url.Values) []string {
	perms := []string{}
	for _, p := range form["permissions"] {
		if !slices.Contains(perms, p) {
			perms = append(perms, p)
		}
	}
	return perms
}

// loadRole returns the role whose ID the path has, with the catalog of
// permissions, for a role's page or form. Should either fail, it answers
// with failPage, and ok is false.
func (s *server) loadRole(w http.ResponseWriter, r *http.Request, v *viewer) (role apiRole, catalog []apiPermission, ok bool) {
	role, err := v.api.role(r.PathValue("id"))
	if err == nil {
		catalog, err = v.api.permissions()
	}
	if err != nil {
		s.failPage(w, r, v, err)
		return apiRole{}, nil, false
	}
	return role, catalog, true
}

// newRoleView returns the page of role, for v: its form, if v may change
// it, or else what it holds.
func newRoleView(v *viewer, role apiRole, catalog []apiPermission) roleView {
	if v.perms.can("roles.manage") && !role.builtin() {
		f := newRoleForm(role.path(), role.Scope, role.Name, role.Description, catalog, role.Permissions)
		f.kind = role.Kind
		return roleView{role: role, form: &f}
	}
	rv := roleView{role: role, held: groupPermissions(catalog, role.Scope, role.Permissions, true)}
	for _, p := range catalog {
		if p.Scope == role.Scope {
			rv.total++
		}
	}
	return rv
}

// showRole serves GET /admin/roles/{id}: the role's form, for those who may
// change it, or else what it is and holds.
func (s *server) showRole(w http.ResponseWriter, r *http.Request, v *viewer) {
	if !v.perms.can("roles.read") {
		s.notAllowed(w, r, v, rolesNotAllowed)
		return
	}
	role, catalog, ok := s.loadRole(w, r, v)
	if !ok {
		return
	}
	s.render(w, r, http.StatusOK, rolePage(s.newPage(r, v, role.Name), newRoleView(v, role, catalog)))
}

// updateRole serves POST /admin/roles/{id}: it replaces the role's name,
// description and permissions.
func (s *server) updateRole(w http.ResponseWriter, r *http.Request, v *viewer) {
	form, ok := readForm(w, r)
	if !ok {
		return
	}
	role, catalog, ok := s.loadRole(w, r, v)
	if !ok {
		return
	}
	if role.builtin() {
		s.notAllowed(w, r, v, builtinRoleNotAllowed)
		return
	}
	perms := postedPermissions(form)
	f := newRoleForm(role.path(), role.Scope, form.Get("name"), lineFeeds(form.Get("description")), catalog, perms)
	f.kind = role.Kind
	err := v.api.replaceRole(role.ID, roleRequest{Name: f.name.value, Description: f.description.value, Permissions: perms})
	switch {
	case err == nil:
		s.setFlash(w, alert{kind: noticeSuccess, title: "Role saved."})
		http.Redirect(w, r, role.path(), http.StatusSeeOther) //nolint:gosec // G710: rolePath escapes the ID, so the path stays below /admin/roles/ on this site.
		return
	case isUnauthenticated(err):
		s.toSignIn(w, r, true)
		return
	case refused(err):
		s.failPage(w, r, v, err)
		return
	}
	var status int
	f.failed, status = s.roleFailed(w, r, err, "Role not saved.", &f)
	s.render(w, r, status, rolePage(s.newPage(r, v, role.Name), roleView{role: role, form: &f}))
}

// deleteRoleForm serves GET /admin/roles/{id}/delete: the form that deletes
// the role.
func (s *server) deleteRoleForm(w http.ResponseWriter, r *http.Request, v *viewer) {
	if !v.perms.can("roles.manage") {
		s.notAllowed(w, r, v, deleteRoleNotAllowed)
		return
	}
	role, err := v.api.role(r.PathValue("id"))
	switch {
	case err != nil:
		s.failPage(w, r, v, err)
	case role.builtin():
		s.notAllowed(w, r, v, builtinRoleNotAllowed)
	default:
		s.render(w, r, http.StatusOK, deleteRolePage(s.newPage(r, v, "Delete role"), roleDeleteView{role: role}))
	}
}

// deleteRole serves POST /admin/roles/{id}/delete: it deletes the role, and
// sends the browser to the list of roles. A role that a user holds, or that
// a pending invite gives, stays, with a 409 that says what grants it.
func (s *server) deleteRole(w http.ResponseWriter, r *http.Request, v *viewer) {
	if _, ok := readForm(w, r); !ok {
		return
	}
	role, err := v.api.role(r.PathValue("id"))
	if err != nil {
		s.failPage(w, r, v, err)
		return
	}
	if role.builtin() {
		s.notAllowed(w, r, v, builtinRoleNotAllowed)
		return
	}
	dv := roleDeleteView{role: role}
	err = v.api.deleteRole(role.ID)
	status := http.StatusConflict
	switch {
	case err == nil:
		s.setFlash(w, alert{kind: noticeSuccess, title: "Role deleted."})
		http.Redirect(w, r, rolesPath, http.StatusSeeOther)
		return
	case isUnauthenticated(err):
		s.toSignIn(w, r, true)
		return
	case refused(err):
		s.failPage(w, r, v, err)
		return
	case hasCode(err, "role_in_use"):
		dv.failed = &alert{kind: noticeError, title: "Role not deleted.", message: roleInUse(err)}
	case statusOf(err) == http.StatusConflict:
		e, _ := asAPIError(err)
		dv.failed = &alert{kind: noticeError, title: "Role not deleted.", message: sentence(e.detail)}
	default:
		dv.failed, status = s.formFailed(w, r, err, "Role not deleted.")
	}
	s.render(w, r, status, deleteRolePage(s.newPage(r, v, "Delete role"), dv))
}
