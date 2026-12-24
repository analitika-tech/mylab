package web

import (
	"cmp"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/analitika-tech/mylab/internal/platform/tokenpresets"
)

// The personal access tokens' pages (UI-46): the Tokens section of the
// account page, Create token's form, and Revoke's, for the user's own
// tokens; and the Tokens section of a user's page, with Revoke's form, for
// those who administer users (LATER-01's API).

const (
	// newPATCookie carries a personal access token that was just created,
	// from Create token's post to the account page, which shows it once
	// and deletes the cookie. It's sealed as newTokenCookie is, with its
	// own name as the additional data, so the token is never in the
	// browser in the clear but on that one page.
	newPATCookie = "new_pat"
	// newPATMaxAge is how long a new token waits for its page, in
	// seconds: the browser follows the redirect at once.
	newPATMaxAge = 60
	// tokensAnchor is the id of the account page's Tokens section, where
	// Create token's and Revoke's posts send the browser back to.
	tokensAnchor = "tokens"
	// customPermissions is the value of the permissions' choice that
	// takes the checked permissions, rather than a preset's.
	customPermissions = "custom"
	// expiryOnDate is the expiry's choice that takes the date field.
	expiryOnDate = "date"
)

// The statuses of a personal access token.
const (
	patActive  = "active"
	patExpired = "expired"
	patRevoked = "revoked"
)

// apiPAT is a personal access token, as the API shows it, without the
// token itself, which only its creation's answer shows.
type apiPAT struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// Permissions are the project permissions of the catalog that it may
	// use, sorted, and ProjectIDs the projects in which it works, one or
	// more: a token works per project.
	Permissions []string  `json:"permissions"`
	ProjectIDs  []string  `json:"project_ids"`
	ExpiresAt   time.Time `json:"expires_at"`
	Status      string    `json:"status"`
	CreatedAt   time.Time `json:"created_at"`
	// LastUsedAt and LastUsedIP are of the last request that used it, or
	// nil before its first.
	LastUsedAt *time.Time `json:"last_used_at"`
	LastUsedIP *string    `json:"last_used_ip"`
	RevokedAt  *time.Time `json:"revoked_at"`
	// RevokedReason is revoked_by_user, revoked_by_admin, user_disabled or
	// user_removed, or nil.
	RevokedReason *string `json:"revoked_reason"`
	RevokedBy     *string `json:"revoked_by"`
}

// apiCreatedPAT is a personal access token that was just created, with the
// token, which the API shows this once.
type apiCreatedPAT struct {
	apiPAT
	Token string `json:"token"`
}

// createPATRequest is the body of POST /me/tokens. The API requires
// ProjectIDs: a form without them is refused before the call.
type createPATRequest struct {
	Name        string    `json:"name"`
	Permissions []string  `json:"permissions"`
	ProjectIDs  []string  `json:"project_ids,omitempty"`
	ExpiresAt   time.Time `json:"expires_at"`
}

// myTokensAPIPath is the path, in the API, of the user's own tokens, and
// userTokensAPIPath that of the tokens of the user with id.
const myTokensAPIPath = "/me/tokens"

func userTokensAPIPath(id string) string { return apiUserPath(id) + "/tokens" }

// myTokens returns the signed-in user's tokens: the active ones, and those
// that ended in the last 30 days, in the order of their creation.
func (c *apiClient) myTokens() ([]apiPAT, error) {
	return listAll[apiPAT](c, myTokensAPIPath)
}

// myToken returns the signed-in user's token with id. Another user's, or
// one that doesn't exist, is a 404 token_not_found.
func (c *apiClient) myToken(id string) (apiPAT, error) {
	var t apiPAT
	err := c.call(http.MethodGet, myTokensAPIPath+"/"+url.PathEscape(id), nil, &t)
	return t, err
}

// createMyToken creates a token of the signed-in user's.
func (c *apiClient) createMyToken(in createPATRequest) (apiCreatedPAT, error) {
	var t apiCreatedPAT
	err := c.call(http.MethodPost, myTokensAPIPath, in, &t)
	return t, err
}

// revokeMyToken revokes the signed-in user's token with id.
func (c *apiClient) revokeMyToken(id string) error {
	return c.call(http.MethodDelete, myTokensAPIPath+"/"+url.PathEscape(id), nil, nil)
}

// userTokens returns the tokens of the user with id, as myTokens does.
func (c *apiClient) userTokens(id string) ([]apiPAT, error) {
	return listAll[apiPAT](c, userTokensAPIPath(id))
}

// revokeUserToken revokes the token with tokenID of the user with id.
func (c *apiClient) revokeUserToken(id, tokenID string) error {
	return c.call(http.MethodDelete, userTokensAPIPath(id)+"/"+url.PathEscape(tokenID), nil, nil)
}

// statusOf returns how the token's status shows: an ended token says why.
func (t apiPAT) statusOf() (status, string) {
	switch t.Status {
	case patActive:
		return statusSuccess, "Active"
	case patExpired:
		return statusInactive, "Expired"
	case patRevoked:
		if t.RevokedReason != nil {
			switch *t.RevokedReason {
			case "revoked_by_admin":
				return statusInactive, "Revoked by an admin"
			case "user_disabled":
				return statusInactive, "Revoked: user disabled"
			case "user_removed":
				return statusInactive, "Revoked: user removed"
			}
		}
		return statusInactive, "Revoked"
	}
	return statusInactive, t.Status
}

// active reports whether the token still works, so that it may be revoked.
func (t apiPAT) active() bool { return t.Status == patActive }

// permissionsLabel counts the token's permissions.
func (t apiPAT) permissionsLabel() string {
	return plural(len(t.Permissions), "permission", "permissions")
}

// permissionsList returns the token's permissions, as a list in a
// sentence.
func (t apiPAT) permissionsList() string { return strings.Join(t.Permissions, ", ") }

// lastUsedLabel says when, and from which IP address, a request last used
// the token, or that none has.
func (t apiPAT) lastUsedLabel() string {
	if t.LastUsedAt == nil {
		return "Never"
	}
	if ip := t.lastUsedIP(); ip != "" {
		return formatTime(*t.LastUsedAt) + " UTC, from " + ip
	}
	return formatTime(*t.LastUsedAt) + " UTC"
}

// lastUsedIP returns the IP address of the request that last used the
// token, or "".
func (t apiPAT) lastUsedIP() string {
	if t.LastUsedIP == nil {
		return ""
	}
	return *t.LastUsedIP
}

// projectsLabel returns the token's projects, by their names in names, or
// their IDs for those that the viewer doesn't see.
func (t apiPAT) projectsLabel(names map[string]string) string {
	labels := make([]string, len(t.ProjectIDs))
	for i, id := range t.ProjectIDs {
		labels[i] = cmp.Or(names[id], id)
	}
	return strings.Join(labels, ", ")
}

// myTokenRevokePath returns the path of the form that revokes the user's
// own token with id, and userTokenRevokePath that of the form that revokes
// the token with tokenID of the user u.
func myTokenRevokePath(id string) string { return "/account/tokens/" + url.PathEscape(id) + "/revoke" }

func (u apiManagedUser) tokenRevokePath(tokenID string) string {
	return u.path() + "/tokens/" + url.PathEscape(tokenID) + "/revoke"
}

// tokenRow is a row of a list of tokens: the token, its projects' names,
// and the path of the form that revokes it, or "" when the row has no
// Revoke.
type tokenRow struct {
	token      apiPAT
	projects   string
	revokePath string
}

// rowName is what screen readers read after the label of the row's Revoke
// link, which tells the rows' links apart (docs/GUIDE.md).
func (r tokenRow) rowName() string { return " the token " + r.token.Name }

// tokenRows returns the rows of tokens, whose projects' names are in
// names, each with the path that revokePath gives an active one, when it's
// not nil.
func tokenRows(tokens []apiPAT, names map[string]string, revokePath func(apiPAT) string) []tokenRow {
	rows := make([]tokenRow, len(tokens))
	for i, t := range tokens {
		rows[i] = tokenRow{token: t, projects: t.projectsLabel(names)}
		if revokePath != nil && t.active() {
			rows[i].revokePath = revokePath(t)
		}
	}
	return rows
}

// projectNames returns the names of the projects that the viewer sees, by
// their IDs.
func projectNames(projects []apiProject) map[string]string {
	names := make(map[string]string, len(projects))
	for _, p := range projects {
		names[p.ID] = p.Name
	}
	return names
}

// newPAT is a token that was just created, in its cookie: its user, so
// that no other user's page shows it, its ID, its name and the token.
type newPAT struct {
	UserID string `json:"u"`
	ID     string `json:"i"`
	Name   string `json:"n"`
	Token  string `json:"t"`
}

// takeNewPAT returns the token that r's cookie carries for the user u, if
// it has one, and deletes the cookie, so that the token shows once: a
// reload doesn't show it again.
func (s *server) takeNewPAT(w http.ResponseWriter, r *http.Request, u apiUser) *newPAT {
	c, err := r.Cookie(s.cookieName(newPATCookie))
	if err != nil {
		return nil
	}
	http.SetCookie(w, s.cookie(newPATCookie, "", -1))
	var t newPAT
	if !s.open(newPATCookie, c.Value, &t) || t.UserID != u.ID {
		return nil
	}
	return &t
}

// tokensView is the account page's Tokens section: the user's tokens, the
// token that was just created, if the page shows it, and the master's URL,
// which the help on using it shows.
type tokensView struct {
	rows      []tokenRow
	created   *newPAT
	publicURL string
}

// expiryChoicesPAT are how long a new token may work, in days, or until a
// date, with 90 days the default.
var expiryChoicesPAT = []selectOption{
	{value: "30", label: "30 days"},
	{value: "90", label: "90 days"},
	{value: "180", label: "180 days"},
	{value: "366", label: "366 days, the most"},
	{value: expiryOnDate, label: "On a date"},
}

// tokenForm is Create token's form, with what was posted, and what's wrong
// with it. A token works per project (LATER-01, the user's rule of
// 2026-12-17): its projects come first, and the permissions offered are
// the project permissions that the user holds in every one of them.
type tokenForm struct {
	name      formField
	expires   selectField
	expiresOn formField
	// projects are a checkbox for each project that the user sees, with
	// those that were posted checked, and projectsErr what's wrong with
	// them, or "".
	projects    []checkField
	projectsErr string
	// chosen are the IDs of the checked projects, whose permissions the
	// checkboxes offer.
	chosen        []string
	permissionSet radioField
	// groups are the project permissions that the user holds in each of
	// the chosen projects, by the catalog's groups, with those that were
	// posted checked.
	groups []permissionGroup
	// permissionsErr says what's wrong with the permissions, or is "".
	permissionsErr string
	notice         *alert
}

// The ids of the permissions' checkboxes' fieldset and of its error, and
// of the projects' checkboxes' fieldset and of its error, which their
// fieldsets' aria-describedby name.
const (
	tokenPermissionsID    = "token-permissions"
	tokenPermissionsErrID = "token-permissions-error"
	tokenProjectsID       = "token-projects"
	tokenProjectsHintID   = "token-projects-hint"
	tokenProjectsErrID    = "token-projects-error"
)

// presetChoices are the choices of the token's permissions: each preset,
// which says what it's for and what it holds, then the checked ones.
func presetChoices() []radioChoice {
	var choices []radioChoice
	for _, p := range tokenpresets.All() {
		choices = append(choices, radioChoice{
			value: p.Name, label: "Preset: " + p.Name,
			hint: p.Description + ". Its permissions: " + strings.Join(p.Permissions, ", ") + ".",
		})
	}
	return append(choices, radioChoice{
		value: customPermissions, label: "The permissions checked below",
		hint: "Only those that you hold in every one of the token's projects are offered.",
	})
}

// newTokenForm returns Create token's form, with form's values, the posted
// ones, the query's or none, offering the project permissions of catalog
// in held, and the projects. When the user sees one project alone, and
// none is checked, it's checked.
func newTokenForm(form url.Values, catalog []apiPermission, held []string, projects []apiProject) tokenForm {
	f := tokenForm{
		name: formField{
			id: "token-name", name: "name", label: "Name", kind: "text", value: form.Get("name"), autocomplete: "off",
			hint: "What you call it, such as ci: up to 100 characters, which none of your active tokens has.", required: true,
		},
		expires: selectField{
			id: "token-expires", name: "expires", label: "Expires in", options: expiryChoicesPAT,
			value: cmp.Or(form.Get("expires"), "90"),
			hint:  "No token lives forever. A week before it expires, you get an email.",
		},
		expiresOn: formField{
			id: "token-expires-on", name: "expires_on", label: "Expiry date", kind: "date", value: form.Get("expires_on"),
			hint: "With On a date: the token expires at 00:00 UTC that day, 1 to 366 days from now.",
		},
		chosen: chosenProjectIDs(form, projects),
		permissionSet: radioField{
			id: "token-permission-set", name: "preset", label: "Permissions", choices: presetChoices(),
			value: cmp.Or(form.Get("preset"), customPermissions),
			hint:  "On each request, the token may do only what both these and your permissions at the time allow, in its projects.",
		},
	}
	for _, p := range projects {
		f.projects = append(f.projects, checkField{
			id: "token-project-" + p.ID, name: "project_ids", value: p.ID, checked: slices.Contains(f.chosen, p.ID),
		})
	}
	f.groups = keepHeld(groupPermissions(catalog, scopeProject, form["permissions"], false), held)
	return f
}

// chosenProjectIDs returns the IDs of the projects that form checks, or,
// when it checks none and the user sees one project alone, that one's.
func chosenProjectIDs(form url.Values, projects []apiProject) []string {
	if ids := form["project_ids"]; len(ids) > 0 {
		return ids
	}
	if len(projects) == 1 {
		return []string{projects[0].ID}
	}
	return nil
}

// keepHeld returns groups with only the permissions in held, and without
// the groups left empty.
func keepHeld(groups []permissionGroup, held []string) []permissionGroup {
	var out []permissionGroup
	for _, g := range groups {
		var kept []permissionItem
		for _, p := range g.permissions {
			if slices.Contains(held, p.Name) {
				kept = append(kept, p)
			}
		}
		if kept != nil {
			out = append(out, permissionGroup{label: g.label, permissions: kept})
		}
	}
	return out
}

// projectLabel returns the name of the project whose checkbox is c.
func (f tokenForm) projectLabel(c checkField, names map[string]string) string {
	return cmp.Or(names[c.value], c.value)
}

// permissionsDescribedBy and projectsDescribedBy return the id of what
// describes the checkboxes of the permissions and of the projects: their
// error, or else the projects' hint.
func (f tokenForm) permissionsDescribedBy() string {
	if f.permissionsErr != "" {
		return tokenPermissionsErrID
	}
	return ""
}

func (f tokenForm) projectsDescribedBy() string {
	if f.projectsErr != "" {
		return tokenProjectsErrID
	}
	return tokenProjectsHintID
}

// fieldErrors counts the form's errors.
func (f *tokenForm) fieldErrors() int {
	n := 0
	for _, e := range []string{f.name.err, f.expires.err, f.expiresOn.err, f.projectsErr, f.permissionSet.err, f.permissionsErr} {
		if e != "" {
			n++
		}
	}
	return n
}

// request returns the API's body of the form's post, with the expiry from
// now, or false, with the fields' errors set, when what was posted can't
// be sent: an expiry that isn't one of the form's, a date that isn't one,
// no project, a preset that doesn't exist, or no permission checked.
func (f *tokenForm) request(form url.Values, now time.Time) (createPATRequest, bool) {
	in := createPATRequest{Name: f.name.value, ProjectIDs: form["project_ids"]}
	ok := true
	switch v := f.expires.value; {
	case v == expiryOnDate:
		day, err := time.Parse(time.DateOnly, strings.TrimSpace(f.expiresOn.value))
		if err != nil {
			f.expiresOn.err = "Expiry date must be a date, such as " + now.AddDate(0, 3, 0).UTC().Format(time.DateOnly) + "."
			ok = false
		}
		in.ExpiresAt = day.UTC()
	case slices.ContainsFunc(f.expires.options, func(o selectOption) bool { return o.value == v }):
		days, _ := strconv.Atoi(v)
		in.ExpiresAt = now.Add(time.Duration(days) * 24 * time.Hour).UTC().Truncate(time.Second)
	default:
		f.expires.err = "Choose when the token expires."
		ok = false
	}
	if len(in.ProjectIDs) == 0 {
		f.projectsErr = "Check at least one project: a token works only in its projects."
		ok = false
	}
	if f.permissionSet.value == customPermissions {
		in.Permissions = form["permissions"]
		if len(in.Permissions) == 0 {
			f.permissionsErr = "Check at least one permission, or choose a preset."
			ok = false
		}
	} else if p, found := tokenpresets.Lookup(f.permissionSet.value); found {
		in.Permissions = p.Permissions
	} else {
		f.permissionSet.err = "Choose a preset, or the permissions checked below."
		ok = false
	}
	return in, ok
}

// placeErrors puts the API's refusal of the form's post, err, under the
// form's fields, and reports whether it did: a field that the form hasn't
// leaves it to the caller.
func (f *tokenForm) placeErrors(err error) bool {
	e, ok := asAPIError(err)
	if !ok {
		return false
	}
	named := func() string {
		var names []string
		for _, d := range e.fields {
			names = append(names, d.Message)
		}
		return strings.Join(names, ", ")
	}
	// A preset's permissions are the preset's fault, the checked ones the
	// checkboxes'.
	permissionsErr := func(msg string) {
		if f.permissionSet.value != customPermissions {
			f.permissionSet.err = msg
			return
		}
		f.permissionsErr = msg
	}
	switch e.code {
	case "token_name_taken":
		f.name.err = "One of your active tokens has this name: choose another, or revoke that one."
		return true
	case "token_permission_not_held":
		permissionsErr("You don't hold these permissions in each of the token's projects now: " + named() + ".")
		return true
	case "token_permission_not_allowed":
		permissionsErr("A token holds project permissions alone, and these aren't: " + named() + ".")
		return true
	case "token_project_invalid":
		f.projectsErr = "Check one or more projects that you see: you don't see some of the checked ones any more."
		return true
	case "validation_failed":
	default:
		return false
	}
	placed := false
	for _, d := range e.fields {
		name, _ := strings.CutPrefix(d.Location, "body.")
		switch {
		case name == "name":
			f.name.err = fieldError(f.name.label, d.Message)
		case name == "expires_at":
			if f.expires.value == expiryOnDate {
				f.expiresOn.err = "Expiry date must be 1 to 366 days from now."
			} else {
				f.expires.err = "Choose when the token expires: 1 to 366 days from now."
			}
		case name == "permissions" || strings.HasPrefix(name, "permissions["):
			permissionsErr("Check at least one permission of the catalog.")
		case name == "project_ids" || strings.HasPrefix(name, "project_ids["):
			f.projectsErr = "Check 1 to 100 projects that you see."
		default:
			return false
		}
		placed = true
	}
	return placed
}

// tokenFormView is Create token's page: the form, and the projects' names,
// for their checkboxes' labels.
type tokenFormView struct {
	form  tokenForm
	names map[string]string
}

// heldPermissions returns the project permissions that the viewer holds in
// each of the projects with the IDs, every one for an admin, or none for
// no projects.
func (s *server) heldPermissions(v *viewer, catalog []apiPermission, projectIDs []string) ([]string, error) {
	var held []string
	if len(projectIDs) == 0 {
		return nil, nil
	}
	if v.perms.IsAdmin {
		for _, p := range catalog {
			if p.Scope == scopeProject {
				held = append(held, p.Name)
			}
		}
		return held, nil
	}
	for i, id := range projectIDs {
		perms, err := v.api.myPermissions(id)
		switch {
		case hasCode(err, "project_not_found"):
			// One that the user doesn't see any more offers nothing, and
			// the API refuses it.
			return nil, nil
		case err != nil:
			return nil, err
		}
		var in []string
		if perms.Project != nil {
			in = perms.Project.Permissions
		}
		if i == 0 {
			held = slices.Clone(in)
			continue
		}
		held = slices.DeleteFunc(held, func(p string) bool { return !slices.Contains(in, p) })
	}
	return held, nil
}

// loadTokenForm returns Create token's page, with form's values, or false
// when a call failed, which it answers with failPage.
func (s *server) loadTokenForm(w http.ResponseWriter, r *http.Request, v *viewer, form url.Values) (tokenFormView, bool) {
	catalog, err := v.api.permissions()
	var projects []apiProject
	if err == nil {
		projects, err = v.api.projects()
	}
	var held []string
	if err == nil {
		held, err = s.heldPermissions(v, catalog, chosenProjectIDs(form, projects))
	}
	if err != nil {
		s.failPage(w, r, v, err)
		return tokenFormView{}, false
	}
	return tokenFormView{form: newTokenForm(form, catalog, held, projects), names: projectNames(projects)}, true
}

// renderTokenForm renders Create token's page with status.
func (s *server) renderTokenForm(w http.ResponseWriter, r *http.Request, v *viewer, status int, fv tokenFormView) {
	p := s.newPage(r, v, "Create token")
	p.path = "/account/tokens/new"
	s.render(w, r, status, newTokenPage(p, fv))
}

// newToken serves GET /account/tokens/new: the form that creates a
// personal access token. Show their permissions sends the form back here,
// as the query, so that the permissions offered are those of the checked
// projects, without JavaScript; its other values stay.
func (s *server) newToken(w http.ResponseWriter, r *http.Request, v *viewer) {
	fv, ok := s.loadTokenForm(w, r, v, r.URL.Query())
	if !ok {
		return
	}
	s.renderTokenForm(w, r, v, http.StatusOK, fv)
}

// createToken serves POST /account/tokens/new: it creates the token, and
// goes to the account page's Tokens section, which shows it once, from a
// sealed cookie, so that the token is never in a URL, and a reload neither
// shows it again nor creates another.
func (s *server) createToken(w http.ResponseWriter, r *http.Request, v *viewer) {
	form, ok := readForm(w, r)
	if !ok {
		return
	}
	fv, ok := s.loadTokenForm(w, r, v, form)
	if !ok {
		return
	}
	f := &fv.form
	in, valid := f.request(form, time.Now())
	status := http.StatusUnprocessableEntity
	if valid {
		t, err := v.api.createMyToken(in)
		if err == nil {
			value, err := s.seal(newPATCookie, newPAT{UserID: v.user.ID, ID: t.ID, Name: t.Name, Token: t.Token})
			if err != nil {
				s.log.Error("can't seal a personal access token", "error", err.Error())
				http.Error(w, "Internal server error", http.StatusInternalServerError)
				return
			}
			http.SetCookie(w, s.cookie(newPATCookie, value, newPATMaxAge))
			http.Redirect(w, r, "/account#"+tokensAnchor, http.StatusSeeOther)
			return
		}
		switch {
		case isUnauthenticated(err):
			s.toSignIn(w, r, true)
			return
		case hasCode(err, "token_limit_reached"):
			f.notice = &alert{kind: noticeError, title: "Token not created.",
				message: "You have 50 active tokens, the most that a user may have: revoke one first."}
		case f.placeErrors(err):
			f.notice = &alert{kind: noticeError, title: "Token not created.", message: fixBelow(f.fieldErrors())}
			if e, ok := asAPIError(err); ok {
				status = e.status
			}
		default:
			f.notice, status = s.formFailed(w, r, err, "Token not created.")
		}
	} else {
		f.notice = &alert{kind: noticeError, title: "Token not created.", message: fixBelow(f.fieldErrors())}
	}
	s.renderTokenForm(w, r, v, status, fv)
}

// revokeTokenView is the form that revokes a token: the token, its
// projects' names, the path that the form posts to, and the page that
// Cancel goes back to. owner names the token's user on a user's page, or
// is "" for the viewer's own.
type revokeTokenView struct {
	token          apiPAT
	projects       string
	action, cancel string
	owner          string
}

// revokeMyTokenForm serves GET /account/tokens/{id}/revoke: the page that
// asks to confirm, which shows the token.
func (s *server) revokeMyTokenForm(w http.ResponseWriter, r *http.Request, v *viewer) {
	t, err := v.api.myToken(r.PathValue("id"))
	var projects []apiProject
	if err == nil {
		projects, err = v.api.projects()
	}
	switch {
	case hasCode(err, "token_not_found"):
		s.notFound(w, r, v)
		return
	case err != nil:
		s.failPage(w, r, v, err)
		return
	}
	if !t.active() {
		s.setFlash(w, alert{kind: noticeInfo, title: "That token has ended already."})
		http.Redirect(w, r, "/account#"+tokensAnchor, http.StatusSeeOther)
		return
	}
	rv := revokeTokenView{
		token: t, projects: t.projectsLabel(projectNames(projects)), action: myTokenRevokePath(t.ID),
		cancel: "/account#" + tokensAnchor,
	}
	s.render(w, r, http.StatusOK, revokeTokenPage(s.newPage(r, v, "Revoke token"), rv))
}

// revokeMyToken serves POST /account/tokens/{id}/revoke: it revokes the
// token, and goes back to the account page's Tokens section.
func (s *server) revokeMyToken(w http.ResponseWriter, r *http.Request, v *viewer) {
	err := v.api.revokeMyToken(r.PathValue("id"))
	switch {
	case isUnauthenticated(err):
		s.toSignIn(w, r, true)
		return
	case hasCode(err, "token_not_found"):
		s.setFlash(w, alert{kind: noticeInfo, title: "That token has ended already."})
	case err != nil:
		s.failPage(w, r, v, err)
		return
	default:
		s.setFlash(w, alert{kind: noticeSuccess, title: "Token revoked.",
			message: "Every request with it fails from the next one on, and the streams that it opened end within a minute."})
	}
	http.Redirect(w, r, "/account#"+tokensAnchor, http.StatusSeeOther)
}

// findUserToken returns the token with the path's {token_id} of the user
// u, which it looks for in the user's list, since the API has no call for
// one of another user's tokens: a 404 page answers one that isn't there.
func (s *server) findUserToken(w http.ResponseWriter, r *http.Request, v *viewer, u apiManagedUser) (apiPAT, bool) {
	tokens, err := v.api.userTokens(u.ID)
	if err != nil {
		s.failPage(w, r, v, err)
		return apiPAT{}, false
	}
	for _, t := range tokens {
		if t.ID == r.PathValue("token_id") {
			return t, true
		}
	}
	s.notFound(w, r, v)
	return apiPAT{}, false
}

// mayRevokeUserTokens reports whether v may revoke the tokens of the user
// in uv, and answers the 403 page when they may not: as for the user's
// other changes, users.manage, and the escalation rule (DESIGN §7.3).
func (s *server) mayRevokeUserTokens(w http.ResponseWriter, r *http.Request, v *viewer, uv userView) bool {
	if uv.canChange {
		return true
	}
	if uv.notice != nil {
		s.notAllowed(w, r, v, uv.notice.title+" "+uv.notice.message)
		return false
	}
	s.notAllowed(w, r, v, usersManageNotAllowed)
	return false
}

// usersManageNotAllowed is the 403 page's message for a change of a user
// without users.manage.
const usersManageNotAllowed = "Changing users requires the permission users.manage."

// revokeUserTokenForm serves GET /admin/users/{id}/tokens/{token_id}/revoke:
// the page that asks to confirm, which shows the token and its user.
func (s *server) revokeUserTokenForm(w http.ResponseWriter, r *http.Request, v *viewer) {
	if !v.perms.can("users.manage") {
		s.notAllowed(w, r, v, usersManageNotAllowed)
		return
	}
	uv, ok := s.loadUserView(w, r, v, nil)
	if !ok || !s.mayRevokeUserTokens(w, r, v, uv) {
		return
	}
	t, ok := s.findUserToken(w, r, v, uv.user)
	if !ok {
		return
	}
	if !t.active() {
		s.setFlash(w, alert{kind: noticeInfo, title: "That token has ended already."})
		http.Redirect(w, r, uv.user.path()+"#"+tokensAnchor, http.StatusSeeOther) //nolint:gosec // G710: userPath escapes the ID, so the path stays below /admin/users/ on this site.
		return
	}
	projects, err := v.api.projects()
	if err != nil {
		s.failPage(w, r, v, err)
		return
	}
	rv := revokeTokenView{
		token: t, projects: t.projectsLabel(projectNames(projects)), action: uv.user.tokenRevokePath(t.ID),
		cancel: uv.user.path() + "#" + tokensAnchor, owner: uv.user.name(),
	}
	s.render(w, r, http.StatusOK, revokeTokenPage(s.newPage(r, v, "Revoke token"), rv))
}

// revokeUserToken serves POST /admin/users/{id}/tokens/{token_id}/revoke:
// it revokes the user's token, and goes back to the user's page.
func (s *server) revokeUserToken(w http.ResponseWriter, r *http.Request, v *viewer) {
	if !v.perms.can("users.manage") {
		s.notAllowed(w, r, v, usersManageNotAllowed)
		return
	}
	id := r.PathValue("id")
	err := v.api.revokeUserToken(id, r.PathValue("token_id"))
	switch {
	case isUnauthenticated(err):
		s.toSignIn(w, r, true)
		return
	case hasCode(err, "token_not_found"):
		s.setFlash(w, alert{kind: noticeInfo, title: "That token has ended already."})
	case err != nil:
		s.failPage(w, r, v, err)
		return
	default:
		s.setFlash(w, alert{kind: noticeSuccess, title: "Token revoked.",
			message: "Every request with it fails from the next one on, and the streams that it opened end within a minute."})
	}
	http.Redirect(w, r, userPath(id)+"#"+tokensAnchor, http.StatusSeeOther) //nolint:gosec // G710: userPath escapes the ID, so the path stays below /admin/users/ on this site.
}
