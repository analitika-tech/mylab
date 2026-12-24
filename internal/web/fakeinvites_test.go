package web

import (
	"cmp"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	// fakeInviteTTL is how long the link of an invite works, from when it
	// was sent, or last resent.
	fakeInviteTTL = 7 * 24 * time.Hour
	// fakeMaxResends is how many times an invite may be resent, after
	// which, as the API's limit of 5 a day, a resend gets a 429.
	fakeMaxResends = 5
)

// The tokens of invites' links that the fake answers with a failure: a
// 429, which says to try again in 42 seconds, and a 500.
const (
	limitedInvite = "mli_limited"
	brokenInvite  = "mli_broken"
)

// fakeInvite is an invite of fakeAPI.
type fakeInvite struct {
	id, email string
	// inviter is the email of the user who sent it.
	inviter string
	// status is pending, accepted or revoked. A pending invite whose link
	// has expired shows as expired.
	status string
	// grants are the roles that the invite gives.
	grants           []fakeGrant
	created, expires time.Time
	// token is the token of the invite's link, which works while the
	// invite is pending, until expires; resent counts its new links.
	token  string
	resent int
}

// fakeGrant is a role that a fake invite gives, by name: on the platform,
// for a project of "", or else in the project with that ID.
type fakeGrant struct {
	project, role string
}

// shownStatus returns the invite's status as the API shows it: expired for
// a pending invite whose link has expired.
func (inv *fakeInvite) shownStatus() string {
	if inv.status == "pending" && !time.Now().Before(inv.expires) {
		return "expired"
	}
	return inv.status
}

// addInvite adds an invite of email, which inviter sent at created, with
// grants, and returns it: it's pending, and its link works for
// fakeInviteTTL.
func (f *fakeAPI) addInvite(email, inviter string, created time.Time, grants ...fakeGrant) *fakeInvite {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.addInviteLocked(email, inviter, created, grants)
}

func (f *fakeAPI) addInviteLocked(email, inviter string, created time.Time, grants []fakeGrant) *fakeInvite {
	f.nextID++
	inv := &fakeInvite{
		id: fmt.Sprintf("inv-%04d", len(f.invites)+1), email: email, inviter: inviter, status: "pending",
		grants: grants, created: created, expires: created.Add(fakeInviteTTL), token: fmt.Sprintf("mli_invite%d", f.nextID),
	}
	f.invites = append(f.invites, inv)
	return inv
}

// projectLocked returns the project with id, or nil if there's none.
func (f *fakeAPI) projectLocked(id string) *fakeProject {
	for _, p := range f.projects {
		if p.id == id {
			return p
		}
	}
	return nil
}

// roleLocked returns the role with id, or nil if there's none.
func (f *fakeAPI) roleLocked(id string) *fakeRole {
	for _, r := range f.roles {
		if r.id == id {
			return r
		}
	}
	return nil
}

// grantsLocked returns grants as the API shows them, platform roles first,
// then by project name and role name: without those in projects that the
// user with email doesn't see, unless email is "", for the invitee.
func (f *fakeAPI) grantsLocked(grants []fakeGrant, email string) []map[string]any {
	projectName := func(g fakeGrant) string {
		if p := f.projectLocked(g.project); p != nil {
			return p.name
		}
		return ""
	}
	sorted := slices.Clone(grants)
	slices.SortFunc(sorted, func(a, b fakeGrant) int {
		return cmp.Or(strings.Compare(projectName(a), projectName(b)), strings.Compare(a.role, b.role))
	})
	items := []map[string]any{}
	for _, g := range sorted {
		item := map[string]any{"project_id": nil, "project_name": nil, "role_id": "", "role_name": g.role}
		if r := f.roleNamedLocked(g.role); r != nil {
			item["role_id"] = r.id
		}
		if g.project != "" {
			p := f.projectLocked(g.project)
			if p == nil || email != "" && f.visibleProjectLocked(email, p.id) == nil {
				continue
			}
			item["project_id"], item["project_name"] = p.id, p.name
		}
		items = append(items, item)
	}
	return items
}

// inviteJSONLocked returns inv as the API shows it to the user with email:
// only a pending invite has grants.
func (f *fakeAPI) inviteJSONLocked(inv *fakeInvite, email string) map[string]any {
	status := inv.shownStatus()
	grants := []map[string]any{}
	if status == "pending" {
		grants = f.grantsLocked(inv.grants, email)
	}
	return map[string]any{
		"id": inv.id, "email": inv.email, "status": status, "grants": grants, "expires_at": inv.expires,
		"resent_count": inv.resent, "created_at": inv.created, "created_by": fakeUserID(inv.inviter),
	}
}

// mayGrantLocked reports whether the user with email may give g, as the
// API decides when it creates an invite, and again when the invite is
// accepted: they must hold every permission of g's role, on the platform,
// or, in g's project, which they must see, along with members.manage.
func (f *fakeAPI) mayGrantLocked(email string, g fakeGrant) bool {
	lacks := func(held []string) func(string) bool {
		return func(perm string) bool { return !slices.Contains(held, perm) }
	}
	if g.project == "" {
		r := f.roleNamedLocked(g.role)
		return r != nil && !slices.ContainsFunc(r.permissions, lacks(f.platformPermissionsLocked(email)))
	}
	p := f.visibleProjectLocked(email, g.project)
	if p == nil {
		return false
	}
	held := f.projectPermissionsLocked(email, p)
	return slices.Contains(held, "members.manage") && !slices.ContainsFunc(f.projectRolePermissionsLocked(g.role), lacks(held))
}

// serveInvites answers the operations of the invites, of the user with
// email, who is "" for a caller without a session: POST /invites/preview
// and /invites/accept, which anyone may call; and, for holders of
// users.invite, GET and POST /invites, and when id isn't "", DELETE
// /invites/{id} and POST /invites/{id}/resend.
func (f *fakeAPI) serveInvites(w http.ResponseWriter, r *http.Request, email, id string, body []byte) {
	var in map[string]string
	switch op := r.Method + " " + id; op {
	case "POST preview", "POST accept":
		_ = json.Unmarshal(body, &in)
		switch in["token"] {
		case limitedInvite:
			w.Header().Set("Retry-After", "42")
			writeProblem(w, http.StatusTooManyRequests, "rate_limited", "too many requests: try again later")
		case brokenInvite:
			writeProblem(w, http.StatusInternalServerError, "internal", "internal server error")
		default:
			if op == "POST preview" {
				f.previewInvite(w, in["token"])
			} else {
				f.acceptInvite(w, in["token"], in["display_name"])
			}
		}
		return
	}
	if email == "" {
		writeUnauthenticated(w)
		return
	}
	if !slices.Contains(f.platformPermissionsLocked(email), "users.invite") {
		writePermissionDenied(w, "users.invite")
		return
	}
	switch rest, resend := strings.CutSuffix(id, "/resend"); {
	case id == "" && r.Method == http.MethodGet:
		f.listInvites(w, r, email)
	case id == "" && r.Method == http.MethodPost:
		f.createInvite(w, email, body)
	case !strings.Contains(id, "/") && r.Method == http.MethodDelete:
		f.revokeInvite(w, id)
	case resend && !strings.Contains(rest, "/") && r.Method == http.MethodPost:
		f.resendInvite(w, email, rest)
	default:
		writeProblem(w, http.StatusNotFound, "not_found", "no such operation")
	}
}

// listInvites answers GET /invites of the user with email: a page of the
// invites, of the status of the query's status, if it has one, in the
// order of their IDs.
func (f *fakeAPI) listInvites(w http.ResponseWriter, r *http.Request, email string) {
	status := r.URL.Query().Get("status")
	if status != "" && !slices.Contains([]string{"pending", "accepted", "revoked", "expired"}, status) {
		writeProblem(w, http.StatusUnprocessableEntity, "validation_failed", "validation failed",
			fieldProblem{Location: "query.status", Message: `expected value to be one of "pending, accepted, revoked, expired"`})
		return
	}
	items := []map[string]any{}
	for _, inv := range f.invites {
		if status == "" || inv.shownStatus() == status {
			items = append(items, f.inviteJSONLocked(inv, email))
		}
	}
	writePage(w, r, items)
}

// fakeInviteRequest is the body of POST /invites.
type fakeInviteRequest struct {
	Email  string `json:"email"`
	Grants []struct {
		ProjectID string `json:"project_id"`
		RoleID    string `json:"role_id"`
	} `json:"grants"`
}

// createInvite answers POST /invites of actor, in the API's order: the
// address and the grants must be valid, every field at fault at once;
// actor must see the project of each grant, and manage its members; each
// role must exist, with its grant's scope; actor must hold every
// permission of each; and the address must be neither a user's nor that
// of a pending invite. An address of brokenEmail gets a 500.
func (f *fakeAPI) createInvite(w http.ResponseWriter, actor string, body []byte) {
	var in fakeInviteRequest
	_ = json.Unmarshal(body, &in)
	if in.Email == brokenEmail {
		writeProblem(w, http.StatusInternalServerError, "internal", "internal server error")
		return
	}
	var errs []fieldProblem
	switch {
	case in.Email == "":
		errs = append(errs, fieldProblem{Location: "body.email", Message: "is empty"})
	case !strings.Contains(in.Email, "@"):
		errs = append(errs, fieldProblem{Location: "body.email", Message: "isn't an email address, such as ann@example.com"})
	}
	switch n := len(in.Grants); {
	case n == 0:
		errs = append(errs, fieldProblem{Location: "body.grants", Message: "is empty"})
	case n > 100:
		errs = append(errs, fieldProblem{Location: "body.grants", Message: "has more than 100 grants"})
	}
	seen := map[[2]string]bool{}
	for i, g := range in.Grants {
		if seen[[2]string{g.ProjectID, g.RoleID}] {
			errs = append(errs, fieldProblem{Location: fmt.Sprintf("body.grants[%d]", i), Message: "is already in the list"})
		}
		seen[[2]string{g.ProjectID, g.RoleID}] = true
	}
	if errs != nil {
		writeProblem(w, http.StatusUnprocessableEntity, "validation_failed", "the request is invalid", errs...)
		return
	}
	for i, g := range in.Grants {
		if g.ProjectID == "" {
			continue
		}
		p := f.visibleProjectLocked(actor, g.ProjectID)
		if p == nil {
			writeProblem(w, http.StatusNotFound, "project_not_found", "the project doesn't exist",
				fieldProblem{Location: fmt.Sprintf("body.grants[%d].project_id", i), Message: "isn't a project that you see"})
			return
		}
		if !slices.Contains(f.projectPermissionsLocked(actor, p), "members.manage") {
			writePermissionDenied(w, "members.manage")
			return
		}
	}
	grants := make([]fakeGrant, len(in.Grants))
	for i, g := range in.Grants {
		r := f.roleLocked(g.RoleID)
		if r == nil {
			writeProblem(w, http.StatusNotFound, "role_not_found", "the role doesn't exist",
				fieldProblem{Location: fmt.Sprintf("body.grants[%d].role_id", i), Message: "isn't a role"})
			return
		}
		grants[i] = fakeGrant{project: g.ProjectID, role: r.name}
	}
	for i, g := range grants {
		want := "project"
		if g.project == "" {
			want = "platform"
		}
		if f.roleNamedLocked(g.role).scope != want {
			writeProblem(w, http.StatusUnprocessableEntity, "role_scope_mismatch",
				"a platform grant needs a platform role, and a project grant a project role",
				fieldProblem{Location: fmt.Sprintf("body.grants[%d].role_id", i), Message: "isn't a " + want + " role"})
			return
		}
	}
	var denied []string
	for _, g := range grants {
		if !f.mayGrantLocked(actor, g) && !slices.Contains(denied, g.role) {
			denied = append(denied, g.role)
		}
	}
	if denied != nil {
		slices.Sort(denied)
		fields := make([]fieldProblem, len(denied))
		for i, name := range denied {
			fields[i] = fieldProblem{Location: "role", Message: name}
		}
		writeProblem(w, http.StatusForbidden, "escalation_denied",
			"granting a role requires every permission that it holds, and the caller lacks some of those of "+strings.Join(denied, ", "),
			fields...)
		return
	}
	if _, ok := f.users[in.Email]; ok {
		writeProblem(w, http.StatusConflict, "user_exists", "a user has the email address",
			fieldProblem{Location: "body.email", Message: "is a user's"})
		return
	}
	if slices.ContainsFunc(f.invites, func(inv *fakeInvite) bool { return inv.email == in.Email && inv.shownStatus() == "pending" }) {
		writeProblem(w, http.StatusConflict, "invite_pending", "the email address has a pending invite: resend it instead",
			fieldProblem{Location: "body.email", Message: "has a pending invite"})
		return
	}
	inv := f.addInviteLocked(in.Email, actor, time.Now().UTC().Truncate(time.Second), grants)
	writeJSON(w, http.StatusCreated, f.inviteJSONLocked(inv, actor))
}

// inviteLocked returns the invite with id, or nil if there's none.
func (f *fakeAPI) inviteLocked(id string) *fakeInvite {
	for _, inv := range f.invites {
		if inv.id == id {
			return inv
		}
	}
	return nil
}

// writeInviteNotPending answers the change of an invite that isn't pending,
// or whose link expired.
func writeInviteNotPending(w http.ResponseWriter) {
	writeProblem(w, http.StatusConflict, "invite_not_pending", "the invite isn't pending: it was accepted or revoked, or it expired")
}

// revokeInvite answers DELETE /invites/{id}: only a pending invite whose
// link hasn't expired can be revoked.
func (f *fakeAPI) revokeInvite(w http.ResponseWriter, id string) {
	switch inv := f.inviteLocked(id); {
	case inv == nil:
		writeProblem(w, http.StatusNotFound, "invite_not_found", "the invite doesn't exist")
	case inv.shownStatus() != "pending":
		writeInviteNotPending(w)
	default:
		inv.status = "revoked"
		w.WriteHeader(http.StatusNoContent)
	}
}

// resendInvite answers POST /invites/{id}/resend of the user with email, in
// the API's order: the invite must exist, and be pending, with a link
// that hasn't expired, and have been resent fewer than fakeMaxResends
// times. Its new link works for fakeInviteTTL, and the old one no longer.
func (f *fakeAPI) resendInvite(w http.ResponseWriter, email, id string) {
	switch inv := f.inviteLocked(id); {
	case inv == nil:
		writeProblem(w, http.StatusNotFound, "invite_not_found", "the invite doesn't exist")
	case inv.shownStatus() != "pending":
		writeInviteNotPending(w)
	case inv.resent >= fakeMaxResends:
		// A token of the API's bucket comes every 24h/5.
		w.Header().Set("Retry-After", "17280")
		writeProblem(w, http.StatusTooManyRequests, "rate_limited", "the invite was resent too often: try again later")
	default:
		f.nextID++
		inv.resent++
		inv.token = fmt.Sprintf("mli_invite%d", f.nextID)
		inv.expires = time.Now().UTC().Truncate(time.Second).Add(fakeInviteTTL)
		writeJSON(w, http.StatusOK, f.inviteJSONLocked(inv, email))
	}
}

// openInviteLocked returns the invite that token opens, or nil if it opens
// none: it must be pending, and its link must not have expired.
func (f *fakeAPI) openInviteLocked(token string) *fakeInvite {
	for _, inv := range f.invites {
		if token != "" && inv.token == token && inv.shownStatus() == "pending" {
			return inv
		}
	}
	return nil
}

// writeInvalidInvite answers a token that opens no invite.
func writeInvalidInvite(w http.ResponseWriter) {
	writeProblem(w, http.StatusUnauthorized, "invalid_or_expired_invite",
		"the invite is invalid, accepted, revoked, replaced by a newer email or expired: ask for a new one")
}

// previewInvite answers POST /invites/preview of token: the invite that it
// opens, whose inviter must still be active, with its grants, which name
// their projects and roles only.
func (f *fakeAPI) previewInvite(w http.ResponseWriter, token string) {
	inv := f.openInviteLocked(token)
	if inv == nil || f.users[inv.inviter].apiStatus() != userActive {
		writeInvalidInvite(w)
		return
	}
	grants := f.grantsLocked(inv.grants, "")
	for _, g := range grants {
		delete(g, "project_id")
		delete(g, "role_id")
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"email": inv.email, "inviter_display_name": f.users[inv.inviter].displayName, "grants": grants, "expires_at": inv.expires,
	})
}

// acceptInvite answers POST /invites/accept of token, in the API's order:
// the display name, trimmed, must be 1 to 100 characters, without control
// characters; token must open an invite; and its address must not be a
// user's, which leaves the invite pending. The new user, without a
// password, holds the grants that the inviter may still give, and gets a
// session, of the method invite. The others are dropped.
func (f *fakeAPI) acceptInvite(w http.ResponseWriter, token, displayName string) {
	name := strings.TrimSpace(displayName)
	problem := ""
	switch {
	case name == "":
		problem = "is empty"
	case utf8.RuneCountInString(name) > 100:
		problem = "is longer than 100 characters"
	case strings.ContainsFunc(name, unicode.IsControl):
		problem = "has a control character"
	}
	if problem != "" {
		writeProblem(w, http.StatusUnprocessableEntity, "validation_failed", "the request is invalid",
			fieldProblem{Location: "body.display_name", Message: problem})
		return
	}
	inv := f.openInviteLocked(token)
	if inv == nil {
		writeInvalidInvite(w)
		return
	}
	if _, ok := f.users[inv.email]; ok {
		writeProblem(w, http.StatusConflict, "user_exists", "a user has the invite's email address")
		return
	}
	u := fakeUser{displayName: name}
	var dropped []fakeGrant
	for _, g := range inv.grants {
		switch {
		case !f.mayGrantLocked(inv.inviter, g):
			dropped = append(dropped, g)
		case g.project != "":
			p := f.projectLocked(g.project)
			if p.roles == nil {
				p.roles = map[string][]string{}
			}
			p.roles[inv.email] = append(p.roles[inv.email], g.role)
		case g.role == "admin":
			u.admin = true
		case g.role == "project-creator":
			u.creator = true
		default:
			u.platformRoles = append(u.platformRoles, g.role)
		}
	}
	f.users[inv.email] = u
	inv.status = "accepted"
	now := time.Now()
	session := f.newSessionLocked(inv.email, "invite", now, now)
	writeJSON(w, http.StatusOK, map[string]any{
		"token":          session,
		"session":        map[string]any{"id": f.sessions[session].id, "method": "invite", "expires_at": now.Add(fakeSessionTTL)},
		"user":           map[string]any{"id": fakeUserID(inv.email), "email": inv.email, "display_name": name, "has_password": false},
		"dropped_grants": f.grantsLocked(dropped, ""),
	})
}
