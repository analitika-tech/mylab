package web

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

const ssoCallbackURL = ssoCallbackPath + "?code=" + fakeSSOCode + "&state=" + fakeSSOState

// startSSO starts a sign-in through p in b, from the sign-in page with next.
func startSSO(t *testing.T, b *browser, p *apiSSOProvider, next string) {
	t.Helper()
	rec := b.post(ssoPath+p.ID, map[string]string{"next": next})
	checkPage(t, "a start", rec, http.StatusOK, "Taking you to id.example.com to sign in")
	if got, want := rec.Header().Get("Refresh"), "0; url=https://id.example.com/authorize?client_id=mylab&state="+fakeSSOState; got != want {
		t.Errorf("a start: Refresh %q, want %q", got, want)
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("a start: Cache-Control %q, want no-store", got)
	}
	if body := rec.Body.String(); strings.Contains(body, "mla_") {
		t.Errorf("a start: the page has the attempt's token")
	}
	var found bool
	for _, c := range rec.Result().Cookies() {
		if c.Name != ssoCookie {
			continue
		}
		found = true
		if !c.HttpOnly || c.SameSite != http.SameSiteLaxMode || c.MaxAge != ssoMaxAge {
			t.Errorf("a start: the cookie is %v, want HttpOnly, SameSite=Lax, for 10 minutes", c)
		}
	}
	if !found {
		t.Error("a start sets no cookie")
	}
}

func TestSSOSignIn(t *testing.T) {
	for next, want := range map[string]string{"/styleguide?x=1": "/styleguide?x=1", "": "/", "//evil.example/": "/"} {
		api := newFakeAPI().withAdmin().withMember()
		p := api.addSSOProvider("Company SSO")
		api.addSSOProvider("Off").Enabled = false
		api.sso.signsIn = memberEmail
		b := newBrowser(t, Config{}, api, nil)
		rec := b.get("/sign-in?next=" + url.QueryEscape(next))
		checkPage(t, "the sign-in page", rec, http.StatusOK, "With single sign-on", "Continue with Company SSO")
		if contains(rec, "Continue with Off") {
			t.Error("the sign-in page offers a disabled provider")
		}
		startSSO(t, b, p, next)
		checkRedirect(t, "the callback with next "+next, b.get(ssoCallbackURL), want)
		if b.cookies[sessionCookie] == "" || b.cookies[ssoCookie] != "" {
			t.Errorf("after the callback: the cookies are %v, want a session and no attempt", b.cookies)
		}
	}
}

// The page without providers, or whose API can't list them, is as it was.
func TestSSONotOffered(t *testing.T) {
	api := newFakeAPI().withAdmin()
	b := newBrowser(t, Config{}, api, nil)
	if rec := b.get("/sign-in"); contains(rec, "single sign-on") {
		t.Error("without providers: the page offers single sign-on")
	}
	api.addSSOProvider("Company SSO")
	api.sso.listBroken = true
	rec := b.get("/sign-in")
	checkPage(t, "the page when the list fails", rec, http.StatusOK, "With your password")
	if contains(rec, "single sign-on") {
		t.Error("when the list fails: the page offers single sign-on")
	}
}

// TestSSOFails checks that a callback signs in only the browser that started
// the sign-in, once, and that one that fails leaves the callback's URL.
func TestSSOFails(t *testing.T) {
	const ended = "The single sign-on ended, was used already, or started in another browser."
	for _, tc := range []struct {
		name, target string
		started      bool
		want         string
	}{
		{"in a browser that started none", ssoCallbackURL, false, ended},
		{"with another state", ssoCallbackPath + "?code=" + fakeSSOCode + "&state=mlo_other", true, ended},
		{"without a code", ssoCallbackPath + "?state=" + fakeSSOState, true, "The provider's answer doesn't prove who you are."},
		{"of nobody's account", ssoCallbackPath + "?code=" + fakeSSOUnknownCode + "&state=" + fakeSSOState, true, "ask your myLab admin for an invite."},
		{"with the provider's error", ssoCallbackPath + "?error=access_denied&error_description=Call+555+now&state=" + fakeSSOState, true, "The provider didn't sign you in"},
	} {
		api := newFakeAPI().withAdmin()
		p := api.addSSOProvider("Company SSO")
		api.sso.signsIn = adminEmail
		b := newBrowser(t, Config{}, api, nil)
		back := "/sign-in"
		if tc.started {
			startSSO(t, b, p, "/styleguide")
			back = "/sign-in?next=%2Fstyleguide"
		}
		checkRedirect(t, "a callback "+tc.name, b.get(tc.target), back)
		rec := b.get(back)
		checkPage(t, "after a callback "+tc.name, rec, http.StatusOK, "Not signed in.", tc.want)
		if contains(rec, "555") {
			t.Errorf("a callback %s: the page shows the URL's words", tc.name)
		}
		if b.cookies[sessionCookie] != "" || b.cookies[ssoCookie] != "" {
			t.Errorf("a callback %s: the cookies are %v, want no session and no attempt", tc.name, b.cookies)
		}
		if tc.started {
			checkRedirect(t, "a second callback", b.get(ssoCallbackURL), "/sign-in")
			if b.cookies[sessionCookie] != "" {
				t.Errorf("a second callback after one %s signs in", tc.name)
			}
		}
	}
}

func TestSSOStartFails(t *testing.T) {
	api := newFakeAPI().withAdmin()
	p := api.addSSOProvider("Company SSO")
	b := newBrowser(t, Config{}, api, nil)
	checkPage(t, "a start at no provider", b.post(ssoPath+"sso-none", nil), http.StatusNotFound, "That provider isn't there any more.")
	api.sso.down = true
	checkPage(t, "a start at a provider that's down", b.post(ssoPath+p.ID, nil), http.StatusServiceUnavailable, "The provider doesn't answer the master")
	api.sso.down = false
	api.sso.authorizationURL = "javascript:alert(1)"
	rec := b.post(ssoPath+p.ID, nil)
	if rec.Code != http.StatusInternalServerError || rec.Header().Get("Refresh") != "" {
		t.Errorf("a start whose URL isn't https: status %d, Refresh %q, want 500 and none", rec.Code, rec.Header().Get("Refresh"))
	}
	if b.cookies[ssoCookie] != "" {
		t.Error("a start that failed sets the cookie")
	}
}

func TestSSOSecretsStayOutOfLogs(t *testing.T) {
	var logs bytes.Buffer
	api := newFakeAPI().withAdmin()
	p := api.addSSOProvider("Company SSO")
	b := newBrowser(t, Config{}, api, slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	startSSO(t, b, p, "")
	b.get(ssoCallbackPath + "?error=x&code=sesame&state=mlo_open")
	b.get(ssoCallbackPath + "?code=sesame&state=mlo_open")
	for _, s := range []string{"mla_", "mlo_", "sesame"} {
		if strings.Contains(logs.String(), s) {
			t.Errorf("the log contains %q:\n%s", s, logs.String())
		}
	}
}

func TestSSOProviders(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	b := signedInAs(t, api, adminEmail)
	checkPage(t, "the empty list", b.get(adminSSOPath), http.StatusOK, "There are no providers yet", "Add provider")
	checkPage(t, "the form", b.get(newAdminSSOPath), http.StatusOK, ssoCallbackPath, "openid email")

	form := map[string]string{
		"name": "Company SSO", "issuer": "http://id.example.com", "client_id": "mylab", "client_secret": "sesame open",
		"scopes": "openid  email profile", "enforced_domains": "example.com, nope", "enabled": "true",
	}
	rec := b.post(newAdminSSOPath, form)
	checkPage(t, "an invalid provider", rec, http.StatusUnprocessableEntity, "Provider not added.", "Fix the errors below",
		"Issuer must be an https URL", "“nope” isn't an email domain, such as example.com.")
	checkHTML(t, "an invalid provider", rec, `value="example.com, nope"`)
	if contains(rec, "sesame") {
		t.Error("an invalid provider: the page has the client secret")
	}
	form["issuer"], form["enforced_domains"] = "https://down.example.com", "example.com"
	checkPage(t, "a provider that's down", b.post(newAdminSSOPath, form), http.StatusUnprocessableEntity, "The master can't use the issuer: it didn't answer.")

	form["issuer"] = "https://id.example.com"
	rec = b.post(newAdminSSOPath, form)
	if len(api.sso.providers) != 1 {
		t.Fatalf("a provider: status %d, want it created", rec.Code)
	}
	p := api.sso.providers[0]
	checkRedirect(t, "a provider", rec, p.path())
	if api.sso.secrets[p.ID] != "sesame open" || strings.Join(p.Scopes, "|") != "openid|email|profile" || !p.Enabled {
		t.Errorf("the provider is %+v, with the secret %q", p, api.sso.secrets[p.ID])
	}
	rec = b.get(p.path())
	checkPage(t, "its page", rec, http.StatusOK, "Provider added.", p.RedirectURI, "example.com", "Delete provider")
	if contains(rec, "sesame") {
		t.Error("its page has the client secret")
	}
	checkPage(t, "the list", b.get(adminSSOPath), http.StatusOK, "Company SSO", "https://id.example.com")

	// Without enabled and a new secret: it's off, and keeps its secret.
	delete(form, "enabled")
	delete(form, "client_secret")
	form["enforced_domains"] = ""
	checkRedirect(t, "a change", b.post(p.path(), form), p.path())
	if p.Enabled || len(p.EnforcedDomains) != 0 || api.sso.secrets[p.ID] != "sesame open" {
		t.Errorf("after a change: the provider is %+v, with the secret %q", p, api.sso.secrets[p.ID])
	}
	api.addSSOProvider("Other")
	form["name"] = "Other"
	checkPage(t, "a name that's taken", b.post(p.path(), form), http.StatusConflict, "Provider not saved.", "Another provider has the name.")

	checkPage(t, "the delete form", b.get(p.deletePath()), http.StatusOK, "Delete provider")
	checkRedirect(t, "the deletion", b.post(p.deletePath(), nil), adminSSOPath)
	checkPage(t, "its page after it", b.get(p.path()), http.StatusNotFound)
}

// Holders of settings.read see the providers, and change none; the others see
// none, nor the link to them.
func TestSSOProvidersNotAllowed(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	p := api.addSSOProvider("Company SSO")
	member := signedInAs(t, api, memberEmail)
	for _, target := range []string{adminSSOPath, p.path()} {
		rec := member.get(target)
		checkPage(t, "GET "+target+" as a member", rec, http.StatusForbidden, ssoNotAllowed)
		if contains(rec, `href="/admin/sso"`) {
			t.Error("a member's side navigation links to the providers")
		}
	}
	api.addRole("settings-reader", "platform", []string{"settings.read"})
	setPlatformRolesOf(api, memberEmail, "settings-reader")
	rec := member.get(adminSSOPath)
	checkPage(t, "the list as a reader", rec, http.StatusOK, "Company SSO")
	checkHTML(t, "the list as a reader", rec, `href="/admin/sso"`)
	rec = member.get(p.path())
	checkPage(t, "a provider as a reader", rec, http.StatusOK, p.RedirectURI)
	if contains(rec, "Edit provider") || contains(rec, "Delete provider") {
		t.Error("a reader's page has the forms")
	}
	for _, target := range []string{newAdminSSOPath, p.path(), p.deletePath()} {
		checkPage(t, "POST "+target+" as a reader", member.post(target, nil), http.StatusForbidden, manageSSONotAllowed)
	}
}

func TestUnlinkUser(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	p := api.addSSOProvider("Company SSO")
	l := api.linkSSO(memberEmail, p)
	b := signedInAs(t, api, adminEmail)
	page, target := userURL(memberEmail), userURL(memberEmail)+"/sso-links/"+l.id+"/delete"
	checkPage(t, "a linked user", b.get(page), http.StatusOK, "Company SSO", "subject-"+l.id, "or single sign-on", target)
	checkPage(t, "an unlink as a member", signedInAs(t, api, memberEmail).post(target, nil), http.StatusForbidden, manageUsersNotAllowed)
	checkRedirect(t, "an unlink", b.post(target, nil), page+"#"+ssoLinksAnchor)
	rec := b.get(page)
	checkPage(t, "the user after it", rec, http.StatusOK, "User unlinked.")
	if contains(rec, "subject-") {
		t.Error("the user is still linked")
	}
	checkRedirect(t, "a second unlink", b.post(target, nil), page+"#"+ssoLinksAnchor)
}

func TestSSOSessionLabel(t *testing.T) {
	api := newFakeAPI().withAdmin()
	b := signedInAs(t, api, adminEmail)
	api.signInWith(adminEmail, "oidc", time.Now(), time.Now())
	checkPage(t, "the account", b.get("/account"), http.StatusOK, "Single sign-on")
}
