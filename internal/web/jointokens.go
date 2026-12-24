package web

import (
	"cmp"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// joinTokensNotAllowed is the 403 page's message for the join tokens'
// pages, which join_tokens.manage gives.
const joinTokensNotAllowed = "Managing join tokens requires the permission join_tokens.manage."

const (
	// newTokenCookie carries a join token that was just created, from its
	// form's post to the list, which shows it once and deletes the cookie.
	// It's encrypted (newTokenSealer), so the token is never in the
	// browser in the clear but on that one page.
	newTokenCookie = "new_token"
	// newTokenMaxAge is how long a new token waits for its page, in
	// seconds: the browser follows the redirect at once.
	newTokenMaxAge = 60
	// joinTokensPageSize is how many tokens the list shows at a time, and
	// maxTokenPages how many pages revoke's form looks through for one.
	joinTokensPageSize = 50
	maxTokenPages      = 20
)

// The statuses of a join token.
const (
	tokenActive    = "active"
	tokenExpired   = "expired"
	tokenExhausted = "exhausted"
	tokenRevoked   = "revoked"
)

// apiJoinToken is a project's join token, as the API shows it, without
// the token itself, which it shows only once it's created.
type apiJoinToken struct {
	ID          string    `json:"id"`
	Description string    `json:"description"`
	Status      string    `json:"status"`
	ExpiresAt   time.Time `json:"expires_at"`
	// MaxUses is how many workers it may register, or nil for as many as
	// it's used for until it expires.
	MaxUses    *int64     `json:"max_uses"`
	Uses       int64      `json:"uses"`
	LastUsedAt *time.Time `json:"last_used_at"`
	// PlaybookRunID is the run that minted it, as worker-install does, or
	// nil.
	PlaybookRunID *string    `json:"playbook_run_id"`
	CreatedAt     time.Time  `json:"created_at"`
	RevokedAt     *time.Time `json:"revoked_at"`
}

// apiCreatedJoinToken is a join token that was just created, with the
// token, which the API shows this once.
type apiCreatedJoinToken struct {
	apiJoinToken
	Token string `json:"token"`
}

// createJoinTokenRequest is the body of POST /projects/{id}/join-tokens.
type createJoinTokenRequest struct {
	Description      string `json:"description,omitempty"`
	ExpiresInSeconds int64  `json:"expires_in_seconds,omitempty"`
	MaxUses          int64  `json:"max_uses,omitempty"`
}

// statusOf returns how the token's status shows.
func (t apiJoinToken) statusOf() (status, string) {
	switch t.Status {
	case tokenActive:
		return statusSuccess, "Active"
	case tokenExpired:
		return statusInactive, "Expired"
	case tokenExhausted:
		return statusInactive, "Used up"
	case tokenRevoked:
		return statusInactive, "Revoked"
	}
	return statusInactive, t.Status
}

// usesLabel returns how many workers the token registered, of how many it
// may: "2 of 3", or "2".
func (t apiJoinToken) usesLabel() string {
	if t.MaxUses == nil {
		return strconv.FormatInt(t.Uses, 10)
	}
	return strconv.FormatInt(t.Uses, 10) + " of " + strconv.FormatInt(*t.MaxUses, 10)
}

// label returns the token's description, or what stands for none.
func (t apiJoinToken) label() string {
	if t.Description != "" {
		return t.Description
	}
	return "Without a description"
}

// joinTokensAPIPath returns the path, in the API, of the project's join
// tokens, and joinTokenAPIPath that of its token with id.
func joinTokensAPIPath(projectID string) string {
	return "/projects/" + url.PathEscape(projectID) + "/join-tokens"
}

func joinTokenAPIPath(projectID, id string) string {
	return joinTokensAPIPath(projectID) + "/" + url.PathEscape(id)
}

// joinTokens returns a page of the project's join tokens, from cursor, with
// the revoked ones if revoked.
func (c *apiClient) joinTokens(projectID string, revoked bool, cursor string, limit int) (apiPage[apiJoinToken], error) {
	q := url.Values{"limit": {strconv.Itoa(limit)}}
	if revoked {
		q.Set("include_revoked", "true")
	}
	if cursor != "" {
		q.Set("cursor", cursor)
	}
	var page apiPage[apiJoinToken]
	err := c.call(http.MethodGet, joinTokensAPIPath(projectID)+"?"+q.Encode(), nil, &page)
	return page, err
}

// createJoinToken creates a join token in the project.
func (c *apiClient) createJoinToken(projectID string, in createJoinTokenRequest) (apiCreatedJoinToken, error) {
	var t apiCreatedJoinToken
	err := c.call(http.MethodPost, joinTokensAPIPath(projectID), in, &t)
	return t, err
}

// revokeJoinToken revokes the project's join token with id.
func (c *apiClient) revokeJoinToken(projectID, id string) error {
	return c.call(http.MethodDelete, joinTokenAPIPath(projectID, id), nil, nil)
}

// joinTokensPath returns the path of the project's join tokens, and
// revokeTokenPath that of the form that revokes its token with id.
func (p apiProject) joinTokensPath() string { return projectPath(p.ID) + "/join-tokens" }
func (p apiProject) revokeTokenPath(id string) string {
	return p.joinTokensPath() + "/" + url.PathEscape(id) + "/revoke"
}

// newToken is a join token that was just created, in its cookie: its
// project, its ID and the token.
type newToken struct {
	ProjectID string `json:"p"`
	ID        string `json:"i"`
	Token     string `json:"t"`
}

// sealToken encrypts t for its cookie (seal).
func (s *server) sealToken(t newToken) (string, error) { return s.seal(newTokenCookie, t) }

// openToken returns the token of value, a sealed cookie, or false if this
// process didn't seal it.
func (s *server) openToken(value string) (newToken, bool) {
	var t newToken
	ok := s.open(newTokenCookie, value, &t)
	return t, ok
}

// seal encrypts v, as JSON, for the cookie with name, which carries a
// secret that the API shows once to the page that shows it: with
// AES-256-GCM under the key of this process, which only it knows, so the
// cookie neither shows the secret nor can be made by anyone else. Its name
// is the additional data, so that no such cookie passes for another.
func (s *server) seal(name string, v any) (string, error) {
	aead, err := s.tokenAEAD()
	if err != nil {
		return "", err
	}
	plain, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, aead.NonceSize())
	_, _ = rand.Read(nonce) // never fails (crypto/rand)
	return base64.RawURLEncoding.EncodeToString(aead.Seal(nonce, nonce, plain, []byte(name))), nil
}

// open decodes value, a cookie with name that seal made, into v, and
// reports whether this process sealed it.
func (s *server) open(name, value string, v any) bool {
	aead, err := s.tokenAEAD()
	if err != nil {
		return false
	}
	sealed, err := base64.RawURLEncoding.DecodeString(value)
	if err != nil || len(sealed) < aead.NonceSize() {
		return false
	}
	plain, err := aead.Open(nil, sealed[:aead.NonceSize()], sealed[aead.NonceSize():], []byte(name))
	if err != nil {
		return false
	}
	return json.Unmarshal(plain, v) == nil
}

func (s *server) tokenAEAD() (cipher.AEAD, error) {
	block, err := aes.NewCipher(s.tokenKey)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

// takeNewToken returns the token that r's cookie carries for proj, if it
// has one, and deletes the cookie, so that the token shows once: a reload
// doesn't show it again.
func (s *server) takeNewToken(w http.ResponseWriter, r *http.Request, proj apiProject) *newToken {
	c, err := r.Cookie(s.cookieName(newTokenCookie))
	if err != nil {
		return nil
	}
	http.SetCookie(w, s.cookie(newTokenCookie, "", -1))
	t, ok := s.openToken(c.Value)
	if !ok || t.ProjectID != proj.ID {
		return nil
	}
	return &t
}

// joinTokenForm is the form that creates a join token.
type joinTokenForm struct {
	description, maxUses formField
	expires              selectField
	notice               *alert
}

// expiryChoices are how long a new token may work, in seconds, with a day
// the default.
var expiryChoices = []selectOption{
	{value: "3600", label: "1 hour"},
	{value: "86400", label: "1 day"},
	{value: "604800", label: "7 days"},
	{value: "2592000", label: "30 days"},
}

// newJoinTokenForm returns the form, with what was posted, if anything.
func newJoinTokenForm(form url.Values) joinTokenForm {
	return joinTokenForm{
		description: formField{
			id: "description", name: "description", label: "Description", kind: "text", value: form.Get("description"),
			hint: "What it's for, such as the servers that it registers. Optional. Up to 10,000 characters.",
		},
		maxUses: formField{
			id: "max_uses", name: "max_uses", label: "Uses", kind: "text", value: form.Get("max_uses"), inputMode: "numeric",
			hint: "How many workers it may register. Optional: without it, it registers as many as it's used for until it expires.",
		},
		expires: selectField{
			id: "expires_in_seconds", name: "expires_in_seconds", label: "Expires in", options: expiryChoices,
			value: cmp.Or(form.Get("expires_in_seconds"), "86400"),
		},
	}
}

// request returns the API's body of the form's post, or false, with the
// fields' errors set, when what was posted can't be sent: uses that aren't
// a whole number of at least 1, or an expiry that isn't one of the form's.
func (f *joinTokenForm) request() (createJoinTokenRequest, bool) {
	in := createJoinTokenRequest{Description: strings.ReplaceAll(f.description.value, "\r\n", "\n")}
	ok := true
	if text := strings.TrimSpace(f.maxUses.value); text != "" {
		n, err := strconv.ParseInt(text, 10, 64)
		if err != nil || n < 1 {
			f.maxUses.err = "Uses must be a whole number of at least 1, or empty."
			ok = false
		}
		in.MaxUses = n
	}
	i := -1
	for j, o := range f.expires.options {
		if o.value == f.expires.value {
			i = j
		}
	}
	if i < 0 {
		f.expires.err = "Choose how long the token works."
		return in, false
	}
	in.ExpiresInSeconds, _ = strconv.ParseInt(f.expires.value, 10, 64)
	return in, ok
}

// fieldErrors counts the form's errors.
func (f *joinTokenForm) fieldErrors() int {
	n := 0
	for _, e := range []string{f.description.err, f.maxUses.err, f.expires.err} {
		if e != "" {
			n++
		}
	}
	return n
}

// joinTokenListView is the list of a project's join tokens, with the form
// that creates one, and the token that was just created, if the page
// shows it.
type joinTokenListView struct {
	project apiProject
	tokens  []apiJoinToken
	// revoked lists the revoked tokens too, cursor is the page's, and next
	// the API's next_cursor, or "" on the last page.
	revoked      bool
	cursor, next string
	form         joinTokenForm
	created      *newToken
	// runsVisible links a token that a run minted to the run, for those
	// who may read runs.
	runsVisible bool
}

// path returns the path of the list, with the revoked tokens if revoked,
// from cursor.
func (v joinTokenListView) path(revoked bool, cursor string) string {
	q := url.Values{}
	if revoked {
		q.Set("include_revoked", "true")
	}
	if cursor != "" {
		q.Set("cursor", cursor)
	}
	if len(q) == 0 {
		return v.project.joinTokensPath()
	}
	return v.project.joinTokensPath() + "?" + q.Encode()
}

// filterLinks are the list's switch: the tokens that aren't revoked, or
// all of them.
func (v joinTokenListView) filterLinks() []switchLink {
	return []switchLink{
		{label: "Not revoked", href: v.path(false, ""), current: !v.revoked},
		{label: "All", href: v.path(true, ""), current: v.revoked},
	}
}

// joinTokenList serves GET /projects/{id}/join-tokens: a page of the
// project's join tokens, with the revoked ones for ?include_revoked=true,
// and the form that creates one. Right after it's created, the page shows
// the new token, once.
func (s *server) joinTokenList(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if !v.perms.canInProject("join_tokens.manage") {
		s.notAllowed(w, r, v, joinTokensNotAllowed)
		return
	}
	created := s.takeNewToken(w, r, proj)
	s.renderJoinTokens(w, r, v, proj, newJoinTokenForm(url.Values{}), created, http.StatusOK)
}

// renderJoinTokens renders the list of proj's join tokens, a page of
// those that r's query asks for, with f, answering status.
func (s *server) renderJoinTokens(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject, f joinTokenForm, created *newToken, status int) {
	q := r.URL.Query()
	lv := joinTokenListView{
		project: proj, revoked: q.Get("include_revoked") == "true", cursor: q.Get("cursor"), form: f, created: created,
		runsVisible: v.perms.canInProject("playbook_runs.read"),
	}
	page, err := v.api.joinTokens(proj.ID, lv.revoked, lv.cursor, joinTokensPageSize)
	if err != nil {
		s.failPage(w, r, v, err)
		return
	}
	lv.tokens = page.Items
	if page.NextCursor != nil {
		lv.next = *page.NextCursor
	}
	s.render(w, r, status, joinTokenListPage(s.newPage(r, v, "Join tokens"), lv))
}

// createJoinToken serves POST /projects/{id}/join-tokens: it creates the
// token, and goes to the list, which shows it once, from an encrypted
// cookie, so that the token is never in a URL, and a reload doesn't show
// it again, nor create another.
func (s *server) createJoinToken(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if !v.perms.canInProject("join_tokens.manage") {
		s.notAllowed(w, r, v, joinTokensNotAllowed)
		return
	}
	form, ok := readForm(w, r)
	if !ok {
		return
	}
	f := newJoinTokenForm(form)
	in, valid := f.request()
	status := http.StatusUnprocessableEntity
	if valid {
		t, err := v.api.createJoinToken(proj.ID, in)
		if err == nil {
			value, err := s.sealToken(newToken{ProjectID: proj.ID, ID: t.ID, Token: t.Token})
			if err != nil {
				s.log.Error("can't seal a join token", "error", err.Error())
				http.Error(w, "Internal server error", http.StatusInternalServerError)
				return
			}
			http.SetCookie(w, s.cookie(newTokenCookie, value, newTokenMaxAge))
			http.Redirect(w, r, proj.joinTokensPath(), http.StatusSeeOther) //nolint:gosec // G710: projectPath escapes the ID, so the path stays below /projects/ on this site.
			return
		}
		if isUnauthenticated(err) || refused(err) {
			s.failPage(w, r, v, err)
			return
		}
		f.notice, status = s.formFailed(w, r, err, "Join token not created.", &f.description, &f.maxUses)
	} else {
		f.notice = &alert{kind: noticeError, title: "Join token not created.", message: fixBelow(f.fieldErrors())}
	}
	r.URL.RawQuery = ""
	s.renderJoinTokens(w, r, v, proj, f, nil, status)
}

// findJoinToken returns proj's join token with id, which it looks for in
// the list, revoked ones too, since the API has no call for one: a 404
// page answers one that isn't there.
func (s *server) findJoinToken(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject, id string) (apiJoinToken, bool) {
	cursor := ""
	for range maxTokenPages {
		page, err := v.api.joinTokens(proj.ID, true, cursor, 200)
		if err != nil {
			s.failPage(w, r, v, err)
			return apiJoinToken{}, false
		}
		for _, t := range page.Items {
			if t.ID == id {
				return t, true
			}
		}
		if page.NextCursor == nil {
			break
		}
		cursor = *page.NextCursor
	}
	s.notFound(w, r, v)
	return apiJoinToken{}, false
}

// revokeJoinTokenForm serves GET /projects/{id}/join-tokens/{join_token_id}/revoke:
// the page that asks to confirm, which shows the token.
func (s *server) revokeJoinTokenForm(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if !v.perms.canInProject("join_tokens.manage") {
		s.notAllowed(w, r, v, joinTokensNotAllowed)
		return
	}
	t, ok := s.findJoinToken(w, r, v, proj, r.PathValue("join_token_id"))
	if !ok {
		return
	}
	s.render(w, r, http.StatusOK, revokeJoinTokenPage(s.newPage(r, v, "Revoke join token"), proj, t))
}

// revokeJoinToken serves POST /projects/{id}/join-tokens/{join_token_id}/revoke:
// it revokes the token, which registers no more workers, and goes back to
// the list.
func (s *server) revokeJoinToken(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if !v.perms.canInProject("join_tokens.manage") {
		s.notAllowed(w, r, v, joinTokensNotAllowed)
		return
	}
	if err := v.api.revokeJoinToken(proj.ID, r.PathValue("join_token_id")); err != nil {
		s.failPage(w, r, v, err)
		return
	}
	s.setFlash(w, alert{kind: noticeSuccess, title: "Join token revoked.", message: "It registers no more workers. Those that it registered stay."})
	http.Redirect(w, r, proj.joinTokensPath(), http.StatusSeeOther) //nolint:gosec // G710: projectPath escapes the ID, so the path stays below /projects/ on this site.
}
