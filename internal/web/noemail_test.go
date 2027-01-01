package web

import (
	"net/http"
	"strings"
	"testing"
	"time"
)

// On a master without email, each page that would offer what needs one says
// so instead, and the rest of it works.
func TestPagesWithoutEmail(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab := api.addProject("Lab", map[string][]string{memberEmail: {"viewer"}})
	api.addInvite("ann@lab.test", adminEmail, time.Now(), fakeGrant{project: lab.id, role: "viewer"})
	b := signedInAs(t, api, adminEmail)
	checkRedirect(t, "add an email rule", b.post("/settings/alerts/rules", map[string]string{"channel": "email",
		"min_severity": "critical", "on_fired": "1"}), "/settings/alerts")
	rule := api.alertData.rules[adminEmail][0]["id"].(string)
	offers := map[string]string{
		"/admin/invites":     "/resend\"",
		"/admin/invites/new": "Send invite",
		"/admin/users":       "Invite user",
		"/settings/alerts":   rulePath(rule) + "/test",
	}
	for path, offer := range offers {
		rec := b.get(path)
		checkHTML(t, "GET "+path+", with email", rec, offer)
		if strings.Contains(rec.Body.String(), "Email isn't set up") {
			t.Errorf("GET %s, with email: it says that email isn't set up", path)
		}
	}

	api.noEmail = true
	for path, offer := range offers {
		rec := b.get(path)
		checkPage(t, "GET "+path, rec, http.StatusOK, "Email isn't set up.", "How to set it up")
		if strings.Contains(rec.Body.String(), offer) {
			t.Errorf("GET %s: the page offers %s", path, offer)
		}
	}
	checkPage(t, "the pending invite", b.get("/admin/invites"), http.StatusOK, "ann@lab.test", "Revoke")
	rec := b.get("/settings/alerts")
	checkHTML(t, "the channels", rec, `value="webhook"`)
	if strings.Contains(rec.Body.String(), `value="email"`) {
		t.Error("GET /settings/alerts: the form offers email")
	}

	guest := newBrowser(t, Config{}, api, nil)
	rec = guest.get("/sign-in")
	checkHTML(t, "GET /sign-in", rec, "With your password", "Email isn't set up on this myLab, so it can't send sign-in links.")
	if strings.Contains(rec.Body.String(), "Email me a link") {
		t.Error("GET /sign-in: the page offers a link")
	}
	rec = guest.post("/sign-in/link", map[string]string{"email": adminEmail})
	checkPage(t, "POST /sign-in/link", rec, http.StatusConflict, "With your password")
	checkHTML(t, "POST /sign-in/link", rec, "Email isn't set up on this myLab")
	rec = guest.post("/accept-invite", map[string]string{"token": "mli_wrong"})
	checkPage(t, "a link that doesn't work", rec, http.StatusUnprocessableEntity, "This myLab can't email a sign-in link: email isn't set up.")
	if strings.Contains(rec.Body.String(), "/sign-in/link") {
		t.Error("a link that doesn't work: the page offers a sign-in link")
	}
}
