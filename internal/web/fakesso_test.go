package web

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"
)

// The state and the code of the fake provider's answer, and a code that it
// answers for someone whom no user is.
const (
	fakeSSOState       = "mlo_state"
	fakeSSOCode        = "code-1"
	fakeSSOUnknownCode = "code-unknown"
	fakeSSOSecret      = "fake client secret" //nolint:gosec // G101: not a credential.
)

// fakeSSO is the single sign-on of fakeAPI.
type fakeSSO struct {
	providers []*apiSSOProvider
	// secrets are the client secrets, by the provider's ID.
	secrets map[string]string
	links   []*fakeSSOLink
	// attempts are the providers of the sign-ins under way, by token.
	attempts map[string]string
	// signsIn is the email of the user whom fakeSSOCode signs in.
	signsIn string
	// listBroken makes the sign-in page's list answer 500, and down a start
	// 503.
	listBroken, down bool
	// authorizationURL replaces the start's, when it's set.
	authorizationURL string
}

type fakeSSOLink struct {
	id, email, providerID string
}

// addSSOProvider adds an enabled provider named name.
func (f *fakeAPI) addSSOProvider(name string) *apiSSOProvider {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.addSSOProviderLocked(name)
}

func (f *fakeAPI) addSSOProviderLocked(name string) *apiSSOProvider {
	f.nextID++
	p := &apiSSOProvider{
		ID: fmt.Sprintf("sso-%d", f.nextID), Name: name, Issuer: "https://id.example.com", ClientID: "mylab",
		Scopes: []string{"openid", "email"}, EnforcedDomains: []string{}, Enabled: true,
		RedirectURI: "https://mylab.example.com" + ssoCallbackPath, CreatedAt: fakeCreated, UpdatedAt: fakeCreated,
	}
	f.sso.providers = append(f.sso.providers, p)
	if f.sso.secrets == nil {
		f.sso.secrets, f.sso.attempts = map[string]string{}, map[string]string{}
	}
	f.sso.secrets[p.ID] = fakeSSOSecret
	return p
}

// linkSSO links the user with email to an account at p.
func (f *fakeAPI) linkSSO(email string, p *apiSSOProvider) *fakeSSOLink {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.nextID++
	l := &fakeSSOLink{id: fmt.Sprintf("link-%d", f.nextID), email: email, providerID: p.ID}
	f.sso.links = append(f.sso.links, l)
	return l
}

func (f *fakeAPI) ssoProviderLocked(id string) *apiSSOProvider {
	if i := slices.IndexFunc(f.sso.providers, func(p *apiSSOProvider) bool { return p.ID == id }); i >= 0 {
		return f.sso.providers[i]
	}
	return nil
}

// serveSSO answers the operations of single sign-on, and reports whether op
// is one.
func (f *fakeAPI) serveSSO(w http.ResponseWriter, r *http.Request, op, session string, body []byte) bool {
	method, path, _ := strings.Cut(op, " ")
	if rest, ok := strings.CutPrefix(path, "/auth/oidc/"); ok {
		f.serveSSOSignIn(w, r, method, rest, body)
		return true
	}
	if rest, ok := strings.CutPrefix(path, "/settings/oidc-providers"); ok {
		if session == "" {
			writeUnauthenticated(w)
			return true
		}
		f.serveSSOProviders(w, r, method, strings.TrimPrefix(rest, "/"), session, body)
		return true
	}
	if rest, ok := strings.CutPrefix(path, "/users/"); ok {
		if id, link, ok := strings.Cut(rest, "/oidc-links"); ok {
			f.serveSSOLinks(w, r, method, session, fakeUserEmail(id), strings.TrimPrefix(link, "/"))
			return true
		}
	}
	return false
}

func (f *fakeAPI) serveSSOSignIn(w http.ResponseWriter, r *http.Request, method, rest string, body []byte) {
	if rest == "providers" {
		if f.sso.listBroken {
			writeProblem(w, http.StatusInternalServerError, "internal", "internal server error")
			return
		}
		items := []map[string]any{}
		for _, p := range f.sso.providers {
			if p.Enabled {
				items = append(items, map[string]any{"id": p.ID, "name": p.Name})
			}
		}
		writePage(w, r, items)
		return
	}
	id, step, _ := strings.Cut(rest, "/")
	p := f.ssoProviderLocked(id)
	switch {
	case p == nil || !p.Enabled:
		writeProblem(w, http.StatusNotFound, "oidc_provider_not_found", "the OpenID Connect provider doesn't exist")
	case step == "start" && f.sso.down:
		writeProblem(w, http.StatusServiceUnavailable, "oidc_provider_unavailable", "the provider doesn't answer the master, or not as it should: try again later")
	case step == "start":
		f.nextID++
		token := fmt.Sprintf("mla_attempt%d", f.nextID)
		f.sso.attempts[token] = p.ID
		to := f.sso.authorizationURL
		if to == "" {
			to = "https://id.example.com/authorize?client_id=mylab&state=" + fakeSSOState
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"authorization_url": to, "attempt_token": token, "expires_at": time.Now().Add(10 * time.Minute),
		})
	case method == http.MethodPost && step == "callback":
		var in map[string]string
		_ = json.Unmarshal(body, &in)
		started := f.sso.attempts[in["attempt_token"]]
		delete(f.sso.attempts, in["attempt_token"])
		switch {
		case started != p.ID || in["state"] != fakeSSOState:
			writeProblem(w, http.StatusUnauthorized, "invalid_or_expired_oidc_attempt", "start again")
		case in["code"] == fakeSSOUnknownCode:
			writeProblem(w, http.StatusForbidden, "sso_user_not_found", "no active myLab user has your email address: ask your myLab admin for an invite")
		case in["code"] != fakeSSOCode:
			writeProblem(w, http.StatusUnauthorized, "oidc_sign_in_failed", "the provider's answer doesn't prove who you are")
		default:
			f.writeSession(w, f.sso.signsIn)
		}
	default:
		writeProblem(w, http.StatusNotFound, "not_found", "no such operation")
	}
}

func (f *fakeAPI) serveSSOProviders(w http.ResponseWriter, r *http.Request, method, id, session string, body []byte) {
	need := "settings.manage"
	if method == http.MethodGet {
		need = "settings.read"
	}
	if !slices.Contains(f.platformPermissionsLocked(session), need) {
		writePermissionDenied(w, need)
		return
	}
	if id == "" && method == http.MethodGet {
		writePage(w, r, ssoProvidersJSON(f.sso.providers))
		return
	}
	var p *apiSSOProvider
	if id != "" {
		if p = f.ssoProviderLocked(id); p == nil {
			writeProblem(w, http.StatusNotFound, "oidc_provider_not_found", "the OpenID Connect provider doesn't exist")
			return
		}
	}
	switch method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, p)
	case http.MethodDelete:
		f.sso.providers = slices.DeleteFunc(f.sso.providers, func(x *apiSSOProvider) bool { return x == p })
		w.WriteHeader(http.StatusNoContent)
	default:
		var in ssoProviderRequest
		_ = json.Unmarshal(body, &in)
		switch {
		case in.Issuer == "https://down.example.com":
			writeProblem(w, http.StatusUnprocessableEntity, "oidc_discovery_failed", "the master can't use the issuer: it didn't answer",
				fieldProblem{Location: "body.issuer", Message: "it didn't answer"})
			return
		case !strings.HasPrefix(in.Issuer, "https://"):
			problems := []fieldProblem{{Location: "body.issuer", Message: "must be an https URL: the master trusts what the issuer answers"}}
			for i, d := range in.EnforcedDomains {
				if !strings.Contains(d, ".") {
					problems = append(problems, fieldProblem{Location: fmt.Sprintf("body.enforced_domains[%d]", i), Message: "isn't an email domain, such as example.com"})
				}
			}
			writeProblem(w, http.StatusUnprocessableEntity, "validation_failed", "the OpenID Connect provider is invalid", problems...)
			return
		case slices.ContainsFunc(f.sso.providers, func(x *apiSSOProvider) bool { return x != p && x.Name == in.Name }):
			writeProblem(w, http.StatusConflict, "oidc_provider_name_taken", "another provider has the name")
			return
		}
		status := http.StatusOK
		if p == nil {
			p, status = f.addSSOProviderLocked(in.Name), http.StatusCreated
		}
		p.Name, p.Issuer, p.ClientID, p.Scopes, p.EnforcedDomains, p.Enabled = in.Name, in.Issuer, in.ClientID, in.Scopes, in.EnforcedDomains, in.Enabled
		if in.ClientSecret != "" {
			f.sso.secrets[p.ID] = in.ClientSecret
		}
		writeJSON(w, status, p)
	}
}

func ssoProvidersJSON(list []*apiSSOProvider) []map[string]any {
	items := make([]map[string]any, len(list))
	for i, p := range list {
		b, _ := json.Marshal(p)
		_ = json.Unmarshal(b, &items[i])
	}
	return items
}

func (f *fakeAPI) serveSSOLinks(w http.ResponseWriter, r *http.Request, method, session, email, linkID string) {
	need := "users.read"
	if method == http.MethodDelete {
		need = "users.manage"
	}
	switch {
	case session == "":
		writeUnauthenticated(w)
	case !slices.Contains(f.platformPermissionsLocked(session), need):
		writePermissionDenied(w, need)
	case method == http.MethodGet:
		items := []map[string]any{}
		for _, l := range f.sso.links {
			if l.email == email {
				items = append(items, map[string]any{
					"id": l.id, "provider": map[string]any{"id": l.providerID, "name": f.ssoProviderLocked(l.providerID).Name},
					"subject": "subject-" + l.id, "email": l.email, "created_at": fakeCreated, "last_sign_in_at": fakeCreated,
				})
			}
		}
		writePage(w, r, items)
	default:
		i := slices.IndexFunc(f.sso.links, func(l *fakeSSOLink) bool { return l.email == email && l.id == linkID })
		if i < 0 {
			writeProblem(w, http.StatusNotFound, "oidc_link_not_found", "the link doesn't exist")
			return
		}
		f.sso.links = slices.Delete(f.sso.links, i, i+1)
		w.WriteHeader(http.StatusNoContent)
	}
}
