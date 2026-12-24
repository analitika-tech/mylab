package web

import (
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// fakePAT is a personal access token of fakeAPI (LATER-01).
type fakePAT struct {
	id, email, name, token string
	permissions            []string
	// projectIDs are the projects in which it works, one or more.
	projectIDs []string
	expires    time.Time
	created    time.Time
	// lastUsed and lastIP are of its last use, or zero.
	lastUsed time.Time
	lastIP   string
	// revoked is when it was revoked, or zero, reason why, and revokedBy
	// by whom, as an email.
	revoked   time.Time
	reason    string
	revokedBy string
}

// fakePATLimit is how many active tokens a user may have, as the API's.
const fakePATLimit = 50

// status returns the token's status at now.
func (t *fakePAT) status(now time.Time) string {
	switch {
	case !t.revoked.IsZero():
		return patRevoked
	case !now.Before(t.expires):
		return patExpired
	}
	return patActive
}

// json returns t as the API shows a token, at now.
func (t *fakePAT) json(now time.Time) map[string]any {
	projects := t.projectIDs
	if projects == nil {
		projects = []string{}
	}
	m := map[string]any{
		"id": t.id, "name": t.name, "permissions": t.permissions, "project_ids": projects,
		"expires_at": t.expires, "status": t.status(now), "created_at": t.created,
		"last_used_at": nil, "last_used_ip": nil, "revoked_at": nil, "revoked_reason": nil, "revoked_by": nil,
	}
	if !t.lastUsed.IsZero() {
		m["last_used_at"], m["last_used_ip"] = t.lastUsed, t.lastIP
	}
	if !t.revoked.IsZero() {
		m["revoked_at"], m["revoked_reason"], m["revoked_by"] = t.revoked, t.reason, fakeUserID(t.revokedBy)
	}
	return m
}

// fakePATRequest is the body of POST /me/tokens.
type fakePATRequest struct {
	Name        string    `json:"name"`
	Permissions []string  `json:"permissions"`
	ProjectIDs  []string  `json:"project_ids"`
	ExpiresAt   time.Time `json:"expires_at"`
}

// withPAT gives the user with email a token, as a test sets it up, and
// returns it.
func (f *fakeAPI) withPAT(email string, t fakePAT) *fakePAT {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.nextID++
	t.id = "pat-" + strconv.Itoa(f.nextID)
	t.email = email
	if t.created.IsZero() {
		t.created = fakeCreated
	}
	f.pats = append(f.pats, &t)
	return &t
}

// pat returns the token with id.
func (f *fakeAPI) pat(id string) *fakePAT {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, t := range f.pats {
		if t.id == id {
			return t
		}
	}
	return nil
}

// userPATsLocked returns the tokens of the user with email that the lists
// show at now: the active ones, and those that ended in the last 30 days,
// in the order of their creation.
func (f *fakeAPI) userPATsLocked(email string, now time.Time) []map[string]any {
	items := []map[string]any{}
	for _, t := range f.pats {
		if t.email != email {
			continue
		}
		ended := t.revoked
		if ended.IsZero() && !now.Before(t.expires) {
			ended = t.expires
		}
		if !ended.IsZero() && now.Sub(ended) > 30*24*time.Hour {
			continue
		}
		items = append(items, t.json(now))
	}
	return items
}

// ownPATLocked returns the token with id of the user with email that the
// lists show, or nil.
func (f *fakeAPI) ownPATLocked(email, id string) *fakePAT {
	for _, t := range f.pats {
		if t.email == email && t.id == id {
			return t
		}
	}
	return nil
}

// serveMyTokens answers GET and POST /me/tokens, and GET and DELETE
// /me/tokens/{id}, of the user with email, as the API does.
func (f *fakeAPI) serveMyTokens(w http.ResponseWriter, r *http.Request, email, id string, body []byte) {
	now := time.Now()
	switch {
	case id == "" && r.Method == http.MethodGet:
		writePage(w, r, f.userPATsLocked(email, now))
	case id == "" && r.Method == http.MethodPost:
		f.createPATLocked(w, email, body, now)
	case id != "" && (r.Method == http.MethodGet || r.Method == http.MethodDelete):
		t := f.ownPATLocked(email, id)
		if t == nil || r.Method == http.MethodDelete && t.status(now) != patActive {
			writeProblem(w, http.StatusNotFound, "token_not_found", "the token doesn't exist")
			return
		}
		if r.Method == http.MethodGet {
			writeJSON(w, http.StatusOK, t.json(now))
			return
		}
		t.revoked, t.reason, t.revokedBy = now, "revoked_by_user", email
		w.WriteHeader(http.StatusNoContent)
	default:
		writeProblem(w, http.StatusNotFound, "not_found", "no such operation")
	}
}

// createPATLocked answers POST /me/tokens of the user with email, in the
// API's order: the body's schema, the name and expiry, the projects, which
// are required, the permissions, project ones alone, which they hold in
// each, then the name among their active tokens and their count. A name of
// brokenName gets a 500.
func (f *fakeAPI) createPATLocked(w http.ResponseWriter, email string, body []byte, now time.Time) {
	var in fakePATRequest
	if err := json.Unmarshal(body, &in); err != nil {
		writeProblem(w, http.StatusUnprocessableEntity, "validation_failed", "the request is invalid",
			fieldProblem{Location: "body", Message: "isn't JSON"})
		return
	}
	if in.Name == brokenName {
		writeProblem(w, http.StatusInternalServerError, "internal_error", "something went wrong")
		return
	}
	var errs []fieldProblem
	if n := utf8.RuneCountInString(strings.TrimSpace(in.Name)); n < 1 || n > 100 {
		errs = append(errs, fieldProblem{Location: "body.name", Message: "must be 1 to 100 characters"})
	}
	if d := in.ExpiresAt.Sub(now); d < 24*time.Hour-time.Minute {
		errs = append(errs, fieldProblem{Location: "body.expires_at", Message: "a token expires at least a day from now"})
	} else if d > 366*24*time.Hour {
		errs = append(errs, fieldProblem{Location: "body.expires_at", Message: "a token expires at most 366 days from now"})
	}
	if len(in.Permissions) == 0 {
		errs = append(errs, fieldProblem{Location: "body.permissions", Message: "a token needs at least one permission"})
	}
	for i, p := range in.Permissions {
		if !slices.ContainsFunc(fakeCatalog, func(c fakePermission) bool { return c.name == p }) {
			errs = append(errs, fieldProblem{Location: "body.permissions[" + strconv.Itoa(i) + "]", Message: "unknown permission " + strconv.Quote(p)})
		}
	}
	if errs != nil {
		writeProblem(w, http.StatusUnprocessableEntity, "validation_failed", "the request is invalid", errs...)
		return
	}
	if len(in.ProjectIDs) == 0 {
		writeProblem(w, http.StatusUnprocessableEntity, "token_project_invalid", "a token works in one or more projects that you see",
			fieldProblem{Location: "body.project_ids", Message: "is required"})
		return
	}
	var bad []fieldProblem
	for i, id := range in.ProjectIDs {
		if f.visibleProjectLocked(email, id) == nil {
			bad = append(bad, fieldProblem{Location: "body.project_ids[" + strconv.Itoa(i) + "]", Message: "you don't see the project " + id})
		}
	}
	if bad != nil {
		writeProblem(w, http.StatusUnprocessableEntity, "token_project_invalid", "a token may be limited only to projects that you see", bad...)
		return
	}
	var platform []fieldProblem
	for _, p := range in.Permissions {
		if i := slices.IndexFunc(fakeCatalog, func(c fakePermission) bool { return c.name == p }); fakeCatalog[i].scope != scopeProject {
			platform = append(platform, fieldProblem{Location: "body.permissions", Message: p})
		}
	}
	if platform != nil {
		writeProblem(w, http.StatusUnprocessableEntity, "token_permission_not_allowed", "a token holds project permissions alone", platform...)
		return
	}
	var notHeld []fieldProblem
	for _, p := range in.Permissions {
		if !f.holdsForPATLocked(email, p, in.ProjectIDs) {
			notHeld = append(notHeld, fieldProblem{Location: "body.permissions", Message: p})
		}
	}
	if notHeld != nil {
		writeProblem(w, http.StatusUnprocessableEntity, "token_permission_not_held", "a token may hold only permissions that you hold", notHeld...)
		return
	}
	active := 0
	for _, t := range f.pats {
		if t.email != email || t.status(now) != patActive {
			continue
		}
		if t.name == in.Name {
			writeProblem(w, http.StatusConflict, "token_name_taken", "one of your active tokens has the name")
			return
		}
		active++
	}
	if active >= fakePATLimit {
		writeProblem(w, http.StatusUnprocessableEntity, "token_limit_reached", "you have 50 active tokens, the most")
		return
	}
	f.nextID++
	t := &fakePAT{
		id: "pat-" + strconv.Itoa(f.nextID), email: email, name: in.Name, permissions: in.Permissions,
		projectIDs: in.ProjectIDs, expires: in.ExpiresAt, created: now,
		token: "mlp_" + strings.Repeat(strconv.Itoa(f.nextID%10), 52),
	}
	slices.Sort(t.permissions)
	f.pats = append(f.pats, t)
	res := t.json(now)
	res["token"] = t.token
	writeJSON(w, http.StatusCreated, res)
}

// holdsForPATLocked reports whether the user with email holds the project
// permission perm in each of projectIDs, as a token's needs.
func (f *fakeAPI) holdsForPATLocked(email, perm string, projectIDs []string) bool {
	for _, id := range projectIDs {
		if !slices.Contains(f.projectPermissionsLocked(email, f.visibleProjectLocked(email, id)), perm) {
			return false
		}
	}
	return true
}

// serveUserTokens answers GET /users/{id}/tokens and DELETE
// /users/{id}/tokens/{token_id} of the caller with email, about the user
// with target, once serveUsers has checked the permission and the user:
// revoking follows the escalation rule, as the user's other changes do.
func (f *fakeAPI) serveUserTokens(w http.ResponseWriter, r *http.Request, email, target, tokenID string) {
	now := time.Now()
	if r.Method == http.MethodGet {
		writePage(w, r, f.userPATsLocked(target, now))
		return
	}
	if !f.mayChangeUserLocked(w, email, f.users[target].roleNames()) {
		return
	}
	t := f.ownPATLocked(target, tokenID)
	if t == nil || t.status(now) != patActive {
		writeProblem(w, http.StatusNotFound, "token_not_found", "the token doesn't exist")
		return
	}
	t.revoked, t.reason, t.revokedBy = now, "revoked_by_admin", email
	w.WriteHeader(http.StatusNoContent)
}
