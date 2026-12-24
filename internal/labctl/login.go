package labctl

import (
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/analitika-tech/myLab/internal/labctl/api"
	"github.com/analitika-tech/myLab/internal/labctl/client"
	"github.com/analitika-tech/myLab/internal/labctl/config"
	"github.com/analitika-tech/myLab/internal/platform/buildinfo"
)

// endsSoon is how long before the end of a session, however active it is,
// auth status warns of it.
const endsSoon = 3 * 24 * time.Hour

// deviceLogin is the answer that starts a device login.
type deviceLogin struct {
	DeviceCode              config.Token `json:"device_code"`
	UserCode                string       `json:"user_code"`
	VerificationURL         string       `json:"verification_url"`
	VerificationURLComplete string       `json:"verification_url_complete"`
	ExpiresAt               time.Time    `json:"expires_at"`
	IntervalSeconds         int          `json:"interval_seconds"`
}

// signedIn is the answer of a redeemed device login.
type signedIn struct {
	Token config.Token `json:"token"`
	User  struct {
		Email string `json:"email"`
	} `json:"user"`
}

// ownSession is one of the user's sessions.
type ownSession struct {
	ID            string    `json:"id"`
	Current       bool      `json:"current"`
	ClientName    string    `json:"client_name"`
	ExpiresAt     time.Time `json:"expires_at"`
	IdleExpiresAt time.Time `json:"idle_expires_at"`
}

func loginCommand() *command {
	var noBrowser, allowInsecure bool
	var tokenFile string
	return &command{
		name: "login", args: "[url]", nargs: -1, summary: "Log in to a master, through its web UI",
		doc: `It shows a code, and opens the web UI, where you sign in and approve the
login. Then it keeps the session in a context, which the next commands use.

With --token-file, it keeps a personal access token in the context instead,
where nobody can approve a login, as in CI: from the file, or from stdin for
-. A CI job may also set MYLAB_TOKEN and MYLAB_URL, with no login at all.

Without a URL, it logs in to MYLAB_URL, or else to the context's master
again. --context names the context, which is otherwise called after the
master's host.`,
		flags: func(fs *flag.FlagSet) {
			fs.BoolVar(&noBrowser, "no-browser", false, "only print the URL and the code, for a browser on another machine")
			fs.BoolVar(&allowInsecure, "allow-insecure", false, "allow an http:// URL that isn't this machine's, which sends your session in the clear")
			fs.StringVar(&tokenFile, "token-file", "", "log in with the personal access token in this `file`, or stdin for -, "+
				"with a prompt without echo on a terminal, rather than through the web UI")
		},
		ops: []string{"start-device-login", "redeem-device-login"},
		run: func(ctx context.Context, a *app, in call) error {
			if len(in.args) > 1 {
				return usagef("unexpected argument %q", in.args[1])
			}
			if tokenFile != "" && noBrowser {
				return usagef("give --token-file or --no-browser, not both")
			}
			return a.login(ctx, in.args, noBrowser, allowInsecure, tokenFile)
		},
	}
}

// login logs in to a master, and stores the session in a context, once it
// works: a device login's, or the personal access token in tokenFile when
// it isn't "". Then it signs out the session that the context had.
func (a *app) login(ctx context.Context, args []string, noBrowser, allowInsecure bool, tokenFile string) error {
	f, err := a.load()
	if err != nil {
		return err
	}
	target := a.Getenv("MYLAB_URL")
	if len(args) == 1 {
		target = args[0]
	}
	ctxName := a.opts.context
	if target == "" {
		ctxName = cmp.Or(ctxName, f.Current)
		c := f.Contexts[ctxName]
		if c == nil {
			return usagef("give the master's URL, such as https://lab.example.com, or set MYLAB_URL")
		}
		target, allowInsecure = c.URL, allowInsecure || c.AllowInsecure
	}
	u, err := config.ParseURL(target, allowInsecure)
	if err != nil {
		return err
	}
	ctxName = cmp.Or(ctxName, config.NameOf(u))
	if err := config.CheckName(ctxName); err != nil {
		return usagef("%v", err)
	}

	anonymous := client.New(client.Config{URL: u, Debug: a.debugf, Sleep: a.Sleep})
	a.checkVersion(anonymous, u.String())
	var res signedIn
	if tokenFile != "" {
		tok, err := a.readSecret(tokenFile, "token", false)
		if err != nil {
			return err
		}
		if tok = strings.TrimSpace(tok); !isToken(tok) {
			return usagef("--token-file takes a personal access token, which starts with %s", tokenPrefix)
		}
		res.Token = config.Token(tok)
	} else if res, err = a.deviceLogin(ctx, anonymous, noBrowser); err != nil {
		return err
	}
	// The new session must work before the old one goes.
	next := &config.Context{URL: u.String(), AllowInsecure: u.Scheme == "http" && allowInsecure, Token: res.Token, User: res.User.Email}
	c := client.New(client.Config{URL: u, Token: res.Token, Debug: a.debugf, Sleep: a.Sleep})
	signOut := func() error {
		if isToken(res.Token.Reveal()) {
			// A token isn't signed out: its user revokes it.
			return errors.New("a personal access token can't be signed out")
		}
		_, err := c.Call(context.WithoutCancel(ctx), client.Request{Op: api.ByID("sign-out")})
		return err
	}
	me, err := c.Call(ctx, client.Request{Op: api.ByID("get-me")})
	if err != nil {
		_ = signOut() // Nobody would use it.
		if tokenFile != "" {
			// Not wrapped: it isn't the context's session that ended.
			return fmt.Errorf("the token doesn't work, so nothing was stored: %v", err) //nolint:errorlint // see above
		}
		return fmt.Errorf("the new session doesn't work, so nothing was stored: %w", err)
	}
	if next.User == "" {
		var u struct {
			Email string `json:"email"`
		}
		if err := me.Decode(&u); err != nil {
			return err
		}
		next.User = u.Email
	}
	old := f.Contexts[ctxName]
	if old != nil && old.URL == next.URL {
		next.ProjectID, next.ProjectName = old.ProjectID, old.ProjectName
	}
	f.Contexts[ctxName], f.Current = next, ctxName
	if err := f.Save(); err != nil {
		if signOut() == nil {
			return fmt.Errorf("can't store the session, so it was signed out again: %w", err)
		}
		return fmt.Errorf("can't store the session or the token, which stays valid until you revoke it on your account page: %w", err)
	}
	if old != nil && old.Token != "" && old.Token != next.Token {
		a.signOutOld(ctx, old)
	}
	a.contextName = ctxName
	_, err = fmt.Fprintf(a.Stdout, "Logged in to %s as %s.\n", plain(next.URL), plain(next.User))
	return err
}

// signOutOld signs out the session that a login replaced, at the master that
// issued it.
func (a *app) signOutOld(ctx context.Context, old *config.Context) {
	if isToken(old.Token.Reveal()) {
		a.notef("The context's old personal access token stays valid until it expires: revoke it with labctl token revoke, or on your account page at %s.", old.URL)
		return
	}
	c, err := a.clientOf(old)
	if err == nil {
		_, err = c.Call(ctx, client.Request{Op: api.ByID("sign-out")})
	}
	if err != nil && !client.SessionEnded(err) {
		a.notef("The context's old session couldn't be signed out, and stays valid until it ends, or you revoke it on your account page at %s: %v", old.URL, err)
	}
}

// deviceLogin starts a device login, shows its code to the user, and waits
// until they approve it.
func (a *app) deviceLogin(ctx context.Context, c *client.Client, noBrowser bool) (signedIn, error) {
	res, err := c.Call(ctx, client.Request{
		Op: api.ByID("start-device-login"), Body: map[string]string{"client_name": a.clientName()},
		Check: "nothing: a login that nobody approves expires. Run labctl login again",
	})
	if err != nil {
		return signedIn{}, err
	}
	var l deviceLogin
	if err := res.Decode(&l); err != nil {
		return signedIn{}, err
	}
	open := webURL(l.VerificationURLComplete)
	a.notef("Open this URL, and approve the login if it shows this code:")
	a.notef("")
	a.notef("  URL:  %s", l.VerificationURLComplete)
	a.notef("  Code: %s", l.UserCode)
	a.notef("")
	if !noBrowser && open {
		if err := a.OpenBrowser(l.VerificationURLComplete); err != nil {
			a.debugf("can't open a browser: %v", err)
		} else {
			a.notef("It was opened in your browser.")
		}
	}
	a.notef("Waiting for you to approve it…")

	interval := time.Duration(max(l.IntervalSeconds, 1)) * time.Second
	lost := false
	for {
		if err := a.Sleep(ctx, interval); err != nil {
			return signedIn{}, err
		}
		res, err := c.Call(ctx, client.Request{Op: api.ByID("redeem-device-login"), Body: map[string]string{"device_code": l.DeviceCode.Reveal()}})
		p, isProblem := errors.AsType[*client.Problem](err)
		switch {
		case err == nil:
			var s signedIn
			if err := res.Decode(&s); err != nil || s.Token == "" {
				return signedIn{}, errors.New("the master's answer has no session: it isn't a master that this labctl knows")
			}
			return s, nil
		case ctx.Err() != nil:
			return signedIn{}, ctx.Err()
		case client.HasCode(err, "device_login_pending"):
		case client.HasCode(err, "device_login_denied"):
			return signedIn{}, errors.New("the login was denied. Nothing was stored")
		case client.HasCode(err, "invalid_or_expired_device_login"):
			if lost {
				return signedIn{}, errors.New("the login can't be finished: the connection was lost as the master answered, so it may have created a session that labctl never got. Revoke it on your account page, and run labctl login again")
			}
			return signedIn{}, errors.New("the login expired before it was approved, or your sessions were revoked. Nothing was stored: run labctl login again")
		case isProblem && p.Status == http.StatusTooManyRequests:
			if err := a.Sleep(ctx, p.RetryAfter); err != nil {
				return signedIn{}, err
			}
		case isProblem && p.Status < 500:
			return signedIn{}, err
		default:
			// The connection may come back while the codes work.
			if _, ok := errors.AsType[*client.UnknownOutcomeError](err); ok {
				lost = true
			}
			if !a.Now().Before(l.ExpiresAt) {
				return signedIn{}, err
			}
		}
	}
}

// webURL reports whether s is a URL that a browser may be sent to.
func webURL(s string) bool {
	u, err := url.Parse(s)
	return err == nil && (u.Scheme == "https" || u.Scheme == "http") && u.Host != ""
}

// clientName is what labctl calls itself, so that the user finds its session
// on their account page: "labctl on build-01", without what the API refuses.
func (a *app) clientName() string {
	host, err := a.Hostname()
	if err != nil || host == "" {
		return name
	}
	n := []rune(name + " on " + strings.ReplaceAll(plain(host), "�", ""))
	return string(n[:min(len(n), 100)])
}

func logoutCommand() *command {
	return &command{
		name: "logout", nargs: 0, summary: "Sign out, and delete the session's token", ops: []string{"sign-out"},
		run: func(ctx context.Context, a *app, _ call) error {
			n, c, err := a.currentContext()
			if err != nil {
				return err
			}
			if n == envToken {
				return errors.New("the token comes from MYLAB_TOKEN, which labctl doesn't store: unset it, and revoke the token with labctl token revoke if nothing needs it")
			}
			if c.Token == "" {
				_, err := fmt.Fprintf(a.Stdout, "You're logged out of %s already.\n", plain(c.URL))
				return err
			}
			// The token goes whatever the master answers. A personal
			// access token isn't signed out: only a session may sign out,
			// and the token's user revokes it.
			token := isToken(c.Token.Reveal())
			var signOutErr error
			if !token {
				var cl *client.Client
				if cl, signOutErr = a.clientOf(c); signOutErr == nil {
					_, signOutErr = cl.Call(ctx, client.Request{Op: api.ByID("sign-out")})
				}
			}
			f, err := a.load()
			if err != nil {
				return err
			}
			f.Contexts[n].Token = ""
			if err := f.Save(); err != nil {
				return fmt.Errorf("can't delete the token from %s: %w", f.Path(), err)
			}
			if signOutErr != nil && !client.SessionEnded(signOutErr) {
				a.notef("%s: warning: the token is deleted, but the master couldn't sign the session out: it stays valid until it ends, or you revoke it on your account page, %s/account. %v",
					name, c.URL, signOutErr)
				return nil
			}
			_, err = fmt.Fprintf(a.Stdout, "Logged out of %s.\n", plain(c.URL))
			if err == nil && token {
				a.notef("The personal access token is deleted from labctl's config, and stays valid until it expires: revoke it with labctl token revoke, or on your account page.")
			}
			return err
		},
	}
}

func authCommand() *command {
	return group("auth", "Your session with the master", &command{
		name: "status", nargs: 0, summary: "Show who you are, what you may do, and when your session or token ends",
		ops: []string{"get-me", "get-my-permissions", "list-my-sessions"},
		run: func(ctx context.Context, a *app, _ call) error { return a.authStatus(ctx) },
	})
}

func (a *app) authStatus(ctx context.Context) error {
	ctxName, c, err := a.currentContext()
	if err != nil {
		return err
	}
	me, err := a.do(ctx, "get-me", nil, nil, nil, "")
	if err != nil {
		return err
	}
	q := url.Values{}
	project := ""
	if a.opts.project != "" || c.ProjectID != "" {
		if project, err = a.projectID(ctx); err != nil {
			return err
		}
		q.Set("project_id", project)
	}
	perms, err := a.do(ctx, "get-my-permissions", nil, q, nil, "")
	if client.HasCode(err, "project_not_found") {
		a.notef("The project %s doesn't exist any more, or you can't see it.", cmp.Or(c.ProjectName, project))
		perms, err = a.do(ctx, "get-my-permissions", nil, nil, nil, "")
	}
	if err != nil {
		return err
	}
	var how struct {
		Auth struct {
			Method    string    `json:"method"`
			ExpiresAt time.Time `json:"expires_at"`
		} `json:"auth"`
	}
	if err := me.Decode(&how); err != nil {
		return err
	}
	if how.Auth.Method == "pat" {
		return a.tokenStatus(ctxName, c, me.Body, perms.Body, how.Auth.ExpiresAt)
	}
	current, currentRaw, err := a.currentSession(ctx)
	if err != nil {
		return err
	}
	if a.opts.output != "table" {
		body := slices.Concat([]byte(`{"context":"`+ctxName+`","user":`), me.Body, []byte(`,"permissions":`), perms.Body,
			[]byte(`,"session":`), currentRaw, []byte("}"))
		_, err = a.printJSON(body)
	} else {
		var user, p any
		if user, err = decode(me.Body); err != nil {
			return err
		}
		if p, err = decode(perms.Body); err != nil {
			return err
		}
		err = a.details(cols("Context context, Master url, User user.email, Name user.display_name, MFA user.mfa.enabled, "+
			"Admin permissions.is_admin, "+
			"Platform_permissions permissions.platform, Project project, Project_roles permissions.project.roles, "+
			"Project_permissions permissions.project.permissions, Session session, Session_ends ends"),
			map[string]any{"context": ctxName, "url": c.URL, "user": user, "permissions": p, "project": cmp.Or(a.opts.project, c.ProjectName),
				"session": current.ID, "ends": endOf(current).Format(time.RFC3339)})
	}
	if err != nil {
		return err
	}
	if left := current.ExpiresAt.Sub(a.Now()); left < endsSoon {
		a.notef("%s: warning: your session ends in %s, however active it is: run %s", name, roughly(left), a.loginCommand())
	}
	return nil
}

// tokenStatus prints auth status for a personal access token, which has no
// session: the user, what they and the token may do, and when it expires.
func (a *app) tokenStatus(ctxName string, c *config.Context, me, perms []byte, expires time.Time) error {
	var err error
	if a.opts.output != "table" {
		body := slices.Concat([]byte(`{"context":"`+ctxName+`","user":`), me, []byte(`,"permissions":`), perms,
			[]byte(`,"session":null}`))
		_, err = a.printJSON(body)
	} else {
		var user, p any
		if user, err = decode(me); err != nil {
			return err
		}
		if p, err = decode(perms); err != nil {
			return err
		}
		err = a.details(cols("Context context, Master url, User user.email, Name user.display_name, Method user.auth.method, "+
			"Token user.auth.token_id, Token_permissions user.auth.permissions, Token_projects user.auth.project_ids, "+
			"Token_expires user.auth.expires_at, Platform_permissions permissions.platform, Project project, "+
			"Project_permissions permissions.project.permissions"),
			map[string]any{"context": ctxName, "url": c.URL, "user": user, "permissions": p, "project": cmp.Or(a.opts.project, c.ProjectName)})
	}
	if err != nil {
		return err
	}
	if left := expires.Sub(a.Now()); left < endsSoon {
		a.notef("%s: warning: your personal access token expires in %s: create another with labctl token create", name, roughly(left))
	}
	return nil
}

// endOf returns when the session ends unless it's used before then.
func endOf(s ownSession) time.Time {
	if s.IdleExpiresAt.Before(s.ExpiresAt) {
		return s.IdleExpiresAt
	}
	return s.ExpiresAt
}

// roughly returns a duration in its largest unit, such as "2 days".
func roughly(d time.Duration) string {
	unit, n := "minute", int(d/time.Minute)
	switch {
	case d >= 48*time.Hour:
		unit, n = "day", int(d/(24*time.Hour))
	case d >= 2*time.Hour:
		unit, n = "hour", int(d/time.Hour)
	}
	if n == 1 {
		return "1 " + unit
	}
	return fmt.Sprintf("%d %ss", max(n, 0), unit)
}

// currentSession returns labctl's own session, and its JSON.
func (a *app) currentSession(ctx context.Context) (ownSession, []byte, error) {
	q := url.Values{"limit": {"200"}}
	for range maxPages {
		res, err := a.do(ctx, "list-my-sessions", nil, q, nil, "")
		if err != nil {
			return ownSession{}, nil, err
		}
		var p struct {
			Items      []raw   `json:"items"`
			NextCursor *string `json:"next_cursor"`
		}
		if err := res.Decode(&p); err != nil {
			return ownSession{}, nil, err
		}
		for _, it := range p.Items {
			var s ownSession
			if err := (client.Response{Body: it}).Decode(&s); err != nil {
				return ownSession{}, nil, err
			}
			if s.Current {
				return s, it, nil
			}
		}
		if p.NextCursor == nil {
			break
		}
		q.Set("cursor", *p.NextCursor)
	}
	return ownSession{}, nil, errors.New("the master doesn't list this session")
}

func contextCommand() *command {
	return group("context", "The masters that you logged in to",
		&command{
			name: "list", nargs: 0, summary: "List the contexts",
			run: func(_ context.Context, a *app, _ call) error {
				f, err := a.load()
				if err != nil {
					return err
				}
				var items []any
				for _, n := range slices.Sorted(maps.Keys(f.Contexts)) {
					c := f.Contexts[n]
					items = append(items, map[string]any{
						"name": n, "current": n == f.Current, "url": c.URL, "user": c.User, "logged_in": c.Token != "", "project": c.ProjectName,
					})
				}
				return a.printOwn(items, cols("NAME name, CURRENT current, URL url, USER user, LOGGED_IN logged_in, PROJECT project"))
			},
		},
		&command{
			name: "use", args: "<context>", nargs: 1, summary: "Make a context the current one",
			run: func(_ context.Context, a *app, in call) error {
				f, err := a.load()
				if err != nil {
					return err
				}
				if f.Contexts[in.args[0]] == nil {
					return fmt.Errorf("there's no context %q: labctl context list shows them", in.args[0])
				}
				f.Current = in.args[0]
				if err := f.Save(); err != nil {
					return err
				}
				_, err = fmt.Fprintf(a.Stdout, "The current context is %s.\n", f.Current)
				return err
			},
		},
		&command{
			name: "delete", args: "<context>", nargs: 1, summary: "Delete a context that you're logged out of",
			run: func(_ context.Context, a *app, in call) error {
				f, err := a.load()
				if err != nil {
					return err
				}
				c := f.Contexts[in.args[0]]
				switch {
				case c == nil:
					return fmt.Errorf("there's no context %q: labctl context list shows them", in.args[0])
				case c.Token != "":
					return fmt.Errorf("you're logged in to %s: run labctl logout --context %s first", c.URL, in.args[0])
				}
				delete(f.Contexts, in.args[0])
				if f.Current == in.args[0] {
					f.Current = ""
				}
				if err := f.Save(); err != nil {
					return err
				}
				_, err = fmt.Fprintln(a.Stdout, "Context deleted.")
				return err
			},
		},
	)
}

// projectUseCommand sets the default project of the context.
func projectUseCommand() *command {
	return &command{
		name: "use", args: "<project>", nargs: 1, summary: "Make a project the context's default", ops: []string{"get-project"},
		run: func(ctx context.Context, a *app, in call) error {
			n, _, err := a.currentContext()
			if err != nil {
				return err
			}
			if n == envToken {
				return usagef("with MYLAB_TOKEN, there's no context to keep a default project in: give --project to each command")
			}
			id, err := a.resolve(ctx, "project", in.args[0])
			if err != nil {
				return err
			}
			res, err := a.do(ctx, "get-project", map[string]string{"project_id": id}, nil, nil, "")
			if err != nil {
				return err
			}
			var p struct {
				ID   string `json:"id"`
				Name string `json:"name"`
			}
			if err := res.Decode(&p); err != nil {
				return err
			}
			f, err := a.load()
			if err != nil {
				return err
			}
			f.Contexts[n].ProjectID, f.Contexts[n].ProjectName = p.ID, p.Name
			if err := f.Save(); err != nil {
				return err
			}
			_, err = fmt.Fprintf(a.Stdout, "The default project of %s is %s.\n", n, plain(p.Name))
			return err
		},
	}
}

func versionCommand() *command {
	return &command{
		name: "version", nargs: 0, summary: "Print labctl's version, commit and build time",
		run: func(_ context.Context, a *app, _ call) error {
			_, err := buildinfo.Get().WriteTo(a.Stdout)
			return err
		},
	}
}
