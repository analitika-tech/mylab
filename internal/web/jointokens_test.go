package web

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

func joinTokensURL(p *fakeProject) string { return "/projects/" + p.id + "/join-tokens" }

// withTokensLab is withWorkersLab, with three join tokens of the lab: one
// that's active, used once of three times, one that's expired, and one
// that's revoked.
func withTokensLab(api *fakeAPI) (*fakeProject, []*fakeJoinToken) {
	lab, _, _ := withWorkersLab(api)
	active := api.addJoinToken(lab, "The <lab> VMs", 7*24*time.Hour, 3)
	active.uses = 1
	expired := api.addJoinToken(lab, "", -time.Hour, 0)
	revoked := api.addJoinToken(lab, "Old", time.Hour, 0)
	revoked.revoked = fakeCreated.Add(25 * time.Hour)
	return lab, []*fakeJoinToken{active, expired, revoked}
}

func TestJoinTokenList(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab, tokens := withTokensLab(api)
	active, expired := tokens[0], tokens[1]
	expired.runID = "run-0042"
	list := joinTokensURL(lab)
	admin := signedInAs(t, api, adminEmail)

	// The list has the tokens that aren't revoked, newest first, each with
	// its description, escaped, its status, its uses, its expiry, and
	// Revoke while it's active, with the form that creates one; no token
	// shows.
	rec := admin.get(list)
	checkPage(t, "GET the join tokens", rec, http.StatusOK, "Create join token", "The <lab> VMs", "Its run")
	checkInOrder(t, "GET the join tokens", rec, ">None", "Expired", "The &lt;lab&gt; VMs", "Active", "1 of 3")
	checkHTML(t, "GET the join tokens", rec, `<title>Join tokens · Lab · myLab</title>`,
		`<a href="`+list+`/`+active.id+`/revoke" class="btn btn-sm btn-danger-ghost">`,
		`<a href="/projects/`+lab.id+`/runs/run-0042" class="link whitespace-nowrap">Its run</a>`,
		`<option value="86400" selected>1 day</option>`,
		`<a href="`+list+`" class="sidenav-link" aria-current="page">`)
	body := rec.Body.String()
	switch {
	case strings.Contains(body, "Old"):
		t.Error("GET the join tokens: the revoked token, want it only with include_revoked")
	case strings.Contains(body, list+"/"+expired.id+"/revoke"):
		t.Error("GET the join tokens: Revoke for an expired token, want it only for active ones")
	case strings.Contains(body, "mlj_"):
		t.Error("GET the join tokens: a token, want none but a new one")
	}
	rec = admin.get(list + "?include_revoked=true")
	checkPage(t, "GET the join tokens with the revoked", rec, http.StatusOK, "Old", "Revoked")
	checkHTML(t, "GET the join tokens with the revoked", rec, `<a href="`+list+`?include_revoked=true" class="px-2 sm:px-4" aria-current="page">All</a>`)
	if calls := callsOf(api, http.MethodGet, joinTokensAPIPath(lab.id)); !strings.Contains(calls[len(calls)-1].query, "include_revoked=true") {
		t.Errorf("GET the join tokens with the revoked: the API got %q", calls[len(calls)-1].query)
	}

	// A member without join_tokens.manage gets the 403 page, without a
	// call, and no link to it.
	m := signedInAs(t, api, memberEmail)
	before := len(callsOf(api, http.MethodGet, joinTokensAPIPath(lab.id)))
	checkPage(t, "GET the join tokens, as a member", m.get(list), http.StatusForbidden, joinTokensNotAllowed)
	if len(callsOf(api, http.MethodGet, joinTokensAPIPath(lab.id))) != before {
		t.Error("GET the join tokens, as a member: a call of the API, want none")
	}
}

func TestCreateJoinToken(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab, _ := withTokensLab(api)
	list := joinTokensURL(lab)
	admin := signedInAs(t, api, adminEmail)

	// Creating sends what the form has, and goes to the list, with the
	// token in a cookie that's encrypted, never in the URL.
	rec := admin.postValues(list, url.Values{"description": {"vm-4\r\nand vm-5"}, "expires_in_seconds": {"3600"}, "max_uses": {"2"}})
	checkRedirect(t, "POST a join token", rec, list)
	calls := callsOf(api, http.MethodPost, joinTokensAPIPath(lab.id))
	var in map[string]any
	_ = json.Unmarshal([]byte(calls[len(calls)-1].body), &in)
	if in["description"] != "vm-4\nand vm-5" || in["expires_in_seconds"] != float64(3600) || in["max_uses"] != float64(2) {
		t.Errorf("POST a join token: the API got %s", calls[len(calls)-1].body)
	}
	created := lab.joinTokens[len(lab.joinTokens)-1]
	cookie := admin.cookies[newTokenCookie]
	if cookie == "" || strings.Contains(cookie, created.token) || strings.Contains(rec.Header().Get("Location"), "mlj_") {
		t.Fatalf("POST a join token: cookie %q, Location %q; want the token sealed in the cookie only", cookie, rec.Header().Get("Location"))
	}
	if sc := rec.Header().Get("Set-Cookie"); !strings.Contains(sc, "HttpOnly") || !strings.Contains(sc, "Max-Age=60") {
		t.Errorf("POST a join token: Set-Cookie %q, want HttpOnly, for a minute", sc)
	}

	// The list shows it once, with a copy button, and deletes the cookie,
	// so a reload doesn't show it again.
	rec = admin.get(list)
	checkPage(t, "GET the join tokens after creating one", rec, http.StatusOK, "Join token created.", "no page shows it again")
	checkHTML(t, "GET the join tokens after creating one", rec,
		`<dd id="new-join-token" class="font-mono text-code-02 break-all">`+created.token+`</dd>`, `<copy-button for="new-join-token"`)
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("GET the join tokens after creating one: Cache-Control %q, want no-store", rec.Header().Get("Cache-Control"))
	}
	if strings.Contains(admin.get(list).Body.String(), created.token) {
		t.Error("GET the join tokens again: the token, want it shown once")
	}

	// A cookie that this process didn't seal, or another project's, shows
	// nothing.
	other := api.addProject("Other", nil)
	for name, value := range map[string]string{"forged": "bWxqX2ZvcmdlZA", "another project's": ""} {
		b := signedInAs(t, api, adminEmail)
		target := list
		if value == "" {
			b.postValues(joinTokensURL(other), url.Values{"expires_in_seconds": {"3600"}})
		} else {
			b.cookies[newTokenCookie] = value
		}
		if body := b.get(target).Body.String(); strings.Contains(body, "Join token created.") || strings.Contains(body, "mlj_") {
			t.Errorf("GET the join tokens with %s cookie: a token, want none", name)
		}
	}

	// What the form can't send shows under its field, without a call; what
	// the API refuses too, and the form keeps what was entered.
	posts := func() int { return len(callsOf(api, http.MethodPost, joinTokensAPIPath(lab.id))) }
	for _, tc := range []struct {
		name   string
		values url.Values
		calls  int
		html   string
	}{
		{"uses of 0", url.Values{"max_uses": {"0"}, "expires_in_seconds": {"86400"}}, 0,
			`<p id="max_uses-error" class="error">Uses must be a whole number of at least 1, or empty.</p>`},
		{"an expiry that isn't one", url.Values{"expires_in_seconds": {"5"}}, 0,
			`<p id="expires_in_seconds-error" class="error">Choose how long the token works.</p>`},
		{"too many uses", url.Values{"max_uses": {"5000"}, "expires_in_seconds": {"86400"}}, 1,
			`<p id="max_uses-error" class="error">Uses must be at most 1,000.</p>`},
		{"a description too long", url.Values{"description": {strings.Repeat("x", 10001)}, "expires_in_seconds": {"86400"}}, 1,
			`<p id="description-error" class="error">Description is longer than 10,000 characters.</p>`},
	} {
		before := posts()
		rec := admin.postValues(list, tc.values)
		checkPage(t, "POST a join token with "+tc.name, rec, http.StatusUnprocessableEntity, "Join token not created.", "Fix the error below and try again.")
		checkHTML(t, "POST a join token with "+tc.name, rec, tc.html)
		if got := posts() - before; got != tc.calls {
			t.Errorf("POST a join token with %s: %d calls, want %d", tc.name, got, tc.calls)
		}
		if admin.cookies[newTokenCookie] != "" {
			t.Errorf("POST a join token with %s: a token's cookie, want none", tc.name)
		}
	}

	// A member without join_tokens.manage gets the 403 page, without a
	// call.
	before := posts()
	checkPage(t, "POST a join token, as a member", signedInAs(t, api, memberEmail).postValues(list, url.Values{"expires_in_seconds": {"3600"}}),
		http.StatusForbidden, joinTokensNotAllowed)
	if posts() != before {
		t.Error("POST a join token, as a member: a call of the API, want none")
	}
}

func TestRevokeJoinToken(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab, tokens := withTokensLab(api)
	active, revoked := tokens[0], tokens[2]
	list := joinTokensURL(lab)
	admin := signedInAs(t, api, adminEmail)
	form := list + "/" + active.id + "/revoke"

	// Revoking asks to confirm first, with the token's description, uses
	// and expiry, then revokes it, and goes back to the list.
	rec := admin.get(form)
	checkPage(t, "GET Revoke join token", rec, http.StatusOK, "The <lab> VMs", "1 of 3", "The workers that it registered stay")
	checkHTML(t, "GET Revoke join token", rec, `<form method="post" action="`+form+`"`,
		`<button type="submit" class="btn btn-danger-ghost">Revoke join token</button>`)
	if len(callsOf(api, http.MethodDelete, joinTokenAPIPath(lab.id, active.id))) != 0 {
		t.Error("GET Revoke join token: a call that revokes it, want none")
	}
	checkRedirect(t, "POST Revoke join token", admin.postValues(form, url.Values{}), list)
	if len(callsOf(api, http.MethodDelete, joinTokenAPIPath(lab.id, active.id))) != 1 || active.revoked.IsZero() {
		t.Error("POST Revoke join token: the token isn't revoked")
	}
	checkPage(t, "GET the join tokens after revoking one", admin.get(list), http.StatusOK, "Join token revoked.")

	// One that's revoked already has nothing to revoke; one that doesn't
	// exist is the 404 page.
	rec = admin.get(list + "/" + revoked.id + "/revoke")
	checkPage(t, "GET Revoke join token of a revoked one", rec, http.StatusOK, "It's revoked, so it registers no more workers already.")
	if strings.Contains(rec.Body.String(), `method="post"`+` action="`+list) {
		t.Error("GET Revoke join token of a revoked one: the form, want none")
	}
	checkPage(t, "GET Revoke join token of none", admin.get(list+"/nope/revoke"), http.StatusNotFound, "Page not found")
	checkPage(t, "POST Revoke join token of none", admin.postValues(list+"/nope/revoke", url.Values{}), http.StatusNotFound, "Page not found")

	// A member without join_tokens.manage gets the 403 page, without a
	// call.
	m := signedInAs(t, api, memberEmail)
	checkPage(t, "GET Revoke join token, as a member", m.get(form), http.StatusForbidden, joinTokensNotAllowed)
	checkPage(t, "POST Revoke join token, as a member", m.postValues(form, url.Values{}), http.StatusForbidden, joinTokensNotAllowed)
	if len(callsOf(api, http.MethodDelete, joinTokenAPIPath(lab.id, active.id))) != 1 {
		t.Error("Revoke join token, as a member: a call of the API, want none")
	}
}
