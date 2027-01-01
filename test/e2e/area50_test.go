//go:build e2e

package e2e

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// mailSettings are the variables of .env that set email up.
var mailSettings = []string{"MYLAB_SMTP_HOST", "MYLAB_SMTP_PORT", "MYLAB_SMTP_USERNAME", "MYLAB_SMTP_TLS", "MYLAB_MAIL_FROM"}

// recreateMaster recreates the master's container from the settings as they
// are now. Its log goes with the container, and the secrets area reads it,
// with what area 21 kept.
func (s *suite) recreateMaster(t *testing.T) {
	t.Helper()
	f, err := os.OpenFile(filepath.Join(s.cfg.out, "master-before-recreate.log"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(s.masterLog(t) + "\n"); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	s.composeOK(t, "up", "--detach", "--no-deps", "--wait", "--wait-timeout", "300", "master")
	s.waitMaster(t)
}

// areaWithoutEmail: the master recreated without the mail settings, as a new
// install may be, works, and refuses what needs email, through labctl and the
// API; with the settings again, emails arrive.
func areaWithoutEmail(t *testing.T, s *suite) {
	admin := s.user(t, "admin")
	maintainer := s.user(t, "maintainer")
	const invited = "without-email@example.test"
	invite := []string{"invite", "create", invited, "--grant", "e2e=viewer"}
	rule := s.labObj(t, maintainer, "alert", "notify", "create", "--email", "--rule", "service_down").str("id")
	mustEqual(t, "email is set up", s.get(t, nil, "/api/v1/setup").str("email_configured"), "true")
	before := len(s.mails(t, invited, "You're invited to myLab"))

	t.Run("without", func(t *testing.T) {
		// Compose takes a variable of its environment over .env's, an empty
		// one too, and t.Setenv puts them back.
		for _, name := range mailSettings {
			t.Setenv(name, "")
		}
		s.recreateMaster(t)
		mustContain(t, "the startup log", s.masterLog(t), "the SMTP settings are missing, so email isn't set up")
		mustEqual(t, "email isn't set up", s.get(t, nil, "/api/v1/setup").str("email_configured"), "false")

		// The admin signs in with the password, and a stack deploys.
		s.signIn(t, admin, s.st.Values["admin password"])
		s.waitWorkers(t, maintainer, time.Minute, "vm-1", "vm-2", "vm-3")
		s.lab2(t, maintainer, 0, "deploy", "alpha", "--follow")

		// What needs email is refused, a sign-in link for any address.
		s.labRefused(t, admin, "email_not_configured", invite...)
		for _, email := range []string{admin.Email, "nobody@example.test"} {
			s.api(t, apiCall{method: http.MethodPost, path: "/api/v1/auth/sign-in-links", body: map[string]string{"email": email},
				want: http.StatusConflict, code: "email_not_configured"})
		}
		s.labRefused(t, maintainer, "email_not_configured", "alert", "notify", "create", "--email")
		s.labRefused(t, maintainer, "email_not_configured", "alert", "notify", "test", rule)
		mustEqual(t, "the rule from before", s.labObj(t, maintainer, "alert", "notify", "get", rule).str("last_error"),
			"email isn't set up on this master")
		mustContain(t, "the rules", s.lab(t, maintainer, "alert", "notify", "list"), "email isn't set up")

		// The web UI says so, and doesn't offer it.
		page := s.webBody(t, admin, "/admin/invites")
		mustContain(t, "the page of the invites", page, "Email isn&#39;t set up.")
		if strings.Contains(page, `href="/admin/invites/new"`) {
			t.Error("the page of the invites offers a new one")
		}
	})
	if t.Failed() {
		return
	}

	s.recreateMaster(t)
	mustEqual(t, "email is set up again", s.get(t, nil, "/api/v1/setup").str("email_configured"), "true")
	s.waitWorkers(t, maintainer, time.Minute, "vm-1", "vm-2", "vm-3")
	o := s.labObj(t, admin, invite...)
	s.secret("the invite once email is back", linkToken(t, s.waitMails(t, invited, "You're invited to myLab", before+1), "/accept-invite"))
	mustEqual(t, "invite revoke", s.lab(t, admin, "invite", "revoke", o.str("id")), "Invite revoked.\n")
	mustEqual(t, "the rule's last error once email is back",
		s.labObj(t, maintainer, "alert", "notify", "get", rule).str("last_error"), "")
	mustEqual(t, "its test", s.labObj(t, maintainer, "alert", "notify", "test", rule).str("status"), "queued")
	s.lab(t, maintainer, "alert", "notify", "delete", rule)
}
