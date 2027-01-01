package web

import (
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

// invitesPath is the path of the list of invites, below which are the form
// that sends one and the paths that the list's buttons post to.
const invitesPath = "/admin/invites"

// invitesNotAllowed is the message of the 403 pages of the invites' pages,
// which say what they take.
const invitesNotAllowed = "Seeing and sending invites requires the permission users.invite."

// inviteNeedsEmail says why no one can be invited on a master without email.
const inviteNeedsEmail = "An invite is an email, so you can't invite anyone until it is."

// The statuses of invites: a pending invite waits for the person it
// invites, until it expires; an accepted one created their user; and a
// revoked one was withdrawn. Only a pending invite can be resent or
// revoked.
const (
	invitePending  = "pending"
	inviteAccepted = "accepted"
	inviteExpired  = "expired"
	inviteRevoked  = "revoked"
)

// inviteStatuses are the statuses that the list of invites filters by, in
// the order of its switch, after All.
var inviteStatuses = []string{invitePending, inviteAccepted, inviteExpired, inviteRevoked}

// maxInviteGrants is the most roles that an invite may grant.
const maxInviteGrants = 100

// apiInvite is an invite, as the API shows one.
type apiInvite struct {
	ID    string `json:"id"`
	Email string `json:"email"`
	// Status is pending, accepted, expired or revoked.
	Status string `json:"status"`
	// Grants are the roles that the invite grants, platform roles first,
	// then by project name and role name: only a pending invite's, and only
	// those in projects that the viewer sees.
	Grants []inviteGrant `json:"grants"`
	// ExpiresAt is when the invite's link stops working, or stopped.
	ExpiresAt time.Time `json:"expires_at"`
}

// inviteGrant is a role that an invite grants: a platform role, which has
// no project, or a role in a project.
type inviteGrant struct {
	// ProjectID is nil for a platform role, and in a preview, which names
	// the project only.
	ProjectID   *string `json:"project_id"`
	ProjectName *string `json:"project_name"`
	// RoleID is "" in a preview, which names the role only.
	RoleID   string `json:"role_id"`
	RoleName string `json:"role_name"`
}

// label returns what the grant's tag says: the role's name, after which a
// project role names its project, "owner in genomics".
func (g inviteGrant) label() string {
	if g.ProjectName == nil {
		return g.RoleName
	}
	return g.RoleName + " in " + *g.ProjectName
}

// phrase returns how a sentence names the grant, as the invite's email
// does: "admin on the platform", "owner in the project genomics".
func (g inviteGrant) phrase() string {
	if g.ProjectName == nil {
		return g.RoleName + " on the platform"
	}
	return g.RoleName + " in the project " + *g.ProjectName
}

// inviteRequest is the body of a new invite: the address to invite, and
// from 1 to 100 roles to grant, each once.
type inviteRequest struct {
	Email  string         `json:"email"`
	Grants []grantRequest `json:"grants"`
}

// grantRequest is a role that a new invite grants: a platform role,
// without a project, or a role in the project with ProjectID.
type grantRequest struct {
	ProjectID string `json:"project_id,omitempty"`
	RoleID    string `json:"role_id"`
}

// invitePreview is what an invite's link shows the person it invites: who
// invited which address, to what, until when.
type invitePreview struct {
	Email              string        `json:"email"`
	InviterDisplayName string        `json:"inviter_display_name"`
	Grants             []inviteGrant `json:"grants"`
	ExpiresAt          time.Time     `json:"expires_at"`
}

// acceptResponse is the API's answer to an invite that's accepted: the
// new user's session, its token, and the user, as a sign-in's; and the
// grants that the inviter could no longer give, which the user doesn't
// hold.
type acceptResponse struct {
	signInResponse
	DroppedGrants []inviteGrant `json:"dropped_grants"`
}

// apiInvitePath returns the API's path of the invite with id.
func apiInvitePath(id string) string {
	return "/invites/" + url.PathEscape(id)
}

// invites returns the invites with status, or all of them for "", in the
// order of their IDs, which is the order that they were created in.
func (c *apiClient) invites(status string) ([]apiInvite, error) {
	path := "/invites"
	if status != "" {
		path += "?" + url.Values{"status": {status}}.Encode()
	}
	return listAll[apiInvite](c, path)
}

// createInvite invites email, with grants, and emails the address the
// invite's link.
func (c *apiClient) createInvite(email string, grants []grantRequest) error {
	return c.call(http.MethodPost, "/invites", inviteRequest{Email: email, Grants: grants}, nil)
}

// resendInvite emails the pending invite with id again, with a new link,
// which works for 7 days: the earlier link no longer works.
func (c *apiClient) resendInvite(id string) error {
	return c.call(http.MethodPost, apiInvitePath(id)+"/resend", nil, nil)
}

// revokeInvite revokes the pending invite with id: its link no longer
// works.
func (c *apiClient) revokeInvite(id string) error {
	return c.call(http.MethodDelete, apiInvitePath(id), nil, nil)
}

// previewInvite returns the invite that token, its link's, opens. Anyone
// may call it.
func (c *apiClient) previewInvite(token string) (invitePreview, error) {
	var p invitePreview
	err := c.call(http.MethodPost, "/invites/preview", map[string]string{"token": token}, &p)
	return p, err
}

// acceptInvite accepts the invite that token, its link's, opens: it
// creates the invited user, with displayName, and signs them in. Anyone
// may call it.
func (c *apiClient) acceptInvite(token, displayName string) (acceptResponse, error) {
	var res acceptResponse
	err := c.call(http.MethodPost, "/invites/accept", map[string]string{"token": token, "display_name": displayName}, &res)
	return res, err
}

// platformRoles returns the platform roles, in the order that they were
// created. Any signed-in user may read them.
func (c *apiClient) platformRoles() ([]apiRole, error) {
	return listAll[apiRole](c, "/roles?scope="+scopePlatform)
}

// inviteStatus returns how an invite's status shows: a pending invite as
// one that waits, an accepted one as one that ended well, an expired one
// as needing attention, as it may need sending again, and a revoked one as
// final.
func inviteStatus(s string) status {
	switch s {
	case invitePending:
		return statusPending
	case inviteAccepted:
		return statusSuccess
	case inviteExpired:
		return statusWarning
	}
	return statusInactive
}

// inviteStatusLabel names an invite's status, such as pending: "Pending".
func inviteStatusLabel(s string) string {
	return upperFirst(s)
}

// inviteFilter returns the status that a list of invites shows, from
// status, its ?status=: one of inviteStatuses, or "" for every invite, as
// for any other value.
func inviteFilter(status string) string {
	if slices.Contains(inviteStatuses, status) {
		return status
	}
	return ""
}

// inviteListPath returns the path of the list of the invites with status,
// or of every invite for "".
func inviteListPath(status string) string {
	if status == "" {
		return invitesPath
	}
	return invitesPath + "?" + url.Values{"status": {status}}.Encode()
}

// inviteListView is the list of invites: those with status, or every
// invite, for "".
type inviteListView struct {
	status  string
	invites []apiInvite
	// noEmail says that the master can't email an invite.
	noEmail bool
	// failed is what a row's button failed with, or nil.
	failed *alert
}

// statusLinks returns the links of the list's status switch: All, then
// each status.
func (v inviteListView) statusLinks() []switchLink {
	links := []switchLink{{label: "All", href: invitesPath, current: v.status == ""}}
	for _, s := range inviteStatuses {
		links = append(links, switchLink{label: inviteStatusLabel(s), href: inviteListPath(s), current: s == v.status})
	}
	return links
}

// empty returns what the list says when it has no invites.
func (v inviteListView) empty() string {
	switch v.status {
	case invitePending:
		return "No invites are pending."
	case inviteAccepted:
		return "No invites have been accepted."
	case inviteExpired:
		return "No invites have expired."
	case inviteRevoked:
		return "No invites have been revoked."
	}
	return "No one has been invited yet."
}

// pending reports whether the invite can still be resent or revoked.
func (i apiInvite) pending() bool {
	return i.Status == invitePending
}

// expires returns when a pending invite's link stops working, or when an
// expired one's stopped. Accepted and revoked invites have none to show:
// the zero time.
func (i apiInvite) expires() time.Time {
	if i.Status == invitePending || i.Status == inviteExpired {
		return i.ExpiresAt
	}
	return time.Time{}
}

// resendPath returns the path that the invite's Resend button posts to.
func (i apiInvite) resendPath() string {
	return invitesPath + "/" + url.PathEscape(i.ID) + "/resend"
}

// revokePath returns the path that the invite's Revoke button posts to.
func (i apiInvite) revokePath() string {
	return invitesPath + "/" + url.PathEscape(i.ID) + "/revoke"
}

// rowName is what screen readers read after the label of a button of the
// invite's row, which tells the rows' buttons apart (docs/GUIDE.md).
func (i apiInvite) rowName() string {
	return " the invite to " + i.Email
}

// inviteForm is the form that invites someone: the address, and the roles
// to grant, the platform roles, then the roles of each project that the
// viewer may grant them in.
type inviteForm struct {
	email    formField
	platform []grantChoice
	projects []projectGrants
	// rolesErr is what's wrong with the roles that were chosen, or "".
	rolesErr string
	// noEmail says that the master can't email an invite, so that the page
	// has no form.
	noEmail bool
	// failed is what the form's post failed with, or nil.
	failed *alert
}

// projectGrants are the roles that the invite form offers in a project.
type projectGrants struct {
	project apiProject
	choices []grantChoice
}

// grantChoice is a role that the invite form offers: a platform role, or a
// role in the project with projectID. Its checkbox posts, as grants, the
// role's ID, after its project's ID and a colon for a project role, which
// IDs don't have.
type grantChoice struct {
	role      apiRole
	projectID string
	chosen    bool
}

// value returns what the choice's checkbox posts.
func (c grantChoice) value() string {
	if c.projectID == "" {
		return c.role.ID
	}
	return c.projectID + ":" + c.role.ID
}

// field returns the choice's checkbox. A platform role's hint is its
// description; a project role's, which the form shows in each project,
// has none.
func (c grantChoice) field() checkField {
	if c.projectID == "" {
		return checkField{id: "role-" + c.role.ID, name: "grants", value: c.value(), checked: c.chosen, hint: c.role.Description}
	}
	return checkField{id: "role-" + c.projectID + "-" + c.role.ID, name: "grants", value: c.value(), checked: c.chosen}
}

// newInviteForm returns the form that invites email, with the platform
// roles, then, in each of projects, the project roles, with the roles
// whose values are in chosen checked.
func newInviteForm(email string, platformRoles, projectRoles []apiRole, projects []apiProject, chosen []string) inviteForm {
	f := inviteForm{
		email: formField{id: "email", name: "email", label: "Email", kind: "email", autocomplete: "off", value: email, required: true},
	}
	for _, role := range platformRoles {
		c := grantChoice{role: role}
		c.chosen = slices.Contains(chosen, c.value())
		f.platform = append(f.platform, c)
	}
	for _, proj := range projects {
		g := projectGrants{project: proj}
		for _, role := range projectRoles {
			c := grantChoice{role: role, projectID: proj.ID}
			c.chosen = slices.Contains(chosen, c.value())
			g.choices = append(g.choices, c)
		}
		f.projects = append(f.projects, g)
	}
	return f
}

// inviteRolesHint is the hint of the invite form's roles.
const inviteRolesHint = "Choose platform roles, roles in projects, or both: the user holds them once they accept the invite. The projects are those whose members you may manage."

// postedGrants returns what the invite form's roles posted, each once, in
// the form's order: the platform roles, then the roles of each project.
func postedGrants(form url.Values) []string {
	var chosen []string
	for _, v := range form["grants"] {
		if !slices.Contains(chosen, v) {
			chosen = append(chosen, v)
		}
	}
	return chosen
}

// grantRequests returns the grants of a new invite, from chosen, what its
// form posted: a role's ID, after a project's ID and a colon for a project
// role. It's an empty list, never nil, for none, as the API wants a list.
func grantRequests(chosen []string) []grantRequest {
	grants := []grantRequest{}
	for _, v := range chosen {
		if projectID, roleID, ok := strings.Cut(v, ":"); ok {
			grants = append(grants, grantRequest{ProjectID: projectID, RoleID: roleID})
		} else {
			grants = append(grants, grantRequest{RoleID: v})
		}
	}
	return grants
}

// loadInviteForm returns the form that invites email, with chosen checked,
// for v: the platform roles, then the project roles of each project whose
// members v may manage, which an admin may in every project. Should a call
// fail, it answers with failPage, and ok is false.
func (s *server) loadInviteForm(w http.ResponseWriter, r *http.Request, v *viewer, email string, chosen []string) (f inviteForm, ok bool) {
	platformRoles, err := v.api.platformRoles()
	var projectRoles []apiRole
	if err == nil {
		projectRoles, err = v.api.projectRoles()
	}
	var projects []apiProject
	if err == nil {
		projects, err = s.grantableProjects(v)
	}
	if err != nil {
		s.failPage(w, r, v, err)
		return inviteForm{}, false
	}
	f = newInviteForm(email, platformRoles, projectRoles, projects, chosen)
	f.noEmail = s.emailOff(r)
	return f, true
}

// grantableProjects returns the projects that v may grant roles in, as an
// invite does: those whose members they may manage. An admin may in every
// project that they see, which is every project.
func (s *server) grantableProjects(v *viewer) ([]apiProject, error) {
	projects, err := v.api.projects()
	if err != nil || v.perms.IsAdmin {
		return projects, err
	}
	var grantable []apiProject
	for _, proj := range projects {
		perms, err := v.api.myPermissions(proj.ID)
		switch {
		case hasCode(err, "project_not_found"):
			// The project went, or left the viewer's sight, since the list.
			continue
		case err != nil:
			return nil, err
		}
		if perms.canInProject("members.manage") {
			grantable = append(grantable, proj)
		}
	}
	return grantable, nil
}

// inviteProblems are the codes of the 403s and 404s of a new invite that
// its form answers with a notice: they're about the roles or the projects
// that the form chose, rather than about whether the viewer may invite.
var inviteProblems = []string{"escalation_denied", "role_not_found", "project_not_found"}

// isInviteProblem reports whether err is one of inviteProblems.
func isInviteProblem(err error) bool {
	e, ok := asAPIError(err)
	return ok && slices.Contains(inviteProblems, e.code)
}

// inviteFailed returns the notice above f, the invite form, whose post of
// chosen failed with err, and the status to answer with. Roles that the
// viewer may not grant, a role or a project that no longer exists, an
// address that's a user's or invited already, and no roles, or too many,
// get a notice that says so, and the address's errors go under it; any
// other error, which the form can't cause, such as a role that it posted
// twice, gets formFailed's.
func (s *server) inviteFailed(w http.ResponseWriter, r *http.Request, err error, f *inviteForm, chosen []string) (*alert, int) {
	const title = "Invite not sent."
	e, ok := asAPIError(err)
	if !ok {
		return s.formFailed(w, r, err, title)
	}
	switch e.code {
	case "escalation_denied":
		return &alert{kind: noticeError, title: title, message: escalationDenied(e, "Granting")}, e.status
	case "role_not_found":
		return &alert{kind: noticeError, title: title, message: "A role that you chose no longer exists. Choose from the roles below and try again."}, e.status
	case "project_not_found":
		return &alert{
			kind: noticeError, title: title,
			message: "A project that you chose no longer exists, or you no longer see it. Choose from the projects below and try again.",
		}, e.status
	case "user_exists":
		f.email.err = "A user has this email address already."
		return &alert{kind: noticeError, title: title, message: fixBelow(1)}, e.status
	case "invite_pending":
		f.email.err = "This address has a pending invite already. Resend it, from the list of invites, instead."
		return &alert{kind: noticeError, title: title, message: fixBelow(1)}, e.status
	}
	errs, others, ok := validationErrors(err)
	if !ok || len(others) > 0 {
		return s.formFailed(w, r, err, title)
	}
	n := setFieldErrors(errs, &f.email)
	if _, ok := errs["grants"]; ok {
		f.rolesErr = "Choose at least one role: a platform role, or a role in a project."
		if len(chosen) > maxInviteGrants {
			f.rolesErr = "Choose at most " + strconv.Itoa(maxInviteGrants) + " roles."
		}
		n++
	}
	if n == 0 || n < len(errs) {
		return s.formFailed(w, r, err, title)
	}
	return &alert{kind: noticeError, title: title, message: fixBelow(n)}, http.StatusUnprocessableEntity
}

// inviteList serves GET /admin/invites: the invites, of the status that
// ?status= names, or every invite, with Invite user.
func (s *server) inviteList(w http.ResponseWriter, r *http.Request, v *viewer) {
	if !v.perms.can("users.invite") {
		s.notAllowed(w, r, v, invitesNotAllowed)
		return
	}
	s.renderInviteList(w, r, v, http.StatusOK, inviteListView{status: inviteFilter(r.URL.Query().Get("status"))})
}

// renderInviteList renders lv, the list of invites, with status, once it
// has the invites from the API: should that fail, it answers with
// failPage. A row's button whose post failed renders the list too, at the
// post's path, which has no page: the theme switch sends the browser back
// to the list instead.
func (s *server) renderInviteList(w http.ResponseWriter, r *http.Request, v *viewer, status int, lv inviteListView) {
	invites, err := v.api.invites(lv.status)
	if err != nil {
		s.failPage(w, r, v, err)
		return
	}
	lv.invites, lv.noEmail = invites, s.emailOff(r)
	p := s.newPage(r, v, "Invites")
	p.path = inviteListPath(lv.status)
	s.render(w, r, status, inviteListPage(p, lv))
}

// newInvite serves GET /admin/invites/new: the form that invites someone.
func (s *server) newInvite(w http.ResponseWriter, r *http.Request, v *viewer) {
	if !v.perms.can("users.invite") {
		s.notAllowed(w, r, v, invitesNotAllowed)
		return
	}
	f, ok := s.loadInviteForm(w, r, v, "", nil)
	if !ok {
		return
	}
	s.render(w, r, http.StatusOK, newInvitePage(s.newPage(r, v, "Invite user"), f))
}

// createInvite serves POST /admin/invites/new: it invites the address,
// with the roles that the form chose, which emails it the invite's link,
// and sends the browser to the list of invites.
func (s *server) createInvite(w http.ResponseWriter, r *http.Request, v *viewer) {
	form, ok := readForm(w, r)
	if !ok {
		return
	}
	if !v.perms.can("users.invite") {
		s.notAllowed(w, r, v, invitesNotAllowed)
		return
	}
	email := strings.TrimSpace(form.Get("email"))
	chosen := postedGrants(form)
	err := v.api.createInvite(email, grantRequests(chosen))
	switch {
	case err == nil:
		s.setFlash(w, alert{
			kind: noticeSuccess, title: "Invite sent.",
			message: "An email with its link is on its way to " + email + ". The link works once, for 7 days.",
		})
		http.Redirect(w, r, invitesPath, http.StatusSeeOther)
		return
	case isUnauthenticated(err):
		s.toSignIn(w, r, true)
		return
	case refused(err) && !isInviteProblem(err):
		s.failPage(w, r, v, err)
		return
	}
	f, ok := s.loadInviteForm(w, r, v, email, chosen)
	if !ok {
		return
	}
	var status int
	f.failed, status = s.inviteFailed(w, r, err, &f, chosen)
	s.render(w, r, status, newInvitePage(s.newPage(r, v, "Invite user"), f))
}

// resendInvite serves POST /admin/invites/{id}/resend: it emails the
// invite again, with a new link, and sends the browser back to the list.
func (s *server) resendInvite(w http.ResponseWriter, r *http.Request, v *viewer) {
	s.changeInvite(w, r, v, v.api.resendInvite, alert{
		kind: noticeSuccess, title: "Invite resent.",
		message: "Its new link works for 7 days. The link of the earlier email no longer works.",
	})
}

// revokeInvite serves POST /admin/invites/{id}/revoke: it revokes the
// invite, whose link then no longer works, and sends the browser back to
// the list.
func (s *server) revokeInvite(w http.ResponseWriter, r *http.Request, v *viewer) {
	s.changeInvite(w, r, v, v.api.revokeInvite, alert{kind: noticeSuccess, title: "Invite revoked.", message: "Its link no longer works."})
}

// changeInvite serves a button of a row of the list of invites: it calls
// change with the ID of the invite that the path has, and sends the
// browser back to the list, with the status that the form posts, and
// done. An invite that's no longer pending gets a notice that says so
// instead, and any other failure, the list, with failure's notice above
// it.
func (s *server) changeInvite(w http.ResponseWriter, r *http.Request, v *viewer, change func(id string) error, done alert) {
	form, ok := readForm(w, r)
	if !ok {
		return
	}
	if !v.perms.can("users.invite") {
		s.notAllowed(w, r, v, invitesNotAllowed)
		return
	}
	status := inviteFilter(form.Get("status"))
	err := change(r.PathValue("id"))
	switch {
	case err == nil:
		s.setFlash(w, done)
	case isUnauthenticated(err):
		s.toSignIn(w, r, true)
		return
	case hasCode(err, "invite_not_pending"), hasCode(err, "invite_not_found"):
		s.setFlash(w, alert{
			kind: noticeInfo, title: "That invite is no longer pending.",
			message: "It's been accepted or revoked, or it has expired, so it can't be resent or revoked.",
		})
	case refused(err):
		s.failPage(w, r, v, err)
		return
	default:
		a, code := s.failure(r, err)
		passRetryAfter(w, err)
		s.renderInviteList(w, r, v, code, inviteListView{status: status, failed: &a})
		return
	}
	http.Redirect(w, r, inviteListPath(status), http.StatusSeeOther) //nolint:gosec // G710: inviteListPath allows only the list's statuses, so the path stays on this site.
}

// acceptPath is the path of the page that accepts an invite, which the
// invite's email links to, with the token in the fragment.
const acceptPath = "/accept-invite"

// acceptView is the page that accepts an invite: while its fragment-token
// element posts the token of the link that opened it, a notice that says
// so, or else that the link is in the email; then the invite that the
// token opens, with the form that accepts it; or, for a link that doesn't
// work, the way to sign in instead.
type acceptView struct {
	// failed is what a post of the page failed with, or nil.
	failed *alert
	// invite is the invite that token opens, or nil before it's open, or
	// once it's failed.
	invite *invitePreview
	token  string
	// signedInAs is the email address of the browser's user, whom
	// accepting signs out, or "".
	signedInAs  string
	displayName formField
	// linkEmail is the field of a request for a sign-in link, which the
	// page has once the link fails, or nil.
	linkEmail *formField
}

// newAcceptView returns the page that accepts an invite, for v, the
// signed-in user, or nil.
func newAcceptView(v *viewer) acceptView {
	av := acceptView{displayName: formField{
		id: "display-name", name: "display_name", label: "Display name", kind: "text", autocomplete: "name",
		hint: "The name that people see, up to 100 characters.", required: true,
	}}
	if v != nil {
		av.signedInAs = v.user.Email
	}
	return av
}

// offerSignIn makes av the page of a link that doesn't work, with failed,
// and the request for a sign-in link, for someone who accepted the invite
// already. renderAccept takes the request away when the master can't email one.
func (av *acceptView) offerSignIn(failed alert) {
	av.failed, av.invite = &failed, nil
	av.linkEmail = &formField{id: "link-email", name: "email", label: "Email", kind: "email", autocomplete: "email", required: true}
}

// invalidInvite is the notice of a link that opens no invite.
var invalidInvite = alert{
	kind: noticeError, title: "This invite link doesn't work.",
	message: "It's been used or revoked, a newer email replaced it, or it has expired. Ask whoever invited you for a new invite, or, if you accepted it, sign in with a link by email below.",
}

// acceptPage serves GET /accept-invite, which the invite's email links to:
// its fragment-token element posts the link's token to POST
// /accept-invite, which shows the invite.
func (s *server) acceptPage(w http.ResponseWriter, r *http.Request, v *viewer) {
	s.render(w, r, http.StatusOK, acceptInvitePage(s.newPage(r, v, "Accept invite"), newAcceptView(v)))
}

// previewInvite serves POST /accept-invite, which the page's script posts
// with the token of the link that opened it (fragment-token.js): the
// invite that it opens, with the form that accepts it, which has the token,
// so that it travels only in posts. A link that doesn't work says so.
func (s *server) previewInvite(w http.ResponseWriter, r *http.Request, v *viewer) {
	form, ok := readForm(w, r)
	if !ok {
		return
	}
	av := newAcceptView(v)
	av.token = form.Get("token")
	status := s.openInvite(w, r, &av)
	s.renderAccept(w, r, v, status, av)
}

// openInvite puts the invite that av's token opens on av, and returns the
// status to answer with. Should the call fail, av says why instead.
func (s *server) openInvite(w http.ResponseWriter, r *http.Request, av *acceptView) int {
	preview, err := s.api(r, "").previewInvite(av.token)
	switch {
	case err == nil:
		av.invite = &preview
		return http.StatusOK
	case hasCode(err, "invalid_or_expired_invite"):
		av.offerSignIn(invalidInvite)
		return http.StatusUnprocessableEntity
	}
	a, status := s.failure(r, err)
	av.failed = &a
	passRetryAfter(w, err)
	return status
}

// acceptInvite serves POST /accept-invite/accept: it accepts the invite,
// which creates the user and signs them in, and sends the browser home,
// with a notice that says how to sign in next time, and which of the
// invite's roles the user didn't get, if any. A user who exists already
// gets the way to sign in instead.
func (s *server) acceptInvite(w http.ResponseWriter, r *http.Request, v *viewer) {
	form, ok := readForm(w, r)
	if !ok {
		return
	}
	av := newAcceptView(v)
	av.token = form.Get("token")
	av.displayName.value = form.Get("display_name")
	res, err := s.api(r, "").acceptInvite(av.token, av.displayName.value)
	if err == nil {
		s.startSession(w, r, res.signInResponse)
		s.setFlash(w, acceptedNotice(res.DroppedGrants, s.emailOff(r)))
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	switch {
	case hasCode(err, "invalid_or_expired_invite"):
		av.offerSignIn(invalidInvite)
		s.renderAccept(w, r, v, http.StatusUnprocessableEntity, av)
		return
	case hasCode(err, "user_exists"):
		av.offerSignIn(alert{
			kind: noticeInfo, title: "You have an account already.",
			message: "A user has the address that this invite is for. Sign in with a link by email below, or ask an admin, if you can't.",
		})
		s.renderAccept(w, r, v, http.StatusConflict, av)
		return
	}
	// The form shows the invite again, with what failed.
	failed, status := s.formFailed(w, r, err, "Invite not accepted.", &av.displayName)
	if st := s.openInvite(w, r, &av); av.invite == nil {
		s.renderAccept(w, r, v, st, av)
		return
	}
	av.failed = failed
	s.renderAccept(w, r, v, status, av)
}

// renderAccept renders av, the page that accepts an invite, with status.
// Its posts render it too, at their paths, which have no page: the theme
// switch sends the browser back to GET /accept-invite instead.
func (s *server) renderAccept(w http.ResponseWriter, r *http.Request, v *viewer, status int, av acceptView) {
	if av.linkEmail != nil && s.emailOff(r) {
		av.linkEmail = nil
		av.failed.message = strings.NewReplacer(
			", or, if you accepted it, sign in with a link by email below.", ". This myLab can't email a sign-in link: email isn't set up.",
			"Sign in with a link by email below, or ask an admin, if you can't.", "This myLab can't email you a sign-in link, since email isn't set up: ask an admin.",
		).Replace(av.failed.message)
	}
	p := s.newPage(r, v, "Accept invite")
	p.path = acceptPath
	s.render(w, r, status, acceptInvitePage(p, av))
}

// maxDroppedListed is how many of the grants that an accepted invite
// dropped its notice names, at most, so that the notice fits in the
// flash's cookie: it counts the others.
const maxDroppedListed = 3

// acceptedNotice returns the notice of an invite that was accepted, whose
// grants dropped the user doesn't hold, since the inviter could no longer
// give them. noEmail says that the master can't email a sign-in link.
func acceptedNotice(dropped []inviteGrant, noEmail bool) alert {
	nextTime := "Next time, sign in with a link by email."
	if noEmail {
		nextTime = "Email isn't set up on this myLab, so once you sign out, you can't sign in with a link until it is."
	}
	if len(dropped) == 0 {
		return alert{kind: noticeSuccess, title: "Invite accepted.", message: "You're signed in. " + nextTime}
	}
	var names []string
	for i, g := range dropped {
		if len(dropped) > maxDroppedListed && i == maxDroppedListed-1 {
			names = append(names, strconv.Itoa(len(dropped)-i)+" more")
			break
		}
		names = append(names, g.phrase())
	}
	them := "them"
	if len(dropped) == 1 {
		them = "it"
	}
	return alert{
		kind: noticeWarning, title: "Invite accepted, without some of its roles.",
		message: "You're signed in, but whoever invited you can no longer grant " + andList(names) +
			", so you don't hold " + them + ". " + nextTime,
	}
}
