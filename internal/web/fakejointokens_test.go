package web

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

// fakeJoinToken is a join token of a fakeProject.
type fakeJoinToken struct {
	id, description, token string
	expires, created       time.Time
	// maxUses is how many workers it may register, or 0 for as many.
	maxUses, uses int64
	// runID is the run that minted it, or "".
	runID string
	// revoked is when it was revoked, or zero.
	revoked time.Time
}

// status returns t's status, as the API does, at fakeCreated plus a day,
// the fake's now.
func (t *fakeJoinToken) status() string {
	switch {
	case !t.revoked.IsZero():
		return tokenRevoked
	case t.maxUses > 0 && t.uses >= t.maxUses:
		return tokenExhausted
	case t.expires.Before(fakeCreated.Add(24 * time.Hour)):
		return tokenExpired
	}
	return tokenActive
}

// json returns t as the API shows a token, with the token itself if
// created.
func (t *fakeJoinToken) json(created bool) map[string]any {
	var maxUses, runID, revoked any
	if t.maxUses > 0 {
		maxUses = t.maxUses
	}
	if t.runID != "" {
		runID = t.runID
	}
	if !t.revoked.IsZero() {
		revoked = t.revoked
	}
	j := map[string]any{
		"id": t.id, "description": t.description, "status": t.status(), "expires_at": t.expires, "max_uses": maxUses,
		"uses": t.uses, "last_used_at": nil, "playbook_run_id": runID, "created_at": t.created, "created_by": "u-admin",
		"revoked_at": revoked,
	}
	if created {
		j["token"] = t.token
	}
	return j
}

// addJoinToken adds to p a token described as description, which expires
// in expiresIn after fakeCreated plus a day, and returns it.
func (f *fakeAPI) addJoinToken(p *fakeProject, description string, expiresIn time.Duration, maxUses int64) *fakeJoinToken {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.addJoinTokenLocked(p, description, expiresIn, maxUses)
}

func (f *fakeAPI) addJoinTokenLocked(p *fakeProject, description string, expiresIn time.Duration, maxUses int64) *fakeJoinToken {
	f.nextID++
	now := fakeCreated.Add(24 * time.Hour)
	t := &fakeJoinToken{
		id: fmt.Sprintf("jt-%04d", f.nextID), description: description, token: fmt.Sprintf("mlj_secret%04d", f.nextID),
		expires: now.Add(expiresIn), created: now, maxUses: maxUses,
	}
	p.joinTokens = append(p.joinTokens, t)
	return t
}

// fakeTokenRequest is the body of POST /projects/{id}/join-tokens.
type fakeTokenRequest struct {
	Description      *string `json:"description"`
	ExpiresInSeconds *int64  `json:"expires_in_seconds"`
	MaxUses          *int64  `json:"max_uses"`
}

// serveJoinTokens answers the operations of the join tokens of the project
// with projectID, of the user with email: GET of the list, newest first, a
// page at a time, without the revoked ones unless include_revoked=true,
// POST, which checks the body as the API does, and DELETE of a token. Each
// takes join_tokens.manage.
func (f *fakeAPI) serveJoinTokens(w http.ResponseWriter, r *http.Request, email, projectID, rest string, body []byte) {
	switch {
	case rest == "" && (r.Method == http.MethodGet || r.Method == http.MethodPost):
	case rest != "" && !strings.Contains(rest, "/") && r.Method == http.MethodDelete:
	default:
		writeProblem(w, http.StatusMethodNotAllowed, "method_not_allowed", "the method isn't allowed")
		return
	}
	p := f.visibleProjectLocked(email, projectID)
	switch {
	case p == nil:
		writeProjectNotFound(w)
		return
	case !slices.Contains(f.projectPermissionsLocked(email, p), "join_tokens.manage"):
		writePermissionDenied(w, "join_tokens.manage")
		return
	}
	switch r.Method {
	case http.MethodGet:
		q := r.URL.Query()
		var items []map[string]any
		for _, t := range slices.Backward(p.joinTokens) {
			if t.status() == tokenRevoked && q.Get("include_revoked") != "true" {
				continue
			}
			items = append(items, t.json(false))
		}
		writeOrderedPage(w, r, items, "id", true)
	case http.MethodPost:
		var in fakeTokenRequest
		if json.Unmarshal(body, &in) != nil {
			writeProblem(w, http.StatusBadRequest, "malformed_body", "the body isn't JSON")
			return
		}
		var errs []fieldProblem
		if in.Description != nil && utf8.RuneCountInString(*in.Description) > 10000 {
			errs = append(errs, fieldProblem{Location: "body.description", Message: "is longer than 10,000 characters"})
		}
		if in.ExpiresInSeconds != nil && (*in.ExpiresInSeconds < 60 || *in.ExpiresInSeconds > 2592000) {
			errs = append(errs, fieldProblem{Location: "body.expires_in_seconds", Message: "must be from 60 to 2,592,000"})
		}
		if in.MaxUses != nil && *in.MaxUses > 1000 {
			errs = append(errs, fieldProblem{Location: "body.max_uses", Message: "must be at most 1,000"})
		}
		if errs != nil {
			writeProblem(w, http.StatusUnprocessableEntity, "validation_failed", "the request is invalid", errs...)
			return
		}
		expires := int64(86400)
		if in.ExpiresInSeconds != nil {
			expires = *in.ExpiresInSeconds
		}
		var maxUses int64
		if in.MaxUses != nil {
			maxUses = *in.MaxUses
		}
		description := ""
		if in.Description != nil {
			description = *in.Description
		}
		t := f.addJoinTokenLocked(p, description, time.Duration(expires)*time.Second, maxUses)
		writeJSON(w, http.StatusCreated, t.json(true))
	case http.MethodDelete:
		i := slices.IndexFunc(p.joinTokens, func(t *fakeJoinToken) bool { return t.id == rest })
		if i < 0 {
			writeProblem(w, http.StatusNotFound, "join_token_not_found", "the join token doesn't exist")
			return
		}
		if p.joinTokens[i].revoked.IsZero() {
			p.joinTokens[i].revoked = fakeCreated.Add(25 * time.Hour)
		}
		w.WriteHeader(http.StatusNoContent)
	}
}
