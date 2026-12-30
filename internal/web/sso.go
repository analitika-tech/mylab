package web

import (
	"net/http"
	"net/url"
	"strings"
)

// Single sign-on's sign-in (UI-53, LATER-06): the sign-in page's buttons, the
// page that sends the browser to the provider, and the callback that the
// provider sends it back to.

const (
	// ssoCookie carries a single sign-on from its start to its callback, in
	// the browser that started it: the provider, the attempt's token, which
	// the callback's post to the API needs, so that nobody can finish their
	// own sign-in in someone else's browser, and where the browser goes
	// next. Another start replaces it.
	ssoCookie = "sso"
	// ssoMaxAge is how long the attempt lasts, in seconds, as the API's.
	ssoMaxAge = 10 * 60
	// ssoPath is the path below which a sign-in through a provider starts,
	// and ssoCallbackPath the one that the provider sends the browser back
	// to, the redirect URI that every provider has registered. No provider's
	// ID is callback: they're UUIDs.
	ssoPath         = "/sign-in/oidc/"
	ssoCallbackPath = ssoPath + "callback"
)

// signInProvider is an OpenID Connect provider that the sign-in page offers.
type signInProvider struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// startPath returns the path that the provider's button posts to.
func (p signInProvider) startPath() string { return ssoPath + url.PathEscape(p.ID) }

// startedSSO is the API's answer to a sign-in that starts.
type startedSSO struct {
	AuthorizationURL string `json:"authorization_url"`
	AttemptToken     string `json:"attempt_token"`
}

func (c *apiClient) signInProviders() ([]signInProvider, error) {
	return listAll[signInProvider](c, "/auth/oidc/providers")
}

func (c *apiClient) startSSO(providerID string) (startedSSO, error) {
	var st startedSSO
	err := c.call(http.MethodPost, "/auth/oidc/"+url.PathEscape(providerID)+"/start", nil, &st)
	return st, err
}

func (c *apiClient) finishSSO(a ssoAttempt, code, state string) (signInResponse, error) {
	var res signInResponse
	body := map[string]string{"code": code, "state": state, "attempt_token": a.token}
	err := c.call(http.MethodPost, "/auth/oidc/"+url.PathEscape(a.providerID)+"/callback", body, &res)
	return res, err
}

// ssoAttempt is what ssoCookie carries.
type ssoAttempt struct {
	providerID, token, next string
}

func (a ssoAttempt) encode() string {
	return url.Values{"provider": {a.providerID}, "token": {a.token}, "next": {a.next}}.Encode()
}

// takeSSOAttempt returns the single sign-on that r's browser started, and
// deletes its cookie. ok is false when it has none.
func (s *server) takeSSOAttempt(w http.ResponseWriter, r *http.Request) (a ssoAttempt, ok bool) {
	c, err := r.Cookie(s.cookieName(ssoCookie))
	if err != nil {
		return ssoAttempt{next: "/"}, false
	}
	http.SetCookie(w, s.cookie(ssoCookie, "", -1))
	v, err := url.ParseQuery(c.Value)
	a = ssoAttempt{providerID: v.Get("provider"), token: v.Get("token"), next: localPath(v.Get("next"))}
	return a, err == nil && a.providerID != "" && a.token != ""
}

// startSSO serves POST /sign-in/oidc/{provider_id}: it starts a sign-in
// through the provider, and answers with the page that takes the browser
// there. It's a page, and not a redirect, since browsers hold the redirects
// of a form's post to the Content-Security-Policy's form-action, which allows
// this site alone.
func (s *server) startSSO(w http.ResponseWriter, r *http.Request) {
	form, ok := readForm(w, r)
	if !ok {
		return
	}
	v := newSignInView(localPath(form.Get("next")))
	id := r.PathValue("provider_id")
	st, err := s.api(r, "").startSSO(id)
	var to *url.URL
	if err == nil {
		// The API checks it too: the page takes the browser nowhere but to
		// a site over HTTPS.
		if to, err = url.Parse(st.AuthorizationURL); err != nil || to.Scheme != "https" || to.Host == "" {
			s.log.Error("the API answered a single sign-on without an https URL", "provider_id", id)
			http.Error(w, "Internal server error", http.StatusInternalServerError)
			return
		}
	}
	if err != nil {
		a, status := s.ssoFailure(r, err)
		v.ssoFailed = &a
		passRetryAfter(w, err)
		s.renderSignIn(w, r, status, v)
		return
	}
	noStore(w)
	http.SetCookie(w, s.cookie(ssoCookie, ssoAttempt{providerID: id, token: st.AttemptToken, next: v.next}.encode(), ssoMaxAge))
	w.Header().Set("Refresh", "0; url="+to.String())
	p := s.newPage(r, nil, "Sign in")
	p.path = signInPath(v.next)
	s.render(w, r, http.StatusOK, ssoRedirectPage(p, to.String(), to.Host))
}

// finishSSO serves GET /sign-in/oidc/callback, where the provider sends the
// browser back to: it finishes the sign-in that this browser started, and
// goes on to its next, or to the device login that it remembers
// (afterSignIn). One that fails goes back to sign in, saying why. Either way
// the browser leaves the callback's URL, which holds the code.
func (s *server) finishSSO(w http.ResponseWriter, r *http.Request) {
	noStore(w)
	a, ok := s.takeSSOAttempt(w, r)
	fail := func(notice alert) {
		s.setFlash(w, notice)
		http.Redirect(w, r, signInPath(a.next), http.StatusSeeOther) //nolint:gosec // G710: signInPath escapes next, so the path stays /sign-in on this site.
	}
	q := r.URL.Query()
	switch {
	case !ok:
		fail(ssoExpired)
		return
	case q.Get("error") != "":
		// The provider's words aren't shown: anyone can make a link with
		// others.
		s.log.Info("a provider refused a single sign-on", "provider_id", a.providerID, "access_denied", q.Get("error") == "access_denied")
		fail(alert{
			kind: noticeError, title: "Not signed in.",
			message: "The provider didn't sign you in, or you canceled there. Try again, or ask your admin.",
		})
		return
	}
	res, err := s.api(r, "").finishSSO(a, q.Get("code"), q.Get("state"))
	if err != nil {
		notice, _ := s.ssoFailure(r, err)
		fail(notice)
		return
	}
	s.startSession(w, r, res)
	http.Redirect(w, r, s.afterSignIn(w, r, a.next), http.StatusSeeOther) //nolint:gosec // G710: localPath allows only paths on this site.
}

// ssoExpired is the notice of a single sign-on that can't finish: the browser
// started none, or it was used, or it ended.
var ssoExpired = alert{
	kind: noticeError, title: "Not signed in.",
	message: "The single sign-on ended, was used already, or started in another browser. It lasts 10 minutes. Start again.",
}

// ssoFailure returns the notice of a single sign-on that failed with err, and
// the status to answer with: what the API says, for the reasons that the user
// can do something about.
func (s *server) ssoFailure(r *http.Request, err error) (alert, int) {
	e, ok := asAPIError(err)
	if !ok {
		return s.failure(r, err)
	}
	switch e.code {
	case "invalid_or_expired_oidc_attempt":
		return ssoExpired, e.status
	case "sso_user_not_found", "sso_identity_mismatch", "sso_other_provider_required", "oidc_sign_in_failed",
		"oidc_provider_unavailable":
		return alert{kind: noticeError, title: "Not signed in.", message: sentence(e.detail)}, e.status
	case "oidc_provider_not_found":
		return alert{
			kind: noticeError, title: "Not signed in.",
			message: "That provider isn't there any more. Sign in another way.",
		}, e.status
	}
	return s.failure(r, err)
}

// splitList splits what a field of a form holds into its items, which
// spaces, commas and line breaks separate.
func splitList(text string) []string {
	items := strings.FieldsFunc(text, func(r rune) bool { return r == ',' || r == ' ' || r == '\n' || r == '\r' || r == '\t' })
	if items == nil {
		// The API wants a list.
		return []string{}
	}
	return items
}
