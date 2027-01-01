package web

import (
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// The administration of single sign-on (UI-53, LATER-06): the OpenID Connect
// providers, below adminSSOPath, and the links of a user's page.

const (
	adminSSOPath    = "/admin/sso"
	newAdminSSOPath = adminSSOPath + "/new"
	// apiSSOPath is the path of the providers' settings in the API.
	apiSSOPath = "/settings/oidc-providers"
)

// The messages of the 403 pages below adminSSOPath, which say what they take.
const (
	ssoNotAllowed       = "Seeing the single sign-on providers requires the permission settings.read."
	manageSSONotAllowed = "Changing the single sign-on providers requires the permission settings.manage, which only the admin role holds."
)

// deleteProviderIntro says what deleting a provider does, on its page and on
// the form that deletes it.
const deleteProviderIntro = "Nobody can sign in through the provider any more, the links of its users go, and the domains that it enforces get sign-in links again. Everyone who signed in through it is signed out, you included if you did."

func yesNo(b bool) string {
	if b {
		return "Yes"
	}
	return "No"
}

// apiSSOProvider is an OpenID Connect provider, as the API shows one: never
// with its client secret.
type apiSSOProvider struct {
	ID              string    `json:"id"`
	Name            string    `json:"name"`
	Issuer          string    `json:"issuer"`
	ClientID        string    `json:"client_id"`
	Scopes          []string  `json:"scopes"`
	EnforcedDomains []string  `json:"enforced_domains"`
	Enabled         bool      `json:"enabled"`
	RedirectURI     string    `json:"redirect_uri"`
	CreatedAt       time.Time `json:"created_at"`
	UpdatedAt       time.Time `json:"updated_at"`
}

func (p apiSSOProvider) path() string       { return adminSSOPath + "/" + url.PathEscape(p.ID) }
func (p apiSSOProvider) deletePath() string { return p.path() + "/delete" }

// ssoProviderRequest is the body that creates or changes a provider: the
// form posts every field, but for a client secret that's kept.
type ssoProviderRequest struct {
	Name            string   `json:"name"`
	Issuer          string   `json:"issuer"`
	ClientID        string   `json:"client_id"`
	ClientSecret    string   `json:"client_secret,omitempty"`
	Scopes          []string `json:"scopes"`
	EnforcedDomains []string `json:"enforced_domains"`
	Enabled         bool     `json:"enabled"`
}

func apiSSOProviderPath(id string) string { return apiSSOPath + "/" + url.PathEscape(id) }

func (c *apiClient) ssoProviders() ([]apiSSOProvider, error) {
	return listAll[apiSSOProvider](c, apiSSOPath)
}

func (c *apiClient) ssoProvider(id string) (apiSSOProvider, error) {
	var p apiSSOProvider
	err := c.call(http.MethodGet, apiSSOProviderPath(id), nil, &p)
	return p, err
}

func (c *apiClient) createSSOProvider(in ssoProviderRequest) (apiSSOProvider, error) {
	var p apiSSOProvider
	err := c.call(http.MethodPost, apiSSOPath, in, &p)
	return p, err
}

func (c *apiClient) updateSSOProvider(id string, in ssoProviderRequest) error {
	return c.call(http.MethodPatch, apiSSOProviderPath(id), in, nil)
}

func (c *apiClient) deleteSSOProvider(id string) error {
	return c.call(http.MethodDelete, apiSSOProviderPath(id), nil, nil)
}

// userSSOLink is a user's account at a provider.
type userSSOLink struct {
	ID       string `json:"id"`
	Provider struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	} `json:"provider"`
	Subject      string    `json:"subject"`
	Email        string    `json:"email"`
	CreatedAt    time.Time `json:"created_at"`
	LastSignInAt time.Time `json:"last_sign_in_at"`
}

func (c *apiClient) userSSOLinks(userID string) ([]userSSOLink, error) {
	return listAll[userSSOLink](c, apiUserPath(userID)+"/oidc-links")
}

func (c *apiClient) deleteUserSSOLink(userID, linkID string) error {
	return c.call(http.MethodDelete, apiUserPath(userID)+"/oidc-links/"+url.PathEscape(linkID), nil, nil)
}

// ssoLinkPath returns the path that unlinks the user from the link's
// provider.
func (u apiManagedUser) ssoLinkPath(linkID string) string {
	return u.path() + "/sso-links/" + url.PathEscape(linkID) + "/delete"
}

// ssoForm is the form that creates or changes a provider.
type ssoForm struct {
	// provider is the provider that the form changes, or nil.
	provider                                         *apiSSOProvider
	failed                                           *alert
	name, issuer, clientID, secret, scopes, enforced formField
	enabled                                          checkField
}

// newSSOForm returns the form that creates a provider, or that changes p,
// with what values, a post or the provider's fields, hold. It never has a
// client secret.
func newSSOForm(p *apiSSOProvider, values url.Values) ssoForm {
	f := ssoForm{
		provider: p,
		name: formField{
			id: "name", name: "name", label: "Name", kind: "text", value: values.Get("name"), autocomplete: "off", required: true,
			hint: "What the sign-in page calls the provider, such as Company SSO: up to 100 characters.",
		},
		issuer: formField{
			id: "issuer", name: "issuer", label: "Issuer", kind: "text", value: values.Get("issuer"), autocomplete: "off",
			verbatim: true, required: true, inputMode: "url",
			hint: "The provider's https URL, exactly as its discovery document gives it. Saving reads the document.",
		},
		clientID: formField{
			id: "client-id", name: "client_id", label: "Client ID", kind: "text", value: values.Get("client_id"), autocomplete: "off",
			verbatim: true, required: true,
		},
		secret: formField{
			id: "client-secret", name: "client_secret", label: "Client secret", kind: "password", autocomplete: "new-password",
			hint: "myLab stores it encrypted, and no page shows it.", required: p == nil,
		},
		scopes: formField{
			id: "scopes", name: "scopes", label: "Scopes", kind: "text", value: values.Get("scopes"), autocomplete: "off",
			verbatim: true, required: true, hint: "What a sign-in asks for, separated by spaces: openid, and what gives a verified email address.",
		},
		enforced: formField{
			id: "enforced-domains", name: "enforced_domains", label: "Enforced email domains", kind: "text",
			value: values.Get("enforced_domains"), autocomplete: "off", verbatim: true,
			hint: "Optional, separated by spaces. Users with an address at these domains get no sign-in link while the provider is enabled. Passwords still work, such as the first admin's.",
		},
		enabled: checkField{
			id: "enabled", name: "enabled", value: "true", checked: values.Get("enabled") == "true",
			hint: "Off, nobody signs in through the provider, it enforces no domain, and everyone who signed in through it is signed out.",
		},
	}
	if p != nil {
		f.secret.hint = "Leave it empty to keep the stored one. Another issuer needs it again."
		f.issuer.hint = "The provider's https URL, exactly as its discovery document gives it. Changing it unlinks every user from the provider, and signs out everyone who signed in through it."
	}
	return f
}

// ssoFormOf returns the form that changes p, as it is.
func ssoFormOf(p apiSSOProvider) ssoForm {
	return newSSOForm(&p, url.Values{
		"name": {p.Name}, "issuer": {p.Issuer}, "client_id": {p.ClientID}, "scopes": {strings.Join(p.Scopes, " ")},
		"enforced_domains": {strings.Join(p.EnforcedDomains, " ")}, "enabled": {strconv.FormatBool(p.Enabled)},
	})
}

// request returns the API's body of the form, whose client secret is secret.
func (f ssoForm) request(secret string) ssoProviderRequest {
	return ssoProviderRequest{
		Name: f.name.value, Issuer: f.issuer.value, ClientID: f.clientID.value, ClientSecret: secret,
		Scopes: splitList(f.scopes.value), EnforcedDomains: splitList(f.enforced.value), Enabled: f.enabled.checked,
	}
}

// ssoFormFailed puts what err says under the form's fields, or in its notice,
// titled title, and returns the status to answer with.
func (s *server) ssoFormFailed(w http.ResponseWriter, r *http.Request, f *ssoForm, err error, title string) int {
	e, ok := asAPIError(err)
	if ok && e.code == "oidc_discovery_failed" {
		f.failed = &alert{kind: noticeError, title: title, message: sentence(e.detail)}
		return e.status
	}
	if ok && (e.status == http.StatusUnprocessableEntity || e.status == http.StatusConflict) {
		n := 0
		fields := []*formField{&f.name, &f.issuer, &f.clientID, &f.secret, &f.scopes, &f.enforced}
		for _, problem := range e.fields {
			name, index, _ := strings.Cut(strings.TrimPrefix(problem.Location, "body."), "[")
			for _, field := range fields {
				if field.name != name {
					continue
				}
				n++
				if field.err != "" {
					break
				}
				field.err = fieldError(field.label, problem.Message)
				// An item of a list is named by its place.
				if i, err := strconv.Atoi(strings.TrimSuffix(index, "]")); err == nil {
					if items := splitList(field.value); i >= 0 && i < len(items) {
						field.err = "“" + items[i] + "” " + strings.TrimSuffix(problem.Message, ".") + "."
					}
				}
				break
			}
		}
		if n > 0 && n == len(e.fields) {
			f.failed = &alert{kind: noticeError, title: title, message: fixBelow(n)}
			return e.status
		}
		if e.status == http.StatusConflict {
			f.failed = &alert{kind: noticeError, title: title, message: sentence(e.detail)}
			return e.status
		}
	}
	a, status := s.failure(r, err)
	passRetryAfter(w, err)
	f.failed = &a
	return status
}

// seesSSO returns h, the handler of a page below adminSSOPath, for the
// holders of settings.read, and managesSSO for those of settings.manage. The
// others get the 403 page.
func (s *server) seesSSO(h viewerHandler) http.HandlerFunc {
	return s.ssoAllowed("settings.read", ssoNotAllowed, h)
}

func (s *server) managesSSO(h viewerHandler) http.HandlerFunc {
	return s.ssoAllowed("settings.manage", manageSSONotAllowed, h)
}

func (s *server) ssoAllowed(perm, message string, h viewerHandler) http.HandlerFunc {
	return s.signedIn(func(w http.ResponseWriter, r *http.Request, v *viewer) {
		if !v.perms.can(perm) {
			s.notAllowed(w, r, v, message)
			return
		}
		h(w, r, v)
	})
}

// ssoProviderList serves GET /admin/sso: the providers, with Add provider for
// those who may.
func (s *server) ssoProviderList(w http.ResponseWriter, r *http.Request, v *viewer) {
	list, err := v.api.ssoProviders()
	if err != nil {
		s.failPage(w, r, v, err)
		return
	}
	s.render(w, r, http.StatusOK, ssoProviderListPage(s.newPage(r, v, "Single sign-on"), list, v.perms.can("settings.manage"), s.emailOff(r)))
}

// newSSOProvider serves GET /admin/sso/new: the form that adds a provider.
func (s *server) newSSOProvider(w http.ResponseWriter, r *http.Request, v *viewer) {
	f := newSSOForm(nil, url.Values{"scopes": {"openid email"}, "enabled": {"true"}})
	s.renderNewSSOProvider(w, r, v, http.StatusOK, f)
}

func (s *server) renderNewSSOProvider(w http.ResponseWriter, r *http.Request, v *viewer, status int, f ssoForm) {
	s.render(w, r, status, newSSOProviderPage(s.newPage(r, v, "Add provider"), f))
}

// createSSOProvider serves POST /admin/sso/new: it adds the provider, and
// goes to its page.
func (s *server) createSSOProvider(w http.ResponseWriter, r *http.Request, v *viewer) {
	form, ok := readForm(w, r)
	if !ok {
		return
	}
	f := newSSOForm(nil, form)
	p, err := v.api.createSSOProvider(f.request(form.Get("client_secret")))
	switch {
	case err == nil:
		s.setFlash(w, alert{kind: noticeSuccess, title: "Provider added."})
		http.Redirect(w, r, p.path(), http.StatusSeeOther)
		return
	case isUnauthenticated(err) || refused(err):
		s.failPage(w, r, v, err)
		return
	}
	status := s.ssoFormFailed(w, r, &f, err, "Provider not added.")
	s.renderNewSSOProvider(w, r, v, status, f)
}

// showSSOProvider serves GET /admin/sso/{provider_id}: the provider, and, for
// those who may, the form that changes it, and the way to delete it.
func (s *server) showSSOProvider(w http.ResponseWriter, r *http.Request, v *viewer) {
	if p, ok := s.loadSSOProvider(w, r, v); ok {
		s.renderSSOProvider(w, r, v, http.StatusOK, p, ssoFormOf(p))
	}
}

func (s *server) renderSSOProvider(w http.ResponseWriter, r *http.Request, v *viewer, status int, p apiSSOProvider, f ssoForm) {
	s.render(w, r, status, ssoProviderPage(s.newPage(r, v, p.Name), p, f, v.perms.can("settings.manage")))
}

// loadSSOProvider returns the provider that the path names. Should the API
// fail, it answers with failPage, and ok is false.
func (s *server) loadSSOProvider(w http.ResponseWriter, r *http.Request, v *viewer) (p apiSSOProvider, ok bool) {
	p, err := v.api.ssoProvider(r.PathValue("provider_id"))
	if err != nil {
		s.failPage(w, r, v, err)
		return apiSSOProvider{}, false
	}
	return p, true
}

// updateSSOProvider serves POST /admin/sso/{provider_id}: it changes the
// provider, and goes back to its page.
func (s *server) updateSSOProvider(w http.ResponseWriter, r *http.Request, v *viewer) {
	form, ok := readForm(w, r)
	if !ok {
		return
	}
	p, ok := s.loadSSOProvider(w, r, v)
	if !ok {
		return
	}
	f := newSSOForm(&p, form)
	err := v.api.updateSSOProvider(p.ID, f.request(form.Get("client_secret")))
	switch {
	case err == nil:
		s.setFlash(w, alert{kind: noticeSuccess, title: "Provider saved."})
		http.Redirect(w, r, p.path(), http.StatusSeeOther)
		return
	case isUnauthenticated(err) || refused(err):
		s.failPage(w, r, v, err)
		return
	}
	status := s.ssoFormFailed(w, r, &f, err, "Provider not saved.")
	s.renderSSOProvider(w, r, v, status, p, f)
}

// deleteSSOProviderForm serves GET /admin/sso/{provider_id}/delete: the form
// that deletes the provider.
func (s *server) deleteSSOProviderForm(w http.ResponseWriter, r *http.Request, v *viewer) {
	if p, ok := s.loadSSOProvider(w, r, v); ok {
		s.render(w, r, http.StatusOK, deleteSSOProviderPage(s.newPage(r, v, "Delete provider"), p))
	}
}

// deleteSSOProvider serves POST /admin/sso/{provider_id}/delete: it deletes
// the provider, and goes to the list.
func (s *server) deleteSSOProvider(w http.ResponseWriter, r *http.Request, v *viewer) {
	if _, ok := readForm(w, r); !ok {
		return
	}
	if err := v.api.deleteSSOProvider(r.PathValue("provider_id")); err != nil {
		s.failPage(w, r, v, err)
		return
	}
	s.setFlash(w, alert{kind: noticeSuccess, title: "Provider deleted."})
	http.Redirect(w, r, adminSSOPath, http.StatusSeeOther)
}

// ssoLinksAnchor is the id of the section of a user's page with their
// accounts at the providers.
const ssoLinksAnchor = "single-sign-on"

// unlinkUser serves POST /admin/users/{id}/sso-links/{link_id}/delete: it
// unlinks the user from their account at a provider, and goes back to their
// page.
func (s *server) unlinkUser(w http.ResponseWriter, r *http.Request, v *viewer) {
	if _, ok := readForm(w, r); !ok {
		return
	}
	if !v.perms.can("users.manage") {
		s.notAllowed(w, r, v, manageUsersNotAllowed)
		return
	}
	id := r.PathValue("id")
	err := v.api.deleteUserSSOLink(id, r.PathValue("link_id"))
	switch {
	case hasCode(err, "oidc_link_not_found"):
		s.setFlash(w, alert{kind: noticeInfo, title: "The user was unlinked already."})
	case err != nil:
		s.failPage(w, r, v, err)
		return
	default:
		s.setFlash(w, alert{
			kind: noticeSuccess, title: "User unlinked.",
			message: "They're signed out where they signed in through the provider. The next account there with their verified email address is linked in its place.",
		})
	}
	http.Redirect(w, r, userPath(id)+"#"+ssoLinksAnchor, http.StatusSeeOther) //nolint:gosec // G710: userPath escapes the ID, so the path stays below /admin/users/ on this site.
}
