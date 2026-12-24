package web

import (
	"net/http"
	"net/url"
	"slices"
	"strings"
)

// The messages of the 403 pages of the members' pages, which say what each
// takes.
const (
	membersNotAllowed       = "Seeing the project's members requires the permission members.read."
	manageMembersNotAllowed = "Changing a member's roles, or removing them from the project, requires the permission members.manage."
)

// The statuses of users: an active user may sign in; a disabled one can't,
// until an admin enables them again; and a removed one is gone for good.
const (
	userActive   = "active"
	userDisabled = "disabled"
	userRemoved  = "removed"
)

// maxMemberRoles is the most roles that a member may hold in a project.
const maxMemberRoles = 100

// apiMember is a member of a project, a user who holds a role in it, as
// the API returns it.
type apiMember struct {
	UserID      string `json:"user_id"`
	Email       string `json:"email"`
	DisplayName string `json:"display_name"`
	// Status is the user's: active, disabled or removed.
	Status string `json:"status"`
	// Roles are the roles that the user holds in the project, sorted by
	// name.
	Roles []memberRole `json:"roles"`
}

// memberRole is a role that a member holds.
type memberRole struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// name returns what the pages call the member: their display name, or
// their email address if they have none.
func (m apiMember) name() string {
	if m.DisplayName != "" {
		return m.DisplayName
	}
	return m.Email
}

// emailHint returns the member's email address, which a page shows under
// their name, or "" when their name is their email address.
func (m apiMember) emailHint() string {
	if m.DisplayName == "" {
		return ""
	}
	return m.Email
}

// roleIDs returns the IDs of the member's roles.
func (m apiMember) roleIDs() []string {
	ids := make([]string, 0, len(m.Roles))
	for _, r := range m.Roles {
		ids = append(ids, r.ID)
	}
	return ids
}

// roleList returns the names of the member's roles, as a page lists them:
// "maintainer, viewer".
func (m apiMember) roleList() string {
	names := make([]string, 0, len(m.Roles))
	for _, r := range m.Roles {
		names = append(names, r.Name)
	}
	return orDash(strings.Join(names, ", "))
}

// memberRolesRequest is the body of PUT /projects/{id}/members/{user_id}.
// RoleIDs is never nil, since the API wants a list.
type memberRolesRequest struct {
	RoleIDs []string `json:"role_ids"`
}

// membersPath returns the path of the project's members, below which are
// their pages, and memberPath that of the page of the member with userID.
func (p apiProject) membersPath() string { return projectPath(p.ID) + "/members" }
func (p apiProject) memberPath(userID string) string {
	return p.membersPath() + "/" + url.PathEscape(userID)
}

// apiMembersPath returns the path, in the API, of the members of the
// project with id.
func apiMembersPath(projectID string) string {
	return "/projects/" + url.PathEscape(projectID) + "/members"
}

// members returns the members of the project with id, in the order of
// their user IDs.
func (c *apiClient) members(projectID string) ([]apiMember, error) {
	return listAll[apiMember](c, apiMembersPath(projectID))
}

// setMemberRoles makes the roles with ids the only ones that the user with
// userID holds in the project with projectID: from 1 to 100 project roles.
func (c *apiClient) setMemberRoles(projectID, userID string, ids []string) error {
	return c.call(http.MethodPut, apiMembersPath(projectID)+"/"+url.PathEscape(userID), memberRolesRequest{RoleIDs: ids}, nil)
}

// removeMember revokes every role that the user with userID holds in the
// project with projectID.
func (c *apiClient) removeMember(projectID, userID string) error {
	return c.call(http.MethodDelete, apiMembersPath(projectID)+"/"+url.PathEscape(userID), nil, nil)
}

// projectRoles returns the project roles, in the order that they were
// created. Any signed-in user may read them.
func (c *apiClient) projectRoles() ([]apiRole, error) {
	return listAll[apiRole](c, "/roles?scope="+scopeProject)
}

// userStatus returns how a user's status shows: an active user as one
// that's as it should be, a disabled one as needing attention, and a
// removed one as final.
func userStatus(s string) status {
	switch s {
	case userActive:
		return statusSuccess
	case userDisabled:
		return statusWarning
	}
	return statusInactive
}

// userStatusLabel names a user's status, such as active: "Active".
func userStatusLabel(s string) string {
	switch s {
	case userActive:
		return "Active"
	case userDisabled:
		return "Disabled"
	case userRemoved:
		return "Removed"
	}
	return s
}

// memberListView is the list of a project's members, whose names link to
// their pages for those who may change them.
type memberListView struct {
	project apiProject
	members []apiMember
	// viewerID is the viewer's user ID, whose row says You.
	viewerID  string
	canManage bool
}

// intro is the line under the list's title.
func (v memberListView) intro() string {
	const intro = "The users who hold a role in the project, and so may see it."
	if v.canManage {
		return intro + " Choose one to change their roles or to remove them."
	}
	return intro
}

// isViewer reports whether m is the viewer.
func (v memberListView) isViewer(m apiMember) bool { return m.UserID == v.viewerID }

// pageMember is the member that a member's page, or the form that removes
// them, is about, with what the page needs to know of the viewer.
type pageMember struct {
	apiMember
	project apiProject
	// self says that the member is the viewer, and viewerIsAdmin that the
	// viewer is an admin, who sees every project, whatever their roles.
	self, viewerIsAdmin bool
}

// path and removePath return the paths of the member's page and of the
// form that removes them.
func (m pageMember) path() string       { return m.project.memberPath(m.UserID) }
func (m pageMember) removePath() string { return m.path() + "/remove" }

// removeTitle is the title of the way to remove the member: Leave project,
// when they're the viewer.
func (m pageMember) removeTitle() string {
	if m.self {
		return "Leave project"
	}
	return "Remove member"
}

// removeIntro says what removing the member does.
func (m pageMember) removeIntro() string {
	switch {
	case !m.self:
		return "Removing the member revokes every role that they hold in the project, and with them their access to it. Their account stays."
	case m.viewerIsAdmin:
		return "Leaving revokes every role that you hold in the project. As an admin, you still see it."
	}
	return "Leaving revokes every role that you hold in the project, and with them your access to it."
}

// rolesHint is the hint of the member's roles.
func (m pageMember) rolesHint() string {
	if m.self {
		return "What you may do in the project is what your roles allow. Changes apply from your next request."
	}
	return "What the member may do in the project is what their roles allow. Changes apply from their next request."
}

// inactiveNotice says why the roles of a member who isn't active can't
// change.
func (m pageMember) inactiveNotice() *alert {
	if m.Status == userDisabled {
		return &alert{
			kind: noticeInfo, title: "The member is disabled.",
			message: "Their roles can't change until an admin enables them again. They can still be removed from the project.",
		}
	}
	return &alert{
		kind: noticeInfo, title: "The member was removed.",
		message: "Their roles can't change, but they can still be removed from the project.",
	}
}

// roleChoices are the roles of a form that grants roles, such as a
// member's: a checkbox for each, under their hint or their error.
type roleChoices struct {
	choices []roleChoice
	// hint says what the roles do, and err what's wrong with those that
	// were chosen, or is "".
	hint, err string
}

// roleChoice is a role of roleChoices, whose checkbox is checked if it's
// chosen.
type roleChoice struct {
	apiRole
	chosen bool
}

// field returns the role's checkbox, whose hint is its description.
func (c roleChoice) field() checkField {
	return checkField{id: "role-" + c.ID, name: "role_ids", value: c.ID, checked: c.chosen, hint: c.Description}
}

// newRoleChoices returns the checkboxes of roles, in their order, with
// those whose IDs are in chosen checked, under hint.
func newRoleChoices(roles []apiRole, chosen []string, hint string) roleChoices {
	rc := roleChoices{hint: hint}
	for _, r := range roles {
		rc.choices = append(rc.choices, roleChoice{apiRole: r, chosen: slices.Contains(chosen, r.ID)})
	}
	return rc
}

// The ids of the hint and of the error of the roles, which their
// fieldset's aria-describedby names.
const (
	rolesHintID = "roles-hint"
	rolesErrID  = "roles-error"
)

// rolesDescribedBy returns the id of what describes a form's roles, whose
// error is err: their error, or else, for "", their hint.
func rolesDescribedBy(err string) string {
	if err != "" {
		return rolesErrID
	}
	return rolesHintID
}

// memberView is a member's page: the form of their roles, for an active
// member, or else why their roles can't change; and the way to remove
// them.
type memberView struct {
	member pageMember
	// roles are the form's checkboxes, or nil for a member who isn't
	// active, whose roles can't change, as inactive says.
	roles    *roleChoices
	inactive *alert
	// failed is what the form's post failed with, or nil.
	failed *alert
}

// newMemberView returns the page of m, whose form offers roles, the
// project roles, with those whose IDs are in chosen checked.
func newMemberView(m pageMember, roles []apiRole, chosen []string) memberView {
	if m.Status != userActive {
		return memberView{member: m, inactive: m.inactiveNotice()}
	}
	rc := newRoleChoices(roles, chosen, m.rolesHint())
	return memberView{member: m, roles: &rc}
}

// removeMemberView is the form that removes a member from the project, and
// what its post failed with.
type removeMemberView struct {
	member pageMember
	failed *alert
}

// memberProblems are the codes of the 403s and 404s of the changes to the
// members that their forms answer with a notice: they're about what the
// form chose, or about the member, rather than about whether the viewer
// may use the form.
var memberProblems = []string{"escalation_denied", "role_not_found", "user_not_found", "member_not_found"}

// isMemberProblem reports whether err is one of memberProblems.
func isMemberProblem(err error) bool {
	e, ok := asAPIError(err)
	return ok && slices.Contains(memberProblems, e.code)
}

// escalationDenied returns the message of e, a 403 escalation_denied,
// whose errors name the roles that the viewer may not grant or revoke, for
// a form that does to them what doing says, such as "Revoking".
func escalationDenied(e *apiError, doing string) string {
	var roles []string
	for _, f := range e.fields {
		if f.Location == "role" {
			roles = append(roles, f.Message)
		}
	}
	switch len(roles) {
	case 0:
		return sentence(e.detail)
	case 1:
		return doing + " the role " + roles[0] + " requires every permission that it holds, and you lack some of them."
	}
	return doing + " the roles " + andList(roles) + " requires every permission that they hold, and you lack some of them."
}

// andList returns items as a sentence lists them: "a", "a and b", "a, b
// and c".
func andList(items []string) string {
	if len(items) < 2 {
		return strings.Join(items, "")
	}
	return strings.Join(items[:len(items)-1], ", ") + " and " + items[len(items)-1]
}

// memberFailed returns the notice above v's form, a member's roles, whose
// post of ids failed with err, and the status to answer with. Roles that
// the viewer may not grant or revoke, one that no longer exists, and none,
// or too many, get a notice that says so; the API's other refusals, which
// the form can't cause, but a change elsewhere can, such as a user who
// left, get one with the API's detail; and any other error formFailed's.
func (s *server) memberFailed(w http.ResponseWriter, r *http.Request, err error, v *memberView, ids []string) (*alert, int) {
	const title = "Roles not saved."
	e, ok := asAPIError(err)
	if !ok {
		return s.formFailed(w, r, err, title)
	}
	switch {
	case e.code == "escalation_denied":
		return &alert{kind: noticeError, title: title, message: escalationDenied(e, "Granting or revoking")}, e.status
	case e.code == "role_not_found":
		return &alert{kind: noticeError, title: title, message: "A role that you chose no longer exists. Choose from the roles below and try again."}, e.status
	case e.code == "validation_failed":
		if v.roles == nil || (len(ids) > 0 && len(ids) <= maxMemberRoles) {
			// The form posts each role once, so the API found fault
			// with what the UI sent.
			return s.formFailed(w, r, err, title)
		}
		v.roles.err = "Choose at least one role, or remove the member below."
		switch {
		case len(ids) > maxMemberRoles:
			v.roles.err = "Choose at most 100 roles."
		case v.member.self:
			v.roles.err = "Choose at least one role, or leave the project below."
		}
		return &alert{kind: noticeError, title: title, message: fixBelow(1)}, e.status
	case e.status == http.StatusNotFound, e.status == http.StatusConflict, e.status == http.StatusUnprocessableEntity:
		return &alert{kind: noticeError, title: title, message: sentence(e.detail)}, e.status
	}
	return s.formFailed(w, r, err, title)
}

// postedRoleIDs returns the IDs of the roles that a form posted, each once,
// in its order: an empty list, never nil, for none, as the API wants a
// list.
func postedRoleIDs(form url.Values) []string {
	ids := []string{}
	for _, id := range form["role_ids"] {
		if !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	return ids
}

// findMember returns the member of proj whose user ID the path has, from
// the list of the project's members, since the API reads no member alone.
// A user who isn't a member is the 404 page, and should the list fail, it
// answers with failPage: either way, ok is false.
func (s *server) findMember(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) (m pageMember, ok bool) {
	members, err := v.api.members(proj.ID)
	if err != nil {
		s.failPage(w, r, v, err)
		return pageMember{}, false
	}
	id := r.PathValue("user_id")
	i := slices.IndexFunc(members, func(m apiMember) bool { return m.UserID == id })
	if i < 0 {
		s.notFound(w, r, v)
		return pageMember{}, false
	}
	return pageMember{apiMember: members[i], project: proj, self: id == v.user.ID, viewerIsAdmin: v.perms.IsAdmin}, true
}

// memberList serves GET /projects/{id}/members: the project's members,
// whose names link to their pages for those who may change them.
func (s *server) memberList(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if !v.perms.canInProject("members.read") {
		s.notAllowed(w, r, v, membersNotAllowed)
		return
	}
	members, err := v.api.members(proj.ID)
	if err != nil {
		s.failPage(w, r, v, err)
		return
	}
	lv := memberListView{project: proj, members: members, viewerID: v.user.ID, canManage: v.perms.canInProject("members.manage")}
	s.render(w, r, http.StatusOK, memberListPage(s.newPage(r, v, "Members"), lv))
}

// showMember serves GET /projects/{id}/members/{user_id}: the form of the
// member's roles, or why they can't change, and the way to remove them.
func (s *server) showMember(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if !v.perms.canInProject("members.manage") {
		s.notAllowed(w, r, v, manageMembersNotAllowed)
		return
	}
	m, ok := s.findMember(w, r, v, proj)
	if !ok {
		return
	}
	var roles []apiRole
	if m.Status == userActive {
		var err error
		if roles, err = v.api.projectRoles(); err != nil {
			s.failPage(w, r, v, err)
			return
		}
	}
	s.render(w, r, http.StatusOK, memberPage(s.newPage(r, v, m.name()), newMemberView(m, roles, m.roleIDs())))
}

// updateMember serves POST /projects/{id}/members/{user_id}: it makes the
// roles that the form chose the member's, and sends the browser to the
// list of members, or to the project's overview, which shows the viewer's
// roles, if they changed their own. The roles of a member who isn't active
// can't change: the page says so again.
func (s *server) updateMember(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	form, ok := readForm(w, r)
	if !ok {
		return
	}
	if !v.perms.canInProject("members.manage") {
		s.notAllowed(w, r, v, manageMembersNotAllowed)
		return
	}
	m, ok := s.findMember(w, r, v, proj)
	if !ok {
		return
	}
	if m.Status != userActive {
		s.render(w, r, http.StatusConflict, memberPage(s.newPage(r, v, m.name()), newMemberView(m, nil, nil)))
		return
	}
	ids := postedRoleIDs(form)
	err := v.api.setMemberRoles(proj.ID, m.UserID, ids)
	switch {
	case err == nil:
		s.setFlash(w, alert{kind: noticeSuccess, title: "Roles saved."})
		target := proj.membersPath()
		if m.self {
			target = projectPath(proj.ID)
		}
		http.Redirect(w, r, target, http.StatusSeeOther) //nolint:gosec // G710: projectPath escapes the ID, so the path stays below /projects/ on this site.
		return
	case isUnauthenticated(err):
		s.toSignIn(w, r, true)
		return
	case refused(err) && !isMemberProblem(err):
		s.failPage(w, r, v, err)
		return
	}
	roles, rolesErr := v.api.projectRoles()
	if rolesErr != nil {
		s.failPage(w, r, v, rolesErr)
		return
	}
	mv := newMemberView(m, roles, ids)
	var status int
	mv.failed, status = s.memberFailed(w, r, err, &mv, ids)
	s.render(w, r, status, memberPage(s.newPage(r, v, m.name()), mv))
}

// removeMemberForm serves GET /projects/{id}/members/{user_id}/remove: the
// form that removes the member from the project.
func (s *server) removeMemberForm(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if !v.perms.canInProject("members.manage") {
		s.notAllowed(w, r, v, manageMembersNotAllowed)
		return
	}
	m, ok := s.findMember(w, r, v, proj)
	if !ok {
		return
	}
	s.render(w, r, http.StatusOK, removeMemberPage(s.newPage(r, v, m.removeTitle()), removeMemberView{member: m}))
}

// removeMember serves POST /projects/{id}/members/{user_id}/remove: it
// revokes every role of the member in the project, and sends the browser
// to the list of members, or to the list of projects, if the viewer left
// the project.
func (s *server) removeMember(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if _, ok := readForm(w, r); !ok {
		return
	}
	if !v.perms.canInProject("members.manage") {
		s.notAllowed(w, r, v, manageMembersNotAllowed)
		return
	}
	m, ok := s.findMember(w, r, v, proj)
	if !ok {
		return
	}
	err := v.api.removeMember(proj.ID, m.UserID)
	switch {
	case err == nil && m.self:
		s.setFlash(w, alert{kind: noticeSuccess, title: "You left the project."})
		http.Redirect(w, r, projectsPath, http.StatusSeeOther)
		return
	case err == nil:
		s.setFlash(w, alert{kind: noticeSuccess, title: "Member removed."})
		http.Redirect(w, r, proj.membersPath(), http.StatusSeeOther) //nolint:gosec // G710: projectPath escapes the ID, so the path stays below /projects/ on this site.
		return
	case isUnauthenticated(err):
		s.toSignIn(w, r, true)
		return
	case refused(err) && !isMemberProblem(err):
		s.failPage(w, r, v, err)
		return
	}
	rv := removeMemberView{member: m}
	var status int
	rv.failed, status = s.removalFailed(w, r, err, m)
	s.render(w, r, status, removeMemberPage(s.newPage(r, v, m.removeTitle()), rv))
}

// removalFailed returns the notice above the form that removes m, whose
// post failed with err, and the status to answer with: roles that the
// viewer may not revoke get a notice that names them, the API's other
// refusals, such as the project's last owner, one with the API's detail,
// and any other error formFailed's.
func (s *server) removalFailed(w http.ResponseWriter, r *http.Request, err error, m pageMember) (*alert, int) {
	title := "Member not removed."
	if m.self {
		title = "You're still a member."
	}
	e, ok := asAPIError(err)
	switch {
	case ok && e.code == "escalation_denied":
		return &alert{kind: noticeError, title: title, message: escalationDenied(e, "Revoking")}, e.status
	case ok && (e.status == http.StatusNotFound || e.status == http.StatusConflict):
		return &alert{kind: noticeError, title: title, message: sentence(e.detail)}, e.status
	}
	return s.formFailed(w, r, err, title)
}
