//go:build e2e

package e2e

import (
	"net/http"
	"regexp"
	"strings"
	"testing"
	"time"
)

// patForm is a personal access token: mlp_ and 52 characters.
var patForm = regexp.MustCompile(`^mlp_[a-z2-7]{52}\n$`)

// provisioning is the permissions of labctl's preset provisioning, sorted.
var provisioning = []string{
	"join_tokens.manage", "playbook_runs.execute", "playbook_runs.read", "servers.create", "servers.read",
	"servers.update", "ssh_keys.read", "workers.read",
}

// withToken returns a labctl call as the user ci, a CI job without a config
// file, with the token in MYLAB_TOKEN and the master in MYLAB_URL.
func withToken(ci *user, token string, want int, code string, args ...string) call {
	return call{user: ci, args: args, want: want, code: code,
		env: []string{"MYLAB_TOKEN=" + token, "MYLAB_URL=" + masterURL}}
}

// areaTokens: personal access tokens (LATER-01), which A, e2e's maintainer,
// creates for a CI job, ci, that runs labctl with MYLAB_TOKEN and no config;
// and T, a user whom the area invites into e2e, then removes and disables.
func areaTokens(t *testing.T, s *suite) {
	admin := s.user(t, "admin")
	a := s.user(t, "maintainer")
	e2e, e2eB := s.id(t, "project", "e2e"), s.id(t, "project", "e2e-b")
	ci := &user{Name: "ci"}
	s.sh(t, "client", "mkdir", "-p", ci.home())

	// 1. A token of the preset provisioning, limited to e2e: shown once.
	created := s.labObj(t, a, "token", "create", "ci", "--preset", "provisioning", "--limit-project", "e2e", "--expires-in", "1d")
	token := created.str("token")
	s.secret("the maintainer's token ci", token)
	mustEqual(t, "the token's form", patForm.MatchString(token+"\n"), true)
	mustEqual(t, "the token's permissions", strings.Join(created.strs("permissions"), " "), strings.Join(provisioning, " "))
	mustEqual(t, "the token's projects", strings.Join(created.strs("project_ids"), " "), e2e)
	listed := find(s.labObj(t, a, "token", "list").items(), "id", created.str("id"))
	if listed == nil || listed.str("status") != "active" || listed.get("token") != nil {
		t.Fatalf("token list: %v, want ci active, without the token", listed)
	}
	mustEqual(t, "token get", s.labObj(t, a, "token", "get", "ci").str("name"), "ci")
	// In a table, the token alone on stdout.
	res := s.run(t, call{user: a, args: []string{"token", "create", "printed", "--permission", "servers.read", "--limit-project", "e2e",
		"--expires-in", "1d"}})
	s.secret("the maintainer's token printed", strings.TrimSpace(res.stdout))
	mustEqual(t, "token create's stdout", patForm.MatchString(res.stdout), true)
	mustEqual(t, "token revoke", s.lab(t, a, "token", "revoke", "printed"), "Token revoked.\n")
	mustContain(t, "token presets", s.lab(t, a, "token", "presets"), "provisioning", "join_tokens.manage")
	// A token works per project: no platform permission, and its projects
	// are required.
	s.labRefused(t, a, "token_permission_not_allowed", "token", "create", "platform", "--permission", "users.read",
		"--limit-project", "e2e", "--expires-in", "1d")
	s.api(t, apiCall{user: a, method: http.MethodPost, path: "/api/v1/me/tokens", body: map[string]any{
		"name": "no-projects", "permissions": []string{"servers.read"}, "expires_at": time.Now().Add(48 * time.Hour).UTC(),
	}, want: http.StatusUnprocessableEntity, code: "token_project_invalid"})

	// 2. With MYLAB_TOKEN and MYLAB_URL alone: e2e, and none of e2e-b.
	servers := s.run(t, withToken(ci, token, 0, "", "server", "list", "--project", "e2e", "-o", "json")).stdout
	mustContain(t, "server list with the token", servers, `"vm-1"`)
	s.run(t, withToken(ci, token, 3, "project_not_found", "server", "list", "--project", e2eB))
	status := s.run(t, withToken(ci, token, 0, "", "auth", "status", "-o", "json")).stdout
	mustContain(t, "auth status with the token", status, `"method":"pat"`, `"token_id":"`+created.str("id")+`"`)
	// It wrote no config file: CI keeps the token in its secrets alone.
	if _, _, code, err := s.compose(t.Context(), nil, "exec", "-T", "client", "test", "-e",
		ci.home()+"/.config/labctl/config.json"); err != nil || code == 0 {
		t.Errorf("labctl wrote a config file with MYLAB_TOKEN: %v, %d", err, code)
	}

	// 3. The token runs a platform playbook on the master, and worker-install,
	// which mints a join token: here, the workers are current, so it
	// changes nothing. A token without join_tokens.manage can't.
	s.lab(t, admin, "platform-playbook", "create", "token-greet", "-f", "/e2e/playbooks/platform.yaml")
	s.run(t, withToken(ci, token, 0, "", "run", "token-greet", "--platform", "--project", "e2e", "--follow"))
	res = s.run(t, withToken(ci, token, 0, "", "run", "worker-install", "--builtin", "--project", "e2e", "--follow"))
	mustContain(t, "worker-install with the token", res.stdout, "PLAY RECAP")
	execOnly := s.labObj(t, a, "token", "create", "exec-only", "--permission", "playbook_runs.execute",
		"--limit-project", "e2e", "--expires-in", "1d").str("token")
	s.secret("the maintainer's token exec-only", execOnly)
	res = s.run(t, withToken(ci, execOnly, 3, "permission_denied", "run", "worker-install", "--builtin", "--project", "e2e"))
	mustContain(t, "worker-install without join_tokens.manage", res.stderr, "join_tokens.manage")
	mustEqual(t, "platform-playbook delete", s.lab(t, admin, "platform-playbook", "delete", "token-greet"), "Platform playbook deleted.\n")

	// 4. A token manages neither tokens nor the account. labctl logs in with
	// one, and logs out without signing it out, which only a session may.
	s.run(t, withToken(ci, token, 3, "session_required", "token", "create", "x", "--permission", "servers.read",
		"--limit-project", "e2e", "--expires-in", "1d"))
	s.run(t, withToken(ci, token, 3, "session_required", "session", "list"))
	s.run(t, withToken(ci, token, 3, "session_required", "alert", "notify", "create", "--email"))
	s.run(t, withToken(ci, token, 3, "session_required", "alert", "silence", "create", "--rule", "cpu", "--for", "1m"))
	res = s.run(t, withToken(ci, token, 3, "", "logout"))
	mustContain(t, "logout with MYLAB_TOKEN", res.stderr, "MYLAB_TOKEN")
	kept := &user{Name: "ci-login"}
	s.sh(t, "client", "mkdir", "-p", kept.home())
	res = s.run(t, call{user: kept, args: []string{"login", masterURL, "--token-file", "-"}, stdin: []byte(token + "\n")})
	mustEqual(t, "login --token-file", res.stdout, "Logged in to "+masterURL+" as "+a.Email+".\n")
	mustContain(t, "project list with the stored token", s.lab(t, kept, "project", "list"), "e2e")
	res = s.run(t, call{user: kept, args: []string{"logout"}})
	mustContain(t, "logout of a token", res.stderr, "stays valid until it expires")
	s.run(t, withToken(ci, token, 0, "", "server", "list", "--project", "e2e"))

	// 5. T's token: a 404 in e2e once T is out of it, still active; revoked
	// when T is disabled.
	tu := s.tokenUser(t, admin)
	tTok := s.labObj(t, tu, "token", "create", "t", "--permission", "servers.read", "--limit-project", "e2e", "--expires-in", "1d")
	s.secret("T's token", tTok.str("token"))
	s.run(t, withToken(ci, tTok.str("token"), 0, "", "server", "list", "--project", e2e))
	mustEqual(t, "member remove", s.lab(t, admin, "member", "remove", tu.Email, "--project", "e2e"), "Member removed.\n")
	s.run(t, withToken(ci, tTok.str("token"), 3, "project_not_found", "server", "list", "--project", e2e))
	mustEqual(t, "T's token, out of e2e", find(s.labObj(t, admin, "user", "token", "list", tu.Email).items(), "id",
		tTok.str("id")).str("status"), "active")
	s.lab(t, admin, "user", "disable", tu.Email)
	revoked := find(s.labObj(t, admin, "user", "token", "list", tu.Email).items(), "id", tTok.str("id"))
	mustEqual(t, "T's token, T disabled", revoked.str("status")+" "+revoked.str("revoked_reason"), "revoked user_disabled")
	s.run(t, withToken(ci, tTok.str("token"), 3, "", "server", "list", "--project", e2e))

	// 6. A stream that a token opened ends within a minute of its
	// revocation, and the token gets a 401.
	watcher := s.labObj(t, a, "token", "create", "watcher", "--permission", "alerts.read", "--limit-project", "e2e",
		"--expires-in", "1d")
	s.secret("the maintainer's token watcher", watcher.str("token"))
	alerts := s.run(t, withToken(ci, watcher.str("token"), 0, "", "alert", "list", "-o", "json")).stdout
	if strings.Contains(alerts, `"project_id":"`+e2eB+`"`) {
		t.Errorf("the token limited to e2e lists e2e-b's alerts: %s", alerts)
	}
	watch := s.startStream(t, withToken(ci, watcher.str("token"), 3, "", "alert", "watch", "-o", "json", "--debug"),
		"/api/v1/alerts/stream")
	start := time.Now()
	mustEqual(t, "token revoke", s.lab(t, a, "token", "revoke", "watcher"), "Token revoked.\n")
	res = watch.wait(t, 90*time.Second)
	mustContain(t, "the watch after the revocation", res.stderr, "the token in MYLAB_TOKEN has expired, or was revoked")
	if d := time.Since(start); d > 75*time.Second {
		t.Errorf("the stream ended %v after the revocation, want within a minute", d)
	}
	s.api(t, apiCall{token: watcher.str("token"), method: http.MethodGet, path: "/api/v1/me", want: http.StatusUnauthorized,
		code: "unauthenticated"})

	// 7. A command check that a token created runs while the token is
	// active, and is skipped once it's revoked, saying why: a revoked
	// token does nothing more. A session's change takes it over.
	checker := s.labObj(t, a, "token", "create", "checker", "--permission", "alerts.checks.manage", "--permission", "servers.exec",
		"--permission", "servers.read", "--permission", "alerts.read", "--limit-project", "e2e", "--expires-in", "1d")
	s.secret("the maintainer's token checker", checker.str("token"))
	s.run(t, withToken(ci, checker.str("token"), 0, "", "alert", "check", "create", "token-check", "--project", "e2e",
		"--server", "vm-1", "--interval", "30s", "--", "true"))
	s.run(t, withToken(ci, checker.str("token"), 0, "", "alert", "check", "run", "token-check", "--project", "e2e", "--wait"))
	mustEqual(t, "token revoke", s.lab(t, a, "token", "revoke", "checker"), "Token revoked.\n")
	res = s.run(t, call{user: a, args: []string{"alert", "check", "run", "token-check", "--project", "e2e", "--wait"}, want: 3})
	mustContain(t, "the run of the revoked token's check", res.stderr, "the check was skipped",
		"the personal access token that set it up was revoked")
	skipped := s.labObj(t, a, "alert", "check", "get", "token-check", "--project", "e2e")
	mustContain(t, "the skipped check", skipped.str("skipped_reason"), "was revoked")
	s.labObj(t, a, "alert", "check", "update", "token-check", "--project", "e2e", "--description", "Taken over by a session")
	s.run(t, call{user: a, args: []string{"alert", "check", "run", "token-check", "--project", "e2e", "--wait"}})
	mustEqual(t, "the check taken over", s.labObj(t, a, "alert", "check", "get", "token-check", "--project", "e2e").get("skipped_reason"),
		any(nil))
	s.lab(t, a, "alert", "check", "delete", "token-check", "--project", "e2e")

	// An admin revokes another user's token.
	mustEqual(t, "user token revoke", s.lab(t, admin, "user", "token", "revoke", a.Email, created.str("id")), "Token revoked.\n")
	s.run(t, withToken(ci, token, 3, "", "server", "list", "--project", "e2e"))
	s.lab(t, a, "token", "revoke", "exec-only")
}

// tokenUser invites T, a user of area 41's own, into e2e as a viewer, and
// logs labctl in as them.
func (s *suite) tokenUser(t *testing.T, admin *user) *user {
	t.Helper()
	const email = "token-user@example.test"
	if u := s.st.Users["token-user"]; u != nil {
		return u
	}
	s.labObj(t, admin, "invite", "create", email, "--grant", "e2e=viewer")
	token := linkToken(t, s.waitMails(t, email, "You're invited to myLab", 1), "/accept-invite")
	s.secret("T's invite", token)
	accepted := s.api(t, apiCall{method: http.MethodPost, path: "/api/v1/invites/accept",
		body: map[string]string{"token": token, "display_name": "E2E Token User"}, want: http.StatusOK}).obj(t)
	u := &user{Name: "token-user", Email: email, ID: accepted.str("user.id"), Token: accepted.str("token")}
	s.secret("T's session from the invite", u.Token)
	s.st.Users[u.Name] = u
	s.login(t, u)
	return u
}
