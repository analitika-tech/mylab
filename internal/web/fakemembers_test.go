package web

import (
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
)

// fakeUserID returns the ID of the fake's user with email.
func fakeUserID(email string) string { return "u-" + email }

// fakeUserEmail returns the email of the fake's user with id.
func fakeUserEmail(id string) string { return strings.TrimPrefix(id, "u-") }

// apiStatus returns the user's status, as the API names it: active,
// disabled or removed.
func (u fakeUser) apiStatus() string {
	if u.state == "" {
		return userActive
	}
	return u.state
}

// addUser adds a user with email and name, whose status is state, or
// active when it's "", and who holds no role.
func (f *fakeAPI) addUser(email, name, state string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.users[email] = fakeUser{displayName: name, state: state}
}

// rolesOf returns the names of the project roles that the member of p with
// email holds, sorted.
func (p *fakeProject) rolesOf(email string) []string {
	names := slices.Clone(p.roles[email])
	slices.Sort(names)
	return names
}

// memberLocked returns the member of p with email, as the API shows one:
// with their roles, sorted by name, by ID and name.
func (f *fakeAPI) memberLocked(p *fakeProject, email string) map[string]any {
	u := f.users[email]
	return map[string]any{
		"user_id": fakeUserID(email), "email": email, "display_name": u.displayName, "status": u.apiStatus(),
		"roles": f.roleRefsLocked(p.rolesOf(email)),
	}
}

// fakeMemberRequest is the body of PUT /projects/{id}/members/{user_id}.
// RoleIDs is nil when the body's is null or missing.
type fakeMemberRequest struct {
	RoleIDs []string `json:"role_ids"`
}

// serveMembers answers the operations of the members of the project with
// projectID, of the user with email: GET /projects/{id}/members, and when
// userID isn't "", PUT and DELETE /projects/{id}/members/{user_id}. As the
// API does, it checks the body of a PUT against the API's schema first;
// then that the user sees the project, which is a 404 otherwise, and holds
// the operation's permission, members.read to list the members and
// members.manage to change them; and then the change, in the API's order.
func (f *fakeAPI) serveMembers(w http.ResponseWriter, r *http.Request, email, projectID, userID string, body []byte) {
	ops := map[string]string{http.MethodGet: "members.read"}
	if userID != "" {
		ops = map[string]string{http.MethodPut: "members.manage", http.MethodDelete: "members.manage"}
	}
	need, ok := ops[r.Method]
	if !ok {
		writeProblem(w, http.StatusMethodNotAllowed, "method_not_allowed", "the method isn't allowed")
		return
	}
	var in fakeMemberRequest
	if r.Method == http.MethodPut {
		_ = json.Unmarshal(body, &in)
		if !checkMemberRequest(w, in) {
			return
		}
	}
	p := f.visibleProjectLocked(email, projectID)
	switch {
	case p == nil:
		writeProjectNotFound(w)
	case !slices.Contains(f.projectPermissionsLocked(email, p), need):
		writePermissionDenied(w, need)
	case r.Method == http.MethodGet:
		items := []map[string]any{}
		for _, member := range slices.Sorted(maps.Keys(p.roles)) {
			if len(p.roles[member]) > 0 {
				items = append(items, f.memberLocked(p, member))
			}
		}
		writePageBy(w, r, items, "user_id")
	case r.Method == http.MethodPut:
		f.setMemberRoles(w, email, p, fakeUserEmail(userID), in.RoleIDs)
	default:
		f.removeMember(w, email, p, fakeUserEmail(userID))
	}
}

// checkMemberRequest checks in, the body of PUT
// /projects/{id}/members/{user_id}, against the API's schema, and answers
// what's wrong with a 422, with the schema's message. It reports whether in
// is valid.
func checkMemberRequest(w http.ResponseWriter, in fakeMemberRequest) bool {
	var problem string
	switch ids := in.RoleIDs; {
	case ids == nil:
		problem = "expected array"
	case len(ids) == 0:
		problem = "expected array length >= 1"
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

// setMemberRoles answers PUT /projects/{id}/members/{user_id} of actor, who
// makes the roles with ids the only ones that the user with email holds in
// p, in the API's order: the user must exist and not be removed, and then
// be active; the IDs must be those of project roles; and the change must
// follow mayChangeLocked's rules. The answer is the member.
func (f *fakeAPI) setMemberRoles(w http.ResponseWriter, actor string, p *fakeProject, email string, ids []string) {
	switch u, ok := f.users[email]; {
	case !ok || u.state == userRemoved:
		writeProblem(w, http.StatusNotFound, "user_not_found", "the user doesn't exist")
		return
	case u.state == userDisabled:
		writeProblem(w, http.StatusConflict, "user_not_active", "the user isn't active: enable them first")
		return
	}
	var wanted []string
	var unknown, mismatched []fieldProblem
	for i, id := range ids {
		at := "body.role_ids[" + strconv.Itoa(i) + "]"
		j := slices.IndexFunc(f.roles, func(r *fakeRole) bool { return r.id == id })
		switch {
		case j < 0:
			unknown = append(unknown, fieldProblem{Location: at, Message: "isn't a role"})
		case f.roles[j].scope != "project":
			mismatched = append(mismatched, fieldProblem{Location: at, Message: f.roles[j].name + " is a platform role"})
		default:
			wanted = append(wanted, f.roles[j].name)
		}
	}
	switch {
	case len(unknown) > 0:
		writeProblem(w, http.StatusNotFound, "role_not_found", "the role doesn't exist", unknown...)
		return
	case len(mismatched) > 0:
		writeProblem(w, http.StatusUnprocessableEntity, "role_scope_mismatch", "the role isn't a project role", mismatched...)
		return
	}
	held := p.roles[email]
	if !f.mayChangeLocked(w, actor, p, email, without(wanted, held), without(held, wanted)) {
		return
	}
	slices.Sort(wanted)
	if p.roles == nil {
		p.roles = map[string][]string{}
	}
	p.roles[email] = wanted
	writeJSON(w, http.StatusOK, f.memberLocked(p, email))
}

// removeMember answers DELETE /projects/{id}/members/{user_id} of actor,
// who revokes every role that the user with email holds in p, in the API's
// order: the user must hold a role in p, and the change must follow
// mayChangeLocked's rules. The user's status doesn't matter.
func (f *fakeAPI) removeMember(w http.ResponseWriter, actor string, p *fakeProject, email string) {
	held := p.roles[email]
	if len(held) == 0 {
		writeProblem(w, http.StatusNotFound, "member_not_found", "the user holds no role in the project")
		return
	}
	if !f.mayChangeLocked(w, actor, p, email, nil, held) {
		return
	}
	delete(p.roles, email)
	w.WriteHeader(http.StatusNoContent)
}

// mayChangeLocked checks a change of the roles of the user with email in
// p, by actor, which grants the roles added and revokes those removed, by
// name, against the API's rules, in its order, and answers the first that
// it breaks: actor must hold in p every permission of each of those roles,
// and p must keep an owner who isn't removed. It reports whether the
// change follows them.
func (f *fakeAPI) mayChangeLocked(w http.ResponseWriter, actor string, p *fakeProject, email string, added, removed []string) bool {
	held := f.projectPermissionsLocked(actor, p)
	var denied []string
	for _, name := range slices.Concat(added, removed) {
		if slices.ContainsFunc(f.projectRolePermissionsLocked(name), func(perm string) bool { return !slices.Contains(held, perm) }) {
			denied = append(denied, name)
		}
	}
	if len(denied) > 0 {
		slices.Sort(denied)
		fields := make([]fieldProblem, len(denied))
		for i, name := range denied {
			fields[i] = fieldProblem{Location: "role", Message: name}
		}
		writeProblem(w, http.StatusForbidden, "escalation_denied",
			"granting or revoking a role requires every permission that it holds, and the caller lacks some of those of "+strings.Join(denied, ", "),
			fields...)
		return false
	}
	if slices.Contains(removed, "owner") && !slices.ContainsFunc(slices.Collect(maps.Keys(p.roles)), func(other string) bool {
		return other != email && slices.Contains(p.roles[other], "owner") && f.users[other].state != userRemoved
	}) {
		writeProblem(w, http.StatusConflict, "last_owner", "the change would leave the project without an owner: make another user an owner first")
		return false
	}
	return true
}

// without returns the items of a that aren't in b, in their order.
func without(a, b []string) []string {
	var rest []string
	for _, item := range a {
		if !slices.Contains(b, item) {
			rest = append(rest, item)
		}
	}
	return rest
}
