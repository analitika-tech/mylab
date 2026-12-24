package labctl

import (
	"encoding/json"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

// patToken returns a personal access token of the fake master.
func patToken(n int) string {
	return "mlp_" + strings.Repeat("abcdefgh"[n:n+1], 52)
}

// token create sends the permissions of --permission and --preset, sorted,
// once each, the projects of --limit-project by their IDs, and the expiry
// of --expires-in; it prints the token alone on stdout, and -o json the
// answer.
func TestTokenCreate(t *testing.T) {
	m := newFakeMaster(t)
	u := loggedIn(t, m)
	now := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
	u.env.Now = func() time.Time { return now }
	answer := `{"token":"` + patToken(1) + `","id":"t1","name":"ci","permissions":["servers.read"],"project_ids":["` + projectID +
		`"],"expires_at":"2027-03-17T09:00:00Z","status":"active"}`
	var got map[string]any
	m.handle("POST /me/tokens", func(w http.ResponseWriter, r *http.Request) {
		got = nil
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Error(err)
		}
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(answer))
	})

	u.check(0, []string{"token", "create", "ci", "--preset", "provisioning", "--permission", "servers.read",
		"--permission", "stacks.read", "--limit-project", "genomics", "--expires-in", "90d"}, "expires at 2027-03-17T09:00:00Z")
	if u.out.String() != patToken(1)+"\n" {
		t.Errorf("stdout is %q, want the token alone", u.out.String())
	}
	want := []any{"join_tokens.manage", "playbook_runs.execute", "playbook_runs.read", "servers.create", "servers.read",
		"servers.update", "ssh_keys.read", "stacks.read", "workers.read"}
	if got["name"] != "ci" || !slices.Equal(got["permissions"].([]any), want) ||
		!slices.Equal(got["project_ids"].([]any), []any{projectID}) || got["expires_at"] != "2027-03-17T09:00:00Z" {
		t.Errorf("the request was %v", got)
	}
	u.check(0, []string{"token", "create", "ci", "--permission", "servers.read", "--limit-project", projectID, "--expires-in", "36h", "-o", "json"})
	if strings.TrimSpace(u.out.String()) != answer || got["expires_at"] != "2026-12-18T21:00:00Z" {
		t.Errorf("-o json printed %s, for %v", u.out.String(), got)
	}

	u.check(3, []string{"token", "create", "ci", "--permission", "servers.read", "--limit-project", "genomics"}, "--expires-in")
	u.check(3, []string{"token", "create", "ci", "--expires-in", "1d", "--limit-project", "genomics"}, "--permission, --preset")
	u.check(3, []string{"token", "create", "ci", "--permission", "servers.read", "--expires-in", "1d"}, "--limit-project", "per project")
	u.check(3, []string{"token", "create", "ci", "--preset", "everything", "--expires-in", "1d", "--limit-project", "genomics"},
		`no preset "everything"`, "provisioning")
	u.check(3, []string{"token", "create", "ci", "--permission", "servers.read", "--limit-project", "genomics", "--expires-in", "soon"},
		"number of days")
	u.check(0, []string{"token", "presets"}, "provisioning", "join_tokens.manage")
}

// The names of tokens resolve among the active ones: a revoked token may
// share its name with an active one.
func TestTokenNames(t *testing.T) {
	m := newFakeMaster(t)
	u := loggedIn(t, m)
	m.json("GET /me/tokens", `{"items":[{"id":"01a25eb5-0000-7000-8000-00000000000a","name":"ci","status":"revoked"},`+
		`{"id":"01a25eb5-0000-7000-8000-00000000000b","name":"ci","status":"active"}],"next_cursor":null}`)
	m.handle("DELETE /me/tokens/01a25eb5-0000-7000-8000-00000000000b", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	u.check(0, []string{"token", "revoke", "ci"}, "Token revoked.")
}

// login --token-file keeps a personal access token in the context, once it
// works, without a device login; logout deletes it without signing out,
// which only a session may do; and an ended token says so.
func TestTokenLogin(t *testing.T) {
	m := newFakeMaster(t)
	u := newUser(t)
	m.sessions[patToken(2)] = true
	u.env.Stdin = strings.NewReader(patToken(2) + "\n")
	u.check(0, []string{"login", m.srv.URL, "--token-file", "-"}, "Logged in to "+m.srv.URL+" as ada@lab.test.")
	if len(m.callsTo("POST /auth/device-logins")) != 0 {
		t.Error("a login with a token started a device login")
	}
	name := strings.TrimPrefix(m.srv.URL, "http://")
	if c := u.config().Contexts[name]; c == nil || c.Token.Reveal() != patToken(2) {
		t.Fatalf("the context is %+v", c)
	}
	u.check(0, []string{"project", "list"}, "genomics")
	if c := m.callsTo("GET /projects"); len(c) == 0 || c[len(c)-1].auth != patToken(2) {
		t.Errorf("the calls weren't made with the token: %+v", c)
	}

	delete(m.sessions, patToken(2))
	u.check(3, []string{"project", "list"}, "personal access token has expired, or was revoked", "labctl token create")
	m.sessions[patToken(2)] = true
	u.check(0, []string{"logout"}, "Logged out", "stays valid until it expires", "labctl token revoke")
	if len(m.callsTo("POST /auth/sign-out")) != 0 || u.config().Contexts[name].Token != "" {
		t.Error("logout signed a token out, or kept it")
	}

	// A token that isn't one, or that doesn't work, stores nothing.
	u = newUser(t)
	u.env.Stdin = strings.NewReader(sessionToken(3))
	u.check(3, []string{"login", m.srv.URL, "--token-file", "-"}, "personal access token")
	u.env.Stdin = strings.NewReader(patToken(4))
	u.check(3, []string{"login", m.srv.URL, "--token-file", "-"}, "the token doesn't work, so nothing was stored")
	if len(u.config().Contexts) != 0 {
		t.Errorf("a failed login stored %+v", u.config().Contexts)
	}
}

// MYLAB_TOKEN, with MYLAB_URL, works without a config file: CI's way. It
// has no context to keep a default project in, nor a token to log out.
func TestEnvToken(t *testing.T) {
	m := newFakeMaster(t)
	u := newUser(t)
	env := map[string]string{"MYLAB_TOKEN": patToken(5), "MYLAB_URL": m.srv.URL}
	u.env.Getenv = func(k string) string { return env[k] }
	m.sessions[patToken(5)] = true
	u.check(0, []string{"project", "list"}, "genomics")
	if c := m.callsTo("GET /projects"); len(c) != 1 || c[0].auth != patToken(5) {
		t.Errorf("the call wasn't made with MYLAB_TOKEN: %+v", c)
	}
	if _, err := os.Stat(u.env.ConfigPath); !os.IsNotExist(err) {
		t.Errorf("MYLAB_TOKEN wrote a config file: %v", err)
	}
	u.check(3, []string{"project", "use", "genomics"}, "give --project to each command")
	u.check(3, []string{"logout"}, "MYLAB_TOKEN", "unset it")
	delete(m.sessions, patToken(5))
	u.check(3, []string{"project", "list"}, "the token in MYLAB_TOKEN has expired, or was revoked")

	delete(env, "MYLAB_URL")
	u.check(3, []string{"project", "list"}, "MYLAB_TOKEN needs MYLAB_URL")
	env["MYLAB_URL"], env["MYLAB_TOKEN"] = m.srv.URL, sessionToken(5)
	u.check(3, []string{"project", "list"}, "isn't a personal access token")
}

// auth status with a token shows the token's limits and expiry, and warns
// of one that expires within 3 days; a token can't list sessions.
func TestTokenAuthStatus(t *testing.T) {
	m := newFakeMaster(t)
	u := newUser(t)
	now := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
	u.env.Now = func() time.Time { return now }
	env := map[string]string{"MYLAB_TOKEN": patToken(6), "MYLAB_URL": m.srv.URL}
	u.env.Getenv = func(k string) string { return env[k] }
	m.sessions[patToken(6)] = true
	m.json("GET /me", `{"id":"u1","email":"ada@lab.test","display_name":"Ada","auth":{"method":"pat","token_id":"t6",`+
		`"permissions":["servers.read"],"project_ids":null,"expires_at":"2026-12-19T09:00:00Z"}}`)
	m.json("GET /me/permissions", `{"is_admin":false,"platform":[]}`)
	u.check(0, []string{"auth", "status"}, "pat", "t6", "servers.read", "2026-12-19", "warning: your personal access token expires in 2 days")
	if len(m.callsTo("GET /me/sessions")) != 0 {
		t.Error("auth status listed the sessions of a token")
	}
	u.check(0, []string{"auth", "status", "-o", "json"})
	var v struct {
		User struct {
			Auth struct{ Method string }
		}
		Session any
	}
	if err := json.Unmarshal(u.out.Bytes(), &v); err != nil || v.User.Auth.Method != "pat" || v.Session != nil {
		t.Errorf("the JSON is %s, %v", u.out.String(), err)
	}
}
