package web

import (
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
)

// usersPath is the path of the list of users, below which are the users'
// pages.
const usersPath = "/admin/users"

// The messages of the 403 pages of the users' pages, which say what each
// takes.
const (
	usersNotAllowed       = "Seeing the users requires the permission users.read."
	manageUsersNotAllowed = "Changing a user, or removing them, requires the permission users.manage."
)

// userStatuses are the statuses that the list of users filters by, in the
// order of its switch.
var userStatuses = []string{userActive, userDisabled, userRemoved}

// maxPlatformRoles is the most platform roles that a user may hold.
const maxPlatformRoles = 100

// apiManagedUser is a user, as user administration shows one: an item of
// GET /users, or GET /users/{id}, which has their projects too.
type apiManagedUser struct {
	ID          string `json:"id"`
	Email       string `json:"email"`
	DisplayName string `json:"display_name"`
	// Status is active, disabled or removed.
	Status string `json:"status"`
	// HasPassword says that the user has a password: only the admin that
	// setup created does, and the others sign in with links.
	HasPassword bool `json:"has_password"`
	// MFAEnabled says that the user has MFA on (LATER-05).
	MFAEnabled bool      `json:"mfa_enabled"`
	CreatedAt  time.Time `json:"created_at"`
	// LastSignInAt is nil before the user's first sign-in.
	LastSignInAt *time.Time `json:"last_sign_in_at"`
	// PlatformRoles are the platform roles that the user holds, sorted by
	// name.
	PlatformRoles []memberRole `json:"platform_roles"`
	// Projects are the projects in which the user holds roles, and which
	// the viewer sees, sorted by name. Only GET /users/{id} has them.
	Projects []userProject `json:"projects"`
	// Notes are the notes that reference it, which its get shows (NOTE-03).
	Notes []apiLinkedNote `json:"notes"`
}

// userProject is a project in which a user holds roles, with those roles,
// sorted by name.
type userProject struct {
	ProjectID   string       `json:"project_id"`
	ProjectName string       `json:"project_name"`
	Roles       []memberRole `json:"roles"`
}

// userUpdate is the body of PATCH /users/{id}: the fields that are set
// change. DisplayName is a pointer, so that an empty name is sent, and the
// API says what's wrong with it.
type userUpdate struct {
	Status      string  `json:"status,omitempty"`
	DisplayName *string `json:"display_name,omitempty"`
}

// platformRolesRequest is the body of PUT /users/{id}/platform-roles.
// RoleIDs is never nil, since the API wants a list: an empty one takes
// every platform role away.
type platformRolesRequest struct {
	RoleIDs []string `json:"role_ids"`
}

// userPath returns the path of the page of the user with id.
func userPath(id string) string {
	return usersPath + "/" + url.PathEscape(id)
}

// userListPath returns the path of the list of the users with status, or
// of every user for "".
func userListPath(status string) string {
	if status == "" {
		return usersPath
	}
	return usersPath + "?" + url.Values{"status": {status}}.Encode()
}

// apiUserPath returns the path, in the API, of the user with id.
func apiUserPath(id string) string {
	return "/users/" + url.PathEscape(id)
}

// users returns the users with status, or every user for "", removed ones
// included, in the order of their IDs, with their platform roles.
func (c *apiClient) users(status string) ([]apiManagedUser, error) {
	path := "/users"
	if status != "" {
		path += "?" + url.Values{"status": {status}}.Encode()
	}
	return listAll[apiManagedUser](c, path)
}

// user returns the user with id, removed or not, with their platform roles,
// and their roles in the projects that the signed-in user sees.
func (c *apiClient) user(id string) (apiManagedUser, error) {
	var u apiManagedUser
	err := c.call(http.MethodGet, apiUserPath(id), nil, &u)
	return u, err
}

// updateUser changes the display name or the status of the user with id,
// as upd says. Disabling them revokes their sessions.
func (c *apiClient) updateUser(id string, upd userUpdate) error {
	return c.call(http.MethodPatch, apiUserPath(id), upd, nil)
}

// setPlatformRoles makes the platform roles with ids the only ones that the
// user with id holds: up to 100, or none.
func (c *apiClient) setPlatformRoles(id string, ids []string) error {
	return c.call(http.MethodPut, apiUserPath(id)+"/platform-roles", platformRolesRequest{RoleIDs: ids}, nil)
}

// revokeUserSessions revokes every session of the user with id: the
// signed-in user's own too, when they're the user.
func (c *apiClient) revokeUserSessions(id string) error {
	return c.call(http.MethodDelete, apiUserPath(id)+"/sessions", nil, nil)
}

// removeUser removes the user with id for good: their roles, sessions and
// sign-in links go, and their email address is free for a new invite.
func (c *apiClient) removeUser(id string) error {
	return c.call(http.MethodDelete, apiUserPath(id), nil, nil)
}

// name returns what the pages call the user: their display name, or their
// email address if they have none.
func (u apiManagedUser) name() string {
	if u.DisplayName != "" {
		return u.DisplayName
	}
	return u.Email
}

// emailHint returns the user's email address, which a page shows under
// their name, or "" when their name is their email address.
func (u apiManagedUser) emailHint() string {
	if u.DisplayName == "" {
		return ""
	}
	return u.Email
}

// path, platformRolesPath, signOutPath and removePath return the paths of
// the user's page, and of the forms that set their platform roles, sign
// them out everywhere and remove them. The page's own forms, the display
// name and the status, post to path.
func (u apiManagedUser) path() string              { return userPath(u.ID) }
func (u apiManagedUser) platformRolesPath() string { return u.path() + "/platform-roles" }
func (u apiManagedUser) signOutPath() string       { return u.path() + "/sessions/revoke" }
func (u apiManagedUser) removePath() string        { return u.path() + "/remove" }

// roleIDs returns the IDs of the user's platform roles.
func (u apiManagedUser) roleIDs() []string {
	ids := make([]string, 0, len(u.PlatformRoles))
	for _, r := range u.PlatformRoles {
		ids = append(ids, r.ID)
	}
	return ids
}

// roleList returns the names of the user's platform roles, as a page lists
// them: "admin, project-creator", or "—" for none.
func (u apiManagedUser) roleList() string {
	names := make([]string, 0, len(u.PlatformRoles))
	for _, r := range u.PlatformRoles {
		names = append(names, r.Name)
	}
	return orDash(strings.Join(names, ", "))
}

// projectList returns the names of the projects in which the user holds
// roles, as a page lists them, or "—" for none.
func (u apiManagedUser) projectList() string {
	names := make([]string, 0, len(u.Projects))
	for _, p := range u.Projects {
		names = append(names, p.ProjectName)
	}
	return orDash(strings.Join(names, ", "))
}

// lastSignIn returns when the user last signed in, or the zero time, which
// shows as "—", if they never have.
func (u apiManagedUser) lastSignIn() time.Time {
	if u.LastSignInAt == nil {
		return time.Time{}
	}
	return *u.LastSignInAt
}

// signInMethods says how the user signs in: with links by email, which any
// active user may request, and with a password, for the one who has one;
// or "—" for a removed user, who can't sign in.
func (u apiManagedUser) signInMethods() string {
	switch {
	case u.Status == userRemoved:
		return "—"
	case u.HasPassword:
		return "Password or sign-in link"
	}
	return "Sign-in link"
}

// signInMethods says how the page's user signs in, as theirs does, and
// through single sign-on, for one who's linked to a provider's account.
func (v userView) signInMethods() string {
	if len(v.ssoLinks) > 0 && v.user.Status != userRemoved {
		return v.user.signInMethods() + ", or single sign-on"
	}
	return v.user.signInMethods()
}

// userFilter returns the status that a list of users shows, from status,
// its ?status=: one of userStatuses, or "" for every user, as for any other
// value.
func userFilter(status string) string {
	if slices.Contains(userStatuses, status) {
		return status
	}
	return ""
}

// userListView is the list of users: those with status, or every user, for
// "".
type userListView struct {
	status string
	users  []apiManagedUser
	// viewerID is the viewer's user ID, whose row says You.
	viewerID string
	// canManage says that the viewer may change users, and canInvite that
	// they may invite them.
	canManage, canInvite bool
	// noEmail says that the master can't email an invite.
	noEmail bool
}

// intro is the line under the list's title.
func (v userListView) intro() string {
	const intro = "Everyone who has an account, removed users included, with their platform roles."
	if v.canManage {
		return intro + " Choose a user to see their roles in projects, or to change or remove them."
	}
	return intro + " Choose a user to see their roles in projects."
}

// statusLinks returns the links of the list's status switch: All, then
// each status.
func (v userListView) statusLinks() []switchLink {
	links := []switchLink{{label: "All", href: usersPath, current: v.status == ""}}
	for _, s := range userStatuses {
		links = append(links, switchLink{label: userStatusLabel(s), href: userListPath(s), current: s == v.status})
	}
	return links
}

// empty returns what the list says when it has no users. The viewer is an
// active user, so only the lists of disabled and removed users can be
// empty.
func (v userListView) empty() string {
	switch v.status {
	case userDisabled:
		return "No users are disabled."
	case userRemoved:
		return "No users have been removed."
	}
	return "No users."
}

// isViewer reports whether u is the viewer.
func (v userListView) isViewer(u apiManagedUser) bool { return u.ID == v.viewerID }

// The sections of a user's page whose forms post: what one failed with
// shows above its form.
const (
	userSectionProfile  = "profile"
	userSectionRoles    = "roles"
	userSectionStatus   = "status"
	userSectionSessions = "sessions"
	userSectionMFA      = "mfa"
)

// userView is a user's page: what the user is, and the projects in which
// they hold roles; then, for a viewer who may change them, the forms that
// do: their display name, their platform roles, signing them out
// everywhere, disabling or enabling them, and the link to the form that
// removes them.
type userView struct {
	user apiManagedUser
	// self says that the user is the viewer, who can't disable or remove
	// themselves, and viewerIsAdmin that the viewer is an admin, who sees
	// every project.
	self, viewerIsAdmin bool
	// canChange says that the page has the forms: the viewer holds
	// users.manage, and may change the user, who isn't removed.
	canChange bool
	// notice says why the user can't change, or is nil: they were
	// removed, or the viewer lacks permissions of their platform roles.
	notice *alert
	// displayName and roles are the forms' fields, when canChange is set.
	displayName formField
	roles       *roleChoices
	// failed is what a form's post failed with, or nil, and failedIn the
	// section of that form.
	failed   *alert
	failedIn string
	// notes are the notes about it (UI-41), or nil.
	notes *notesBoxView
	// tokens are the user's personal access tokens (UI-46), with Revoke
	// when canChange is set.
	tokens []tokenRow
	// ssoLinks are the user's accounts at OpenID Connect providers (UI-53),
	// with Unlink when canChange is set.
	ssoLinks []userSSOLink
}

// newUserView returns the page of u for v, whose forms offer roles, the
// platform roles, with those whose IDs are in chosen checked.
func newUserView(v *viewer, u apiManagedUser, roles []apiRole, chosen []string) userView {
	uv := userView{user: u, self: u.ID == v.user.ID, viewerIsAdmin: v.perms.IsAdmin}
	if u.Status == userRemoved {
		removed := removedUserNotice
		uv.notice = &removed
		return uv
	}
	if !v.perms.can("users.manage") {
		return uv
	}
	if denied := deniedRoles(v.perms, u, roles); len(denied) > 0 {
		uv.notice = deniedNotice(denied)
		return uv
	}
	uv.canChange = true
	uv.displayName = formField{
		id: "display-name", name: "display_name", label: "Display name", kind: "text", value: u.DisplayName,
		autocomplete: "off", hint: "The name that people see, up to 100 characters.", required: true,
	}
	rc := newRoleChoices(roles, chosen, uv.rolesHint())
	uv.roles = &rc
	return uv
}

// removedUserNotice says what a removed user is.
var removedUserNotice = alert{
	kind: noticeInfo, title: "The user was removed.",
	message: "A removed user can't sign in, and holds no roles. Their email address is free for a new invite, which makes a new user.",
}

// removeUserIntro says what removing a user does, on their page and on the
// form that removes them.
const removeUserIntro = "Removing the user signs them out everywhere, and takes away their roles, on the platform and in every project. It can't be undone: they can't sign in again, but their email address is free for a new invite."

// deniedRoles returns the names of u's platform roles of which perms lack
// some permissions, so that the viewer may not change u, as the API's
// escalation rule says (DESIGN §7.3): only an admin changes an admin.
// roles are the platform roles, with their permissions; a role of u's that
// isn't among them, as one deleted since, is left to the API.
func deniedRoles(perms myPermissions, u apiManagedUser, roles []apiRole) []string {
	var denied []string
	for _, held := range u.PlatformRoles {
		i := slices.IndexFunc(roles, func(r apiRole) bool { return r.ID == held.ID })
		if i >= 0 && slices.ContainsFunc(roles[i].Permissions, func(p string) bool { return !perms.can(p) }) {
			denied = append(denied, held.Name)
		}
	}
	return denied
}

// deniedNotice says why the viewer may not change a user who holds the
// platform roles denied, of which they lack some permissions.
func deniedNotice(denied []string) *alert {
	roles := "role " + denied[0]
	if len(denied) > 1 {
		roles = "roles " + andList(denied)
	}
	return &alert{
		kind: noticeInfo, title: "You can't change this user.",
		message: "Changing a user requires every permission of their platform roles, and you lack some of those of the " + roles + ".",
	}
}

// selfNote is the line under the title of the viewer's own page, when they
// may change users: why it has no way to disable or remove them.
func (v userView) selfNote() string {
	if v.self && v.canChange {
		return "This is you. You can't disable or remove yourself: another user who may change you can."
	}
	return ""
}

// rolesHint is the hint of the user's platform roles.
func (v userView) rolesHint() string {
	if v.self {
		return "What you may do on the platform, besides your roles in projects, is what these roles allow. Changes apply from your next request."
	}
	return "What the user may do on the platform, besides their roles in projects, is what these roles allow. Changes apply from their next request."
}

// projectsIntro is the line above the user's projects: which they are, or
// that there are none. A viewer who isn't an admin sees only the projects
// that they see themselves.
func (v userView) projectsIntro() string {
	switch {
	case len(v.user.Projects) > 0 && v.viewerIsAdmin:
		return "The projects in which the user holds roles."
	case len(v.user.Projects) > 0:
		return "The projects in which the user holds roles, of those that you see."
	case v.viewerIsAdmin:
		return "The user holds no role in a project."
	}
	return "The user holds no role in a project that you see."
}

// failedAt returns what the post of the form of section failed with, or
// nil.
func (v userView) failedAt(section string) *alert {
	if v.failedIn == section {
		return v.failed
	}
	return nil
}

// strayFailure returns what a post failed with when the page doesn't have
// the form that posted it, since the user changed meanwhile, which the
// page then shows at its top; or nil.
func (v userView) strayFailure() *alert {
	switch {
	case v.failed == nil:
		return nil
	case !v.canChange,
		v.failedIn == userSectionSessions && v.user.Status != userActive,
		v.failedIn == userSectionStatus && v.self:
		return v.failed
	}
	return nil
}

// statusTitle is the title of the user's status section, and of its
// button: Disable user, or Enable user for a disabled user.
func (v userView) statusTitle() string {
	if v.user.Status == userDisabled {
		return "Enable user"
	}
	return "Disable user"
}

// statusIntro says what the status section's button does.
func (v userView) statusIntro() string {
	if v.user.Status == userDisabled {
		return "Enabling the user lets them sign in again. Their roles are as they were, but the sign-in links that they had don't work any more."
	}
	return "Disabling the user signs them out everywhere, and keeps them from signing in until they're enabled again. Their roles stay."
}

// nextStatus is the status that the status section's button posts.
func (v userView) nextStatus() string {
	if v.user.Status == userDisabled {
		return userActive
	}
	return userDisabled
}

// signOutIntro says what signing the user out everywhere does.
func (v userView) signOutIntro() string {
	if v.self {
		return "Signing out everywhere ends every session of yours, this browser's included: you sign in again after it."
	}
	return "Signing the user out ends every session of theirs, in each browser and client. They can still sign in again."
}

// removeUserView is the form that removes a user, once their email address
// is typed, with what was typed, and what the post failed with; or, for a
// user who can't be removed, why, in place of the form.
type removeUserView struct {
	user    apiManagedUser
	confirm formField
	// viewerIsAdmin says that the viewer sees every project, and so every
	// project of the user's.
	viewerIsAdmin bool
	// blocked says why the viewer may not remove the user, or is nil.
	blocked *alert
	failed  *alert
}

// newRemoveUserView returns the form that removes u for v, with confirm,
// what was typed for the user's email address.
func newRemoveUserView(v *viewer, u apiManagedUser, confirm string) removeUserView {
	return removeUserView{
		user: u, viewerIsAdmin: v.perms.IsAdmin,
		confirm: formField{
			id: "confirm", name: "confirm", label: "Type “" + u.Email + "” to confirm", kind: "text",
			value: confirm, autocomplete: "off", required: true,
		},
	}
}

// projectsHint is the hint of the user's projects, for a viewer who sees
// only some of them, or "".
func (v removeUserView) projectsHint() string {
	if v.viewerIsAdmin {
		return ""
	}
	return "Only the projects that you see."
}

// userProblems are the codes of the 403s and 404s of the changes to a user
// that their forms answer with a notice: they're about what the form chose,
// rather than about whether the viewer may use it.
var userProblems = []string{"escalation_denied", "role_not_found"}

// isUserProblem reports whether err is one of userProblems.
func isUserProblem(err error) bool {
	e, ok := asAPIError(err)
	return ok && slices.Contains(userProblems, e.code)
}

// userFailed returns the notice, titled title, above the form of a user's
// page, whose post failed with err, and the status to answer with; doing
// says what the form does to the roles that escalation_denied names, such
// as "Granting or revoking". Roles that no longer exist, or that aren't
// platform roles, get a notice that says so; projects that would be left
// without an owner, one that names them, as u's projects do; the API's
// other refusals, such as the last admin, one with the API's detail; and
// any other error, with the errors of fields, formFailed's.
func (s *server) userFailed(w http.ResponseWriter, r *http.Request, err error, title, doing string, u apiManagedUser, fields ...*formField) (*alert, int) {
	e, ok := asAPIError(err)
	switch {
	case !ok:
	case e.code == "escalation_denied":
		return &alert{kind: noticeError, title: title, message: escalationDenied(e, doing)}, e.status
	case e.code == "role_not_found":
		return &alert{kind: noticeError, title: title, message: "A role that you chose no longer exists. Choose from the roles below and try again."}, e.status
	case e.code == "role_scope_mismatch":
		return &alert{kind: noticeError, title: title, message: "A role that you chose isn't a platform role. Choose from the roles below and try again."}, e.status
	case e.code == "last_owner":
		return &alert{kind: noticeError, title: title, message: lastOwner(e, u)}, e.status
	case e.status == http.StatusConflict:
		return &alert{kind: noticeError, title: title, message: sentence(e.detail)}, e.status
	}
	return s.formFailed(w, r, err, title, fields...)
}

// lastOwner returns the message of e, a 409 last_owner, whose errors name,
// by ID, the projects of u's that would be left without an owner: by their
// names, as u's projects have them, or the API's detail when it names none.
func lastOwner(e *apiError, u apiManagedUser) string {
	var names []string
	for _, f := range e.fields {
		if f.Location != "project" {
			continue
		}
		name := f.Message
		if i := slices.IndexFunc(u.Projects, func(p userProject) bool { return p.ProjectID == f.Message }); i >= 0 {
			name = u.Projects[i].ProjectName
		}
		names = append(names, name)
	}
	switch len(names) {
	case 0:
		return sentence(e.detail)
	case 1:
		return "The user is the last owner of the project " + names[0] + ". Make another member its owner first, or delete the project."
	}
	return "The user is the last owner of the projects " + andList(names) + ". Make another member the owner of each first, or delete them."
}

// loadUserView returns the page of the user whom the path's {id} names, for
// v, with the platform roles whose IDs are in chosen checked, or the user's
// own for nil. Should a call fail, it answers with failPage, and ok is
// false.
func (s *server) loadUserView(w http.ResponseWriter, r *http.Request, v *viewer, chosen []string) (uv userView, ok bool) {
	u, roles, ok := s.loadUser(w, r, v)
	if !ok {
		return userView{}, false
	}
	if chosen == nil {
		chosen = u.roleIDs()
	}
	return newUserView(v, u, roles, chosen), true
}

// loadUser returns the user whom the path's {id} names, and, for a viewer
// who may change users, and a user who isn't removed, the platform roles,
// which tell whether the viewer may change the user. Should a call fail,
// it answers with failPage, and ok is false.
func (s *server) loadUser(w http.ResponseWriter, r *http.Request, v *viewer) (u apiManagedUser, roles []apiRole, ok bool) {
	u, err := v.api.user(r.PathValue("id"))
	if err == nil && u.Status != userRemoved && v.perms.can("users.manage") {
		roles, err = v.api.platformRoles()
	}
	if err != nil {
		s.failPage(w, r, v, err)
		return apiManagedUser{}, nil, false
	}
	return u, roles, true
}

// renderUser renders uv, a user's page, with status. A post that failed
// renders it too, at the post's path, which may have no page: the theme
// switch sends the browser back to the user's page instead.
func (s *server) renderUser(w http.ResponseWriter, r *http.Request, v *viewer, status int, uv userView) {
	tokens, err := v.api.userTokens(uv.user.ID)
	var projects []apiProject
	if err == nil && len(tokens) > 0 {
		projects, err = v.api.projects()
	}
	if err == nil {
		uv.ssoLinks, err = v.api.userSSOLinks(uv.user.ID)
	}
	if err != nil {
		s.failPage(w, r, v, err)
		return
	}
	var revokePath func(apiPAT) string
	if uv.canChange {
		revokePath = func(t apiPAT) string { return uv.user.tokenRevokePath(t.ID) }
	}
	uv.tokens = tokenRows(tokens, projectNames(projects), revokePath)
	uv.notes = notesAbout(v, noteScope{}, "user", uv.user.ID, "this user", uv.user.Notes)
	p := s.newPage(r, v, uv.user.name())
	p.path = uv.user.path()
	s.render(w, r, status, userPage(p, uv))
}

// userList serves GET /admin/users: the users, of the status that ?status=
// names, or every user, with Invite user for those who may invite.
func (s *server) userList(w http.ResponseWriter, r *http.Request, v *viewer) {
	if !v.perms.can("users.read") {
		s.notAllowed(w, r, v, usersNotAllowed)
		return
	}
	lv := userListView{
		status: userFilter(r.URL.Query().Get("status")), viewerID: v.user.ID,
		canManage: v.perms.can("users.manage"), canInvite: v.perms.can("users.invite"),
	}
	users, err := v.api.users(lv.status)
	if err != nil {
		s.failPage(w, r, v, err)
		return
	}
	lv.users, lv.noEmail = users, lv.canInvite && s.emailOff(r)
	s.render(w, r, http.StatusOK, userListPage(s.newPage(r, v, "Users"), lv))
}

// showUser serves GET /admin/users/{id}: what the user is, and the projects
// in which they hold roles; then, for those who may change them, the forms
// that do.
func (s *server) showUser(w http.ResponseWriter, r *http.Request, v *viewer) {
	if !v.perms.can("users.read") {
		s.notAllowed(w, r, v, usersNotAllowed)
		return
	}
	uv, ok := s.loadUserView(w, r, v, nil)
	if !ok {
		return
	}
	s.renderUser(w, r, v, http.StatusOK, uv)
}

// updateUser serves POST /admin/users/{id}: it changes the user's status,
// if the form posted one, which disables or enables them, or else their
// display name, and sends the browser back to the user's page.
func (s *server) updateUser(w http.ResponseWriter, r *http.Request, v *viewer) {
	form, ok := readForm(w, r)
	if !ok {
		return
	}
	if !v.perms.can("users.manage") {
		s.notAllowed(w, r, v, manageUsersNotAllowed)
		return
	}
	id := r.PathValue("id")
	section, title, upd := userSectionProfile, "Profile not saved.", userUpdate{}
	done := alert{kind: noticeSuccess, title: "Profile saved."}
	name := form.Get("display_name")
	if _, ok := form["status"]; ok {
		section, upd.Status = userSectionStatus, form.Get("status")
		title, done = statusChange(upd.Status)
	} else {
		upd.DisplayName = &name
	}
	err := v.api.updateUser(id, upd)
	switch {
	case err == nil:
		s.setFlash(w, done)
		http.Redirect(w, r, userPath(id), http.StatusSeeOther) //nolint:gosec // G710: userPath escapes the ID, so the path stays below /admin/users/ on this site.
		return
	case isUnauthenticated(err):
		s.toSignIn(w, r, true)
		return
	case refused(err) && !isUserProblem(err):
		s.failPage(w, r, v, err)
		return
	}
	uv, ok := s.loadUserView(w, r, v, nil)
	if !ok {
		return
	}
	if section == userSectionProfile {
		uv.displayName.value = name
	}
	var status int
	uv.failed, status = s.userFailed(w, r, err, title, "Changing a user who holds", uv.user, &uv.displayName)
	uv.failedIn = section
	s.renderUser(w, r, v, status, uv)
}

// statusChange returns the title of the notice of a change to status that
// fails, and the flash of one that works: disabled, or else enabled.
func statusChange(status string) (failed string, done alert) {
	if status == userDisabled {
		return "User not disabled.", alert{
			kind: noticeSuccess, title: "User disabled.",
			message: "They're signed out everywhere, and can't sign in until they're enabled again.",
		}
	}
	return "User not enabled.", alert{kind: noticeSuccess, title: "User enabled.", message: "They can sign in again."}
}

// setUserRoles serves POST /admin/users/{id}/platform-roles: it makes the
// roles that the form chose the user's platform roles, and sends the
// browser back to the user's page, or home, should the viewer have changed
// their own roles so that they no longer see the users.
func (s *server) setUserRoles(w http.ResponseWriter, r *http.Request, v *viewer) {
	form, ok := readForm(w, r)
	if !ok {
		return
	}
	if !v.perms.can("users.manage") {
		s.notAllowed(w, r, v, manageUsersNotAllowed)
		return
	}
	id := r.PathValue("id")
	ids := postedRoleIDs(form)
	err := v.api.setPlatformRoles(id, ids)
	switch {
	case err == nil:
		done, target := alert{kind: noticeSuccess, title: "Platform roles saved."}, userPath(id)
		if id == v.user.ID {
			if perms, err := v.api.myPermissions(""); err == nil && !perms.can("users.read") {
				done.message, target = "Your roles no longer let you see the users.", "/"
			}
		}
		s.setFlash(w, done)
		http.Redirect(w, r, target, http.StatusSeeOther) //nolint:gosec // G710: userPath escapes the ID, so the path stays below /admin/users/ on this site.
		return
	case isUnauthenticated(err):
		s.toSignIn(w, r, true)
		return
	case refused(err) && !isUserProblem(err):
		s.failPage(w, r, v, err)
		return
	}
	uv, ok := s.loadUserView(w, r, v, ids)
	if !ok {
		return
	}
	const title = "Platform roles not saved."
	var status int
	if e, ok := asAPIError(err); ok && e.code == "validation_failed" && len(ids) > maxPlatformRoles && uv.roles != nil {
		// The form has a checkbox for each platform role, and there may
		// be more of them than a user may hold.
		uv.roles.err = "Choose at most 100 roles."
		uv.failed, status = &alert{kind: noticeError, title: title, message: fixBelow(1)}, e.status
	} else {
		uv.failed, status = s.userFailed(w, r, err, title, "Granting or revoking", uv.user)
	}
	uv.failedIn = userSectionRoles
	s.renderUser(w, r, v, status, uv)
}

// signOutUser serves POST /admin/users/{id}/sessions/revoke: it revokes
// every session of the user, and sends the browser back to the user's
// page; or, when the viewer signed themselves out, to sign in.
func (s *server) signOutUser(w http.ResponseWriter, r *http.Request, v *viewer) {
	if _, ok := readForm(w, r); !ok {
		return
	}
	if !v.perms.can("users.manage") {
		s.notAllowed(w, r, v, manageUsersNotAllowed)
		return
	}
	id := r.PathValue("id")
	err := v.api.revokeUserSessions(id)
	switch {
	case err == nil && id == v.user.ID:
		// The browser's own session ended with the others.
		s.deleteSession(w)
		s.setFlash(w, alert{kind: noticeSuccess, title: "You're signed out everywhere.", message: "Every session of yours has ended, this browser's too."})
		http.Redirect(w, r, "/sign-in", http.StatusSeeOther)
		return
	case err == nil:
		s.setFlash(w, alert{kind: noticeSuccess, title: "User signed out everywhere.", message: "Every session of theirs has ended."})
		http.Redirect(w, r, userPath(id), http.StatusSeeOther) //nolint:gosec // G710: userPath escapes the ID, so the path stays below /admin/users/ on this site.
		return
	case isUnauthenticated(err):
		s.toSignIn(w, r, true)
		return
	case refused(err) && !isUserProblem(err):
		s.failPage(w, r, v, err)
		return
	}
	uv, ok := s.loadUserView(w, r, v, nil)
	if !ok {
		return
	}
	var status int
	uv.failed, status = s.userFailed(w, r, err, "User not signed out.", "Changing a user who holds", uv.user)
	uv.failedIn = userSectionSessions
	s.renderUser(w, r, v, status, uv)
}

// loadRemoveView returns the form that removes the user whom the path's
// {id} names, with confirm typed, and the status to answer a post with
// when the viewer may not remove them: the form has blocked in its place
// then. Should a call fail, it answers with failPage, and ok is false.
func (s *server) loadRemoveView(w http.ResponseWriter, r *http.Request, v *viewer, confirm string) (rv removeUserView, status int, ok bool) {
	u, roles, ok := s.loadUser(w, r, v)
	if !ok {
		return removeUserView{}, 0, false
	}
	rv = newRemoveUserView(v, u, confirm)
	switch denied := deniedRoles(v.perms, u, roles); {
	case u.Status == userRemoved:
		removed := removedUserNotice
		rv.blocked, status = &removed, http.StatusConflict
	case u.ID == v.user.ID:
		rv.blocked = &alert{kind: noticeInfo, title: "You can't remove yourself.", message: "Another user who may change you can."}
		status = http.StatusConflict
	case len(denied) > 0:
		rv.blocked, status = deniedNotice(denied), http.StatusForbidden
	}
	return rv, status, true
}

// removeUserForm serves GET /admin/users/{id}/remove: the form that removes
// the user, once their email address is typed.
func (s *server) removeUserForm(w http.ResponseWriter, r *http.Request, v *viewer) {
	if !v.perms.can("users.manage") {
		s.notAllowed(w, r, v, manageUsersNotAllowed)
		return
	}
	rv, _, ok := s.loadRemoveView(w, r, v, "")
	if !ok {
		return
	}
	s.render(w, r, http.StatusOK, removeUserPage(s.newPage(r, v, "Remove user"), rv))
}

// removeUser serves POST /admin/users/{id}/remove: it removes the user for
// good, if the email address typed is theirs, and sends the browser to the
// list of users.
func (s *server) removeUser(w http.ResponseWriter, r *http.Request, v *viewer) {
	form, ok := readForm(w, r)
	if !ok {
		return
	}
	if !v.perms.can("users.manage") {
		s.notAllowed(w, r, v, manageUsersNotAllowed)
		return
	}
	rv, status, ok := s.loadRemoveView(w, r, v, strings.TrimSpace(form.Get("confirm")))
	switch {
	case !ok:
		return
	case rv.blocked != nil:
		s.render(w, r, status, removeUserPage(s.newPage(r, v, "Remove user"), rv))
		return
	case !strings.EqualFold(rv.confirm.value, rv.user.Email):
		rv.confirm.err = "That isn't the user's email address."
		rv.failed = &alert{kind: noticeError, title: "User not removed.", message: fixBelow(1)}
		s.render(w, r, http.StatusUnprocessableEntity, removeUserPage(s.newPage(r, v, "Remove user"), rv))
		return
	}
	err := v.api.removeUser(rv.user.ID)
	switch {
	case err == nil:
		s.setFlash(w, alert{
			kind: noticeSuccess, title: "User removed.",
			message: "They can no longer sign in, and their email address is free for a new invite.",
		})
		http.Redirect(w, r, usersPath, http.StatusSeeOther)
		return
	case isUnauthenticated(err):
		s.toSignIn(w, r, true)
		return
	case refused(err) && !isUserProblem(err):
		s.failPage(w, r, v, err)
		return
	}
	rv.failed, status = s.userFailed(w, r, err, "User not removed.", "Changing a user who holds", rv.user)
	s.render(w, r, status, removeUserPage(s.newPage(r, v, "Remove user"), rv))
}
