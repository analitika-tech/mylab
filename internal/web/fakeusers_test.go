package web

import (
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
)

// fakeUserUpdate is the body of PATCH /users/{id}: a field that's nil
// isn't in the body.
type fakeUserUpdate struct {
	Status      *string `json:"status"`
	DisplayName *string `json:"display_name"`
}

// fakePlatformRolesRequest is the body of PUT /users/{id}/platform-roles.
// RoleIDs is nil when the body's is null or missing.
type fakePlatformRolesRequest struct {
	RoleIDs []string `json:"role_ids"`
}

// roleNames returns the names of the platform roles that u holds, sorted.
func (u fakeUser) roleNames() []string {
	var names []string
	if u.admin {
		names = append(names, "admin")
	}
	if u.creator {
		names = append(names, "project-creator")
	}
	names = append(names, u.platformRoles...)
	slices.Sort(names)
	return names
}

// withRoleNames returns u, holding the platform roles named names, and no
// other.
func (u fakeUser) withRoleNames(names []string) fakeUser {
	u.admin, u.creator, u.platformRoles = false, false, nil
	for _, name := range names {
		switch name {
		case "admin":
			u.admin = true
		case "project-creator":
			u.creator = true
		default:
			u.platformRoles = append(u.platformRoles, name)
		}
	}
	return u
}

// roleRefsLocked returns the roles named names as the API refers to them:
// by ID and name, in the order of names.
func (f *fakeAPI) roleRefsLocked(names []string) []map[string]any {
	refs := []map[string]any{}
	for _, name := range names {
		id := ""
		if r := f.roleNamedLocked(name); r != nil {
			id = r.id
		}
		refs = append(refs, map[string]any{"id": id, "name": name})
	}
	return refs
}

// managedUserLocked returns the user with email as user administration
// shows them to viewer: with their platform roles, sorted by name, and,
// with projects, the projects in which they hold roles and which viewer
// sees, sorted by name, with those roles. They last signed in when their
// newest session started, or never, without one.
func (f *fakeAPI) managedUserLocked(email, viewer string, projects bool) map[string]any {
	u := f.users[email]
	var lastSignIn any
	for _, s := range f.sessionsOfLocked(email) {
		if last, ok := lastSignIn.(time.Time); !ok || s.created.After(last) {
			lastSignIn = s.created
		}
	}
	m := map[string]any{
		"id": fakeUserID(email), "email": email, "display_name": u.displayName, "status": u.apiStatus(),
		"has_password": u.password != "", "created_at": fakeCreated, "last_sign_in_at": lastSignIn, "mfa_enabled": u.mfa,
		"platform_roles": f.roleRefsLocked(u.roleNames()),
	}
	if projects {
		items := []map[string]any{}
		byName := slices.SortedFunc(slices.Values(f.projects), func(a, b *fakeProject) int { return strings.Compare(a.name, b.name) })
		for _, p := range byName {
			if len(p.roles[email]) > 0 && f.visibleProjectLocked(viewer, p.id) != nil {
				items = append(items, map[string]any{"project_id": p.id, "project_name": p.name, "roles": f.roleRefsLocked(p.rolesOf(email))})
			}
		}
		m["projects"] = items
	}
	return m
}

// serveUsers answers the operations of user administration of the user
// with email: GET /users, and, for the user whose ID starts rest, GET,
// PATCH and DELETE /users/{id}, PUT /users/{id}/platform-roles, DELETE
// /users/{id}/sessions, GET /users/{id}/tokens and DELETE
// /users/{id}/tokens/{token_id}. As the API does, it checks a body against the
// API's schema first; then the operation's permission, users.read to read
// and users.manage to change; and then the user, and the change, in the
// API's order.
func (f *fakeAPI) serveUsers(w http.ResponseWriter, r *http.Request, email, rest string, body []byte) {
	id, sub, _ := strings.Cut(rest, "/")
	route := sub
	switch {
	case id == "":
		route = "list"
	case sub == "":
		route = "user"
	case strings.HasPrefix(sub, "tokens/"):
		route = "token"
	}
	op := r.Method + " " + route
	need, ok := map[string]string{
		"GET list": "users.read", "GET user": "users.read", "PATCH user": "users.manage", "DELETE user": "users.manage",
		"PUT platform-roles": "users.manage", "DELETE sessions": "users.manage",
		"GET tokens": "users.read", "DELETE token": "users.manage",
	}[op]
	if !ok {
		writeProblem(w, http.StatusNotFound, "not_found", "no such operation")
		return
	}
	var upd fakeUserUpdate
	var roles fakePlatformRolesRequest
	switch op {
	case "PATCH user":
		_ = json.Unmarshal(body, &upd)
		if upd.Status != nil && *upd.Status != userActive && *upd.Status != userDisabled {
			writeProblem(w, http.StatusUnprocessableEntity, "validation_failed", "validation failed",
				fieldProblem{Location: "body.status", Message: `expected value to be one of "active, disabled"`})
			return
		}
	case "PUT platform-roles":
		_ = json.Unmarshal(body, &roles)
		if !checkPlatformRolesRequest(w, roles) {
			return
		}
	}
	if !slices.Contains(f.platformPermissionsLocked(email), need) {
		writePermissionDenied(w, need)
		return
	}
	if op == "GET list" {
		f.writeUsers(w, r)
		return
	}
	if op == "PATCH user" && upd.DisplayName != nil {
		name, ok := checkDisplayName(w, *upd.DisplayName)
		if !ok {
			return
		}
		upd.DisplayName = &name
	}
	target := fakeUserEmail(id)
	if _, ok := f.users[target]; !ok {
		writeProblem(w, http.StatusNotFound, "user_not_found", "the user doesn't exist")
		return
	}
	switch op {
	case "GET tokens", "DELETE token":
		f.serveUserTokens(w, r, email, target, strings.TrimPrefix(sub, "tokens/"))
	case "GET user":
		writeJSON(w, http.StatusOK, f.managedUserLocked(target, email, true))
	case "PATCH user":
		f.updateUser(w, email, target, upd)
	case "DELETE user":
		f.removeUser(w, email, target)
	case "PUT platform-roles":
		f.setPlatformRoles(w, email, target, roles.RoleIDs)
	default:
		if f.mayChangeUserLocked(w, email, f.users[target].roleNames()) {
			f.endSessionsLocked(target)
			w.WriteHeader(http.StatusNoContent)
		}
	}
}

// writeUsers answers GET /users: the users of the query's status, or every
// user, in the order of their IDs, by pages.
func (f *fakeAPI) writeUsers(w http.ResponseWriter, r *http.Request) {
	status := r.URL.Query().Get("status")
	items := []map[string]any{}
	for _, email := range slices.Sorted(maps.Keys(f.users)) {
		if status == "" || f.users[email].apiStatus() == status {
			items = append(items, f.managedUserLocked(email, "", false))
		}
	}
	writePage(w, r, items)
}

// checkPlatformRolesRequest checks in, the body of PUT
// /users/{id}/platform-roles, against the API's schema, and answers what's
// wrong with a 422, with the schema's message. It reports whether in is
// valid.
func checkPlatformRolesRequest(w http.ResponseWriter, in fakePlatformRolesRequest) bool {
	var problem string
	switch ids := in.RoleIDs; {
	case ids == nil:
		problem = "expected array"
	case len(ids) > 100:
		problem = "expected array length <= 100"
	case len(slices.Compact(slices.Sorted(slices.Values(ids)))) < len(ids):
		problem = "expected array items to be unique"
	default:
		return true
	}
	writeProblem(w, http.StatusUnprocessableEntity, "validation_failed", "validation failed",
		fieldProblem{Location: "body.role_ids", Message: problem})
	return false
}

// updateUser answers PATCH /users/{id} of actor, who changes the user with
// email as upd says, in the API's order: actor must hold every permission
// of the user's platform roles, and the user mustn't be removed. Disabling
// an active user mustn't leave no active admin, nor be actor's own, and it
// ends the user's sessions and sign-in links. The answer is the user.
func (f *fakeAPI) updateUser(w http.ResponseWriter, actor, email string, upd fakeUserUpdate) {
	u := f.users[email]
	if !f.mayChangeUserLocked(w, actor, u.roleNames()) {
		return
	}
	disable := upd.Status != nil && *upd.Status == userDisabled && u.state == ""
	switch {
	case u.state == userRemoved:
		writeUserRemoved(w)
		return
	case disable && u.admin && f.activeAdminsLocked() <= 1:
		writeLastAdmin(w)
		return
	case disable && email == actor:
		writeProblem(w, http.StatusConflict, "cannot_modify_self", "users can't disable or remove themselves: another user who may change them can")
		return
	}
	if upd.DisplayName != nil {
		u.displayName = *upd.DisplayName
	}
	if upd.Status != nil {
		u.state = strings.TrimPrefix(*upd.Status, userActive)
	}
	f.users[email] = u
	if disable {
		f.endSessionsLocked(email)
	}
	writeJSON(w, http.StatusOK, f.managedUserLocked(email, actor, true))
}

// setPlatformRoles answers PUT /users/{id}/platform-roles of actor, who
// makes the roles with ids the only platform roles that the user with
// email holds, in the API's order: the user mustn't be removed; the IDs
// must be those of platform roles; actor must hold every permission of the
// user's roles, and of those that the change grants; and an active user
// may lose admin only while another active user holds it. The answer is
// the user.
func (f *fakeAPI) setPlatformRoles(w http.ResponseWriter, actor, email string, ids []string) {
	u := f.users[email]
	if u.state == userRemoved {
		writeUserRemoved(w)
		return
	}
	var wanted []string
	var unknown, mismatched []fieldProblem
	for i, id := range ids {
		at := "body.role_ids[" + strconv.Itoa(i) + "]"
		switch r := f.roleLocked(id); {
		case r == nil:
			unknown = append(unknown, fieldProblem{Location: at, Message: "isn't a role"})
		case r.scope != "platform":
			mismatched = append(mismatched, fieldProblem{Location: at, Message: r.name + " is a " + r.scope + " role"})
		default:
			wanted = append(wanted, r.name)
		}
	}
	held := u.roleNames()
	switch {
	case len(unknown) > 0:
		writeProblem(w, http.StatusNotFound, "role_not_found", "the role doesn't exist", unknown...)
		return
	case len(mismatched) > 0:
		writeProblem(w, http.StatusUnprocessableEntity, "role_scope_mismatch", "the role isn't a platform role", mismatched...)
		return
	case !f.mayChangeUserLocked(w, actor, slices.Concat(held, without(wanted, held))):
		return
	case u.admin && u.state == "" && !slices.Contains(wanted, "admin") && f.activeAdminsLocked() <= 1:
		writeLastAdmin(w)
		return
	}
	f.users[email] = u.withRoleNames(wanted)
	writeJSON(w, http.StatusOK, f.managedUserLocked(email, actor, true))
}

// removeUser answers DELETE /users/{id} of actor, who removes the user with
// email, in the API's order: actor must hold every permission of the
// user's platform roles; the user mustn't be removed already, nor be the
// last active admin, nor actor; and they mustn't be the last owner of a
// project, which is a 409 that names, by ID, those of the projects that
// actor sees. The user then holds no role, and has no session or sign-in
// link.
func (f *fakeAPI) removeUser(w http.ResponseWriter, actor, email string) {
	u := f.users[email]
	if !f.mayChangeUserLocked(w, actor, u.roleNames()) {
		return
	}
	var lastOwned []fieldProblem
	owned := false
	for _, p := range f.projects {
		if !slices.Contains(p.roles[email], "owner") || slices.ContainsFunc(slices.Collect(maps.Keys(p.roles)), func(other string) bool {
			return other != email && slices.Contains(p.roles[other], "owner") && f.users[other].state != userRemoved
		}) {
			continue
		}
		owned = true
		if f.visibleProjectLocked(actor, p.id) != nil {
			lastOwned = append(lastOwned, fieldProblem{Location: "project", Message: p.id})
		}
	}
	switch {
	case u.state == userRemoved:
		writeUserRemoved(w)
		return
	case u.state == "" && u.admin && f.activeAdminsLocked() <= 1:
		writeLastAdmin(w)
		return
	case email == actor:
		writeProblem(w, http.StatusConflict, "cannot_modify_self", "users can't disable or remove themselves: another user who may change them can")
		return
	case owned:
		writeProblem(w, http.StatusConflict, "last_owner", "the change would leave the project without an owner: make another user an owner first", lastOwned...)
		return
	}
	u = u.withRoleNames(nil)
	u.state = userRemoved
	f.users[email] = u
	for _, p := range f.projects {
		delete(p.roles, email)
	}
	f.endSessionsLocked(email)
	w.WriteHeader(http.StatusNoContent)
}

// mayChangeUserLocked checks that actor holds every permission of each of
// the platform roles named roles, as the API's escalation rule says, and
// answers escalation_denied, which names the roles at fault, if they
// don't. It reports whether they do.
func (f *fakeAPI) mayChangeUserLocked(w http.ResponseWriter, actor string, roles []string) bool {
	held := f.platformPermissionsLocked(actor)
	var denied []string
	for _, name := range roles {
		r := f.roleNamedLocked(name)
		if r != nil && slices.ContainsFunc(r.permissions, func(perm string) bool { return !slices.Contains(held, perm) }) {
			denied = append(denied, name)
		}
	}
	if len(denied) == 0 {
		return true
	}
	slices.Sort(denied)
	denied = slices.Compact(denied)
	fields := make([]fieldProblem, len(denied))
	for i, name := range denied {
		fields[i] = fieldProblem{Location: "role", Message: name}
	}
	writeProblem(w, http.StatusForbidden, "escalation_denied",
		"granting or revoking a role requires every permission that it holds, and the caller lacks some of those of "+strings.Join(denied, ", "),
		fields...)
	return false
}

// activeAdminsLocked counts the active users who hold admin.
func (f *fakeAPI) activeAdminsLocked() int {
	n := 0
	for _, u := range f.users {
		if u.admin && u.state == "" {
			n++
		}
	}
	return n
}

// endSessionsLocked ends every session of the user with email, and their
// sign-in link, as disabling and removing them do.
func (f *fakeAPI) endSessionsLocked(email string) {
	maps.DeleteFunc(f.sessions, func(_ string, s *fakeSession) bool { return s.email == email })
	maps.DeleteFunc(f.links, func(_, e string) bool { return e == email })
}

func writeUserRemoved(w http.ResponseWriter) {
	writeProblem(w, http.StatusConflict, "user_removed", "the user was removed")
}

func writeLastAdmin(w http.ResponseWriter) {
	writeProblem(w, http.StatusConflict, "last_admin", "the change would leave no active admin: make another user an admin first")
}
