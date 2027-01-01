package web

import (
	"net/http"
	"net/url"
	"strings"
)

// createAdminRequest is the body of POST /setup/admin.
type createAdminRequest struct {
	SetupToken  string `json:"setup_token"`
	Email       string `json:"email"`
	DisplayName string `json:"display_name"`
	Password    string `json:"password"`
}

// passwordSignInRequest is the body of POST /auth/password.
type passwordSignInRequest struct {
	Email    string `json:"email"`
	Password string `json:"password"`
}

// apiSetup is what anyone may know of how the master is set up.
type apiSetup struct {
	Open            bool `json:"open"`
	EmailConfigured bool `json:"email_configured"`
}

// setup returns how the master is set up.
func (c *apiClient) setup() (apiSetup, error) {
	var st apiSetup
	err := c.call(http.MethodGet, "/setup", nil, &st)
	return st, err
}

// setupOpen returns whether setup is open: whether there's no admin yet.
func (c *apiClient) setupOpen() (bool, error) {
	st, err := c.setup()
	return st.Open, err
}

// emailOff reports whether the master has no email set up, so that a page
// says so in place of what needs an email, which the API would refuse. Should
// the API not say, the page offers it: the API's refusal says the same.
func (s *server) emailOff(r *http.Request) bool {
	st, err := s.api(r, "").setup()
	if err != nil {
		s.log.Warn("can't tell whether email is set up", "error", err.Error())
		return false
	}
	return !st.EmailConfigured
}

// createAdmin creates the first admin. It doesn't sign them in.
func (c *apiClient) createAdmin(in createAdminRequest) error {
	return c.call(http.MethodPost, "/setup/admin", in, nil)
}

// signInWithPassword signs in with an email address and a password.
func (c *apiClient) signInWithPassword(email, password string) (signInResponse, error) {
	var res signInResponse
	err := c.call(http.MethodPost, "/auth/password", passwordSignInRequest{Email: email, Password: password}, &res)
	return res, err
}

// requestSignInLink asks the API to email a sign-in link to the user with
// email, if there's one.
func (c *apiClient) requestSignInLink(email string) error {
	return c.call(http.MethodPost, "/auth/sign-in-links", map[string]string{"email": email}, nil)
}

// redeemSignInLink signs in with the token of a sign-in link.
func (c *apiClient) redeemSignInLink(token string) (signInResponse, error) {
	var res signInResponse
	err := c.call(http.MethodPost, "/auth/sign-in-links/redeem", map[string]string{"token": token}, &res)
	return res, err
}

// maxPostBytes caps the body of a page's form post. The longest is Create
// variable's, about 501 KiB at most: a name of 128 characters; a
// description of 10,000 characters, which a browser may post as 120,000
// bytes, up to 4 bytes a character, each escaped as 3; and a value of 64
// KiB, which it may post as 384 KiB, should it be all line breaks, since
// it posts each as CRLF, escaped as 6 bytes.
const maxPostBytes = 512 << 10

// readForm reads the form of r, a post, whose body it caps at
// maxPostBytes. A form that can't be read gets a 400, and ok is false.
func readForm(w http.ResponseWriter, r *http.Request) (form url.Values, ok bool) {
	return readFormMax(w, r, maxPostBytes)
}

// readFormMax reads the form of r, as readForm does, with its body capped
// at limit bytes, for the forms that take more than maxPostBytes, such as
// a playbook's.
func readFormMax(w http.ResponseWriter, r *http.Request, limit int64) (form url.Values, ok bool) {
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Bad request: the form can't be read.", http.StatusBadRequest)
		return nil, false
	}
	return r.PostForm, true
}

// setFieldErrors sets the error of each of fields that errs has, by its
// name, which is the name of its value in the API's body too.
func setFieldErrors(errs map[string]string, fields ...*formField) (n int) {
	for _, f := range fields {
		if msg, ok := errs[f.name]; ok {
			f.err = fieldError(f.label, msg)
			n++
		}
	}
	return n
}

// fixBelow is the message of the notice above a form whose post failed
// with n errors of its fields.
func fixBelow(n int) string {
	if n == 1 {
		return "Fix the error below and try again."
	}
	return "Fix the errors below and try again."
}

// setupView is the setup page: its form, with the values that were posted,
// and what failed.
type setupView struct {
	failed                              *alert
	token, email, displayName, password formField
}

func newSetupView() setupView {
	return setupView{
		token: formField{
			id: "setup-token", name: "setup_token", label: "Setup token", kind: "password", autocomplete: "off",
			hint: "The master logs it when it starts, unless MYLAB_SETUP_TOKEN sets it.", required: true,
		},
		email: formField{id: "email", name: "email", label: "Email", kind: "email", autocomplete: "username", required: true},
		displayName: formField{
			id: "display-name", name: "display_name", label: "Display name", kind: "text", autocomplete: "name",
			hint: "The name that people see, up to 100 characters.", required: true,
		},
		password: formField{
			id: "password", name: "password", label: "Password", kind: "password", autocomplete: "new-password",
			hint: "12 to 128 characters.", required: true,
		},
	}
}

// setupPage serves GET /setup: the form that creates the first admin. Once
// there's an admin, setup is closed, and the browser goes to sign in.
func (s *server) setupPage(w http.ResponseWriter, r *http.Request) {
	open, err := s.api(r, "").setupOpen()
	switch {
	case err != nil:
		s.failPage(w, r, nil, err)
	case !open:
		http.Redirect(w, r, "/sign-in", http.StatusSeeOther)
	default:
		s.render(w, r, http.StatusOK, setupPage(s.newPage(r, nil, "Set up myLab"), newSetupView()))
	}
}

// setup serves POST /setup: it creates the first admin, signs them in, and
// sends them home. A form that fails comes back with its errors, and with
// its values but the secrets: the setup token and the password.
func (s *server) setup(w http.ResponseWriter, r *http.Request) {
	form, ok := readForm(w, r)
	if !ok {
		return
	}
	in := createAdminRequest{
		// Pasting may bring spaces along, which no token has.
		SetupToken:  strings.TrimSpace(form.Get("setup_token")),
		Email:       form.Get("email"),
		DisplayName: form.Get("display_name"),
		Password:    form.Get("password"),
	}
	api := s.api(r, "")
	if err := api.createAdmin(in); err != nil {
		if hasCode(err, "setup_closed") {
			s.setFlash(w, alert{kind: noticeInfo, title: "Setup is done.", message: "There's an admin already: sign in."})
			http.Redirect(w, r, "/sign-in", http.StatusSeeOther)
			return
		}
		v := newSetupView()
		v.email.value, v.displayName.value = in.Email, in.DisplayName
		status := http.StatusUnprocessableEntity
		fields, others, isValidation := validationErrors(err)
		switch {
		case hasCode(err, "invalid_setup_token"):
			v.token.err = "The setup token is wrong. Copy it again from the master's log, or from MYLAB_SETUP_TOKEN."
			v.failed = &alert{kind: noticeError, title: "Admin not created.", message: fixBelow(1)}
		case isValidation && len(others) == 0:
			n := setFieldErrors(fields, &v.token, &v.email, &v.displayName, &v.password)
			v.failed = &alert{kind: noticeError, title: "Admin not created.", message: fixBelow(n)}
		default:
			a, st := s.failure(r, err)
			v.failed, status = &a, st
			passRetryAfter(w, err)
		}
		s.render(w, r, status, setupPage(s.newPage(r, nil, "Set up myLab"), v))
		return
	}
	res, err := api.signInWithPassword(in.Email, in.Password)
	if err != nil {
		s.log.Warn("setup created the admin, but can't sign them in", "error", err.Error())
		s.setFlash(w, alert{kind: noticeSuccess, title: "Admin created.", message: "Sign in with its email address and password."})
		http.Redirect(w, r, "/sign-in", http.StatusSeeOther)
		return
	}
	s.startSession(w, r, res)
	s.setFlash(w, alert{kind: noticeSuccess, title: "Setup is done.", message: "You're signed in as the admin."})
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

// signInView is the sign-in page: its two forms, with the values that were
// posted, and what failed.
type signInView struct {
	// next is where a sign-in sends the browser: a path on this site.
	next string
	// failed is what went wrong with a sign-in with a password, and
	// linkFailed with a sign-in link, or nil.
	failed, linkFailed *alert
	// email and password are the fields of a sign-in with a password, and
	// linkEmail the field of a request for a link.
	email, password, linkEmail formField
	// noEmail says that the master can't email a link.
	noEmail bool
	// providers are the providers of single sign-on, and ssoFailed is what
	// went wrong with one, or nil (UI-53).
	providers []signInProvider
	ssoFailed *alert
}

func newSignInView(next string) signInView {
	return signInView{
		next:      next,
		email:     formField{id: "email", name: "email", label: "Email", kind: "email", autocomplete: "username", required: true},
		password:  formField{id: "password", name: "password", label: "Password", kind: "password", autocomplete: "current-password", required: true},
		linkEmail: formField{id: "link-email", name: "email", label: "Email", kind: "email", autocomplete: "email", required: true},
	}
}

// signInPage serves GET /sign-in. While setup is open, there's no one to
// sign in, so the browser goes to set up.
func (s *server) signInPage(w http.ResponseWriter, r *http.Request) {
	v := newSignInView(localPath(r.URL.Query().Get("next")))
	status := http.StatusOK
	open, err := s.api(r, "").setupOpen()
	switch {
	case err != nil:
		var a alert
		a, status = s.failure(r, err)
		v.failed = &a
	case open:
		http.Redirect(w, r, "/setup", http.StatusSeeOther)
		return
	}
	s.renderSignIn(w, r, status, v)
}

// renderSignIn renders the sign-in page v with status. A post that failed
// renders it too, at the post's path, which has no page: the theme switch
// sends the browser back to GET /sign-in, with v's next, instead. It offers
// the providers of single sign-on, unless the API can't list them.
func (s *server) renderSignIn(w http.ResponseWriter, r *http.Request, status int, v signInView) {
	var err error
	if v.providers, err = s.api(r, "").signInProviders(); err != nil {
		// The other ways to sign in still work.
		s.log.Warn("can't list the single sign-on providers", "error", err.Error())
	}
	v.noEmail = s.emailOff(r)
	p := s.newPage(r, nil, "Sign in")
	p.path = signInPath(v.next)
	s.render(w, r, status, signInPage(p, v))
}

// signInPath returns the path of the sign-in page that sends the browser to
// next once it's signed in.
func signInPath(next string) string {
	if next == "/" {
		return "/sign-in"
	}
	return "/sign-in?next=" + url.QueryEscape(next)
}

// signIn serves POST /sign-in: it signs in with the email address and the
// password, and sends the browser to next, or to the device login that it
// remembers (afterSignIn). Every reason that a sign-in fails gets the same message, as the API gives the same answer, so that
// the page doesn't tell who has an account.
func (s *server) signIn(w http.ResponseWriter, r *http.Request) {
	form, ok := readForm(w, r)
	if !ok {
		return
	}
	v := newSignInView(localPath(form.Get("next")))
	res, err := s.api(r, "").signInWithPassword(form.Get("email"), form.Get("password"))
	if err != nil {
		v.email.value = form.Get("email")
		status := http.StatusUnprocessableEntity
		if hasCode(err, "invalid_credentials") {
			v.failed = &alert{
				kind:    noticeError,
				title:   "Not signed in.",
				message: "Check the email address and the password, and try again. After 5 wrong passwords, an account is locked for 15 minutes.",
			}
		} else {
			a, st := s.failure(r, err)
			v.failed, status = &a, st
			passRetryAfter(w, err)
		}
		s.renderSignIn(w, r, status, v)
		return
	}
	if res.MFARequired {
		s.renderMFAStep(w, r, http.StatusOK, newMFAStepView(v.next, res.ChallengeToken))
		return
	}
	s.startSession(w, r, res)
	http.Redirect(w, r, s.afterSignIn(w, r, v.next), http.StatusSeeOther) //nolint:gosec // G710: localPath allows only paths on this site.
}

// requestLink serves POST /sign-in/link: it asks the API to email a
// sign-in link to the address, and sends the browser back to sign in. The
// API answers the same whether or not the address is a user's, and so does
// the page.
func (s *server) requestLink(w http.ResponseWriter, r *http.Request) {
	form, ok := readForm(w, r)
	if !ok {
		return
	}
	email := strings.TrimSpace(form.Get("email"))
	if err := s.api(r, "").requestSignInLink(email); err != nil {
		v := newSignInView("/")
		v.linkEmail.value = email
		status := http.StatusUnprocessableEntity
		if fields, others, ok := validationErrors(err); ok && len(others) == 0 && setFieldErrors(fields, &v.linkEmail) > 0 {
			v.linkFailed = &alert{kind: noticeError, title: "Link not sent.", message: fixBelow(1)}
		} else {
			a, st := s.failure(r, err)
			v.linkFailed, status = &a, st
			passRetryAfter(w, err)
		}
		s.renderSignIn(w, r, status, v)
		return
	}
	sent := alert{
		kind:    noticeInfo,
		title:   "Check your email.",
		message: "If " + email + " is an active user's address, a sign-in link is on its way to it. The link works once, for 15 minutes.",
	}
	if s.deviceRequest(r) != "" {
		// Another browser doesn't know the login.
		sent.message += " Open it in this browser, and you'll come back to the device login. In another one, open the URL from your terminal again."
	}
	s.setFlash(w, sent)
	http.Redirect(w, r, "/sign-in", http.StatusSeeOther)
}

// redeemLink serves POST /sign-in/redeem, which the sign-in page's script
// posts with the token of the sign-in link that opened it (fragment-token.js).
// It signs in, and sends the browser to next, or to the device login that it
// remembers (afterSignIn), since the link's page has no next.
func (s *server) redeemLink(w http.ResponseWriter, r *http.Request) {
	form, ok := readForm(w, r)
	if !ok {
		return
	}
	next := localPath(form.Get("next"))
	res, err := s.api(r, "").redeemSignInLink(form.Get("token"))
	if err != nil {
		v := newSignInView(next)
		status := http.StatusUnprocessableEntity
		if hasCode(err, "invalid_or_expired_link") {
			v.linkFailed = &alert{
				kind:    noticeError,
				title:   "This sign-in link doesn't work.",
				message: "It's been used, or it has expired, or a newer link replaced it. Get a new one below.",
			}
		} else {
			a, st := s.failure(r, err)
			v.linkFailed, status = &a, st
			passRetryAfter(w, err)
		}
		s.renderSignIn(w, r, status, v)
		return
	}
	if res.MFARequired {
		s.renderMFAStep(w, r, http.StatusOK, newMFAStepView(next, res.ChallengeToken))
		return
	}
	s.startSession(w, r, res)
	http.Redirect(w, r, s.afterSignIn(w, r, next), http.StatusSeeOther) //nolint:gosec // G710: localPath allows only paths on this site.
}
