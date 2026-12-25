//go:build e2e

package e2e

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The dev lab's admin, as dev/README.md sets it up, so that a person signs
// in to the seeded lab as before.
const (
	labAdminEmail    = "admin@lab.test"
	labAdminPassword = "correct horse battery staple"
)

// labUser is a user whom the seed invites, with their grant: the suite's
// invitees (area 6), at addresses of the lab's, and outsider. Those that
// leave are removed from the grant's project once they've signed in, as
// area 7 removes throwaway, so they belong to no project.
type labUser struct {
	name, grant, displayName string
	leave                    bool
}

var labUsers = []labUser{
	{"maintainer", "e2e=maintainer", "Lab Maintainer", false},
	{"operator", "e2e=operator", "Lab Operator", false},
	{"viewer", "e2e=viewer", "Lab Viewer", false},
	{"auditor", "e2e=e2e-reader", "Lab Auditor", false},
	{"maintainer-b", "e2e-b=maintainer", "Lab Maintainer B", false},
	{"throwaway", "e2e=viewer", "Lab Throwaway", true},
	{"outsider", "e2e-b=viewer", "Lab Outsider", true},
}

// TestLabSeed seeds the dev lab (DEV-01): make lab-seed-data runs it, with
// E2E_LAB=1, through dev/scripts/lab.sh. It leaves what the setup areas, 1
// to 14, leave, under the suite's names, so that make lab-test runs a
// feature area alone:
//
//   - the admin, admin@lab.test, and the suite's users at @lab.test, each with
//     a session for the harness's API calls, from the admin's password or a
//     sign-in link read from Mailpit, and labctl logged in, in the client, in
//     a HOME of their own, /home/<user>, and as a context named after them
//     in the client's own HOME, /home/lab, each with their project as its
//     default, e2e the admin's, as area 4 leaves it;
//   - the projects e2e and e2e-b, the role e2e-reader, the operator a project
//     creator, and e2e-operator, the project that they create in area 7;
//   - area 11's variables: e2e's E2E_PLAIN, the secret DB_PASSWORD in e2e
//     and e2e-b, and the platform's APP_GREETING; and area 12's playbooks
//     of e2e, e2e-check and e2e-sleep;
//   - e2e's SSH key, the lab's own (dev/.secrets/lab_ed25519), vm-1 to vm-3
//     its servers, vm-1 the manager, their workers, the swarm, and the lab's
//     registry; vm-3's first worker revoked, and a new one, as area 14 leaves
//     them; and no stack, as area 14 leaves none (DEV-03);
//   - e2e-b's SSH key, the same, and vm-4 its server, in no cluster, as area 9
//     leaves it;
//   - a personal access token of the maintainer's, limited to e2e, as the
//     client's context maintainer-token;
//   - with E2E_LAB_K8S=1, the project e2e-k8s, as area 25 leaves it: k3s on
//     vm-5, its control plane, and vm-6, and the namespace shop.
//
// It writes the suite's state.json, which make lab-snapshot keeps. Running
// it again changes nothing that's as it should be.
func TestLabSeed(t *testing.T) {
	s := newSuite(t)
	if !s.cfg.lab {
		t.Skip("make lab-seed-data runs it, against the dev lab")
	}
	secrets := os.Getenv("E2E_LAB_SECRETS")
	if secrets == "" {
		t.Fatal("E2E_LAB_SECRETS isn't set: run make lab-seed-data")
	}
	read := func(name string) []byte {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(secrets, name)) //nolint:gosec // G304: the lab's own secrets.
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	s.step = "lab-seed"
	// Whatever it got to is kept, so that running it again goes on from
	// there.
	t.Cleanup(func() { s.saveState(t) })
	s.copyTestdata(t)

	admin := s.seedAdmin(t, strings.TrimSpace(string(read("setup-token"))))
	for _, name := range []string{"e2e", "e2e-b"} {
		s.seedProject(t, admin, name)
	}
	s.lab(t, admin, "project", "use", "e2e")
	if s.labPoll(t, admin, "role", "get", "e2e-reader").exit != 0 {
		r := s.labObj(t, admin, "role", "create", "e2e-reader", "--scope", "project",
			"--description", "Reads the stacks, their deployments and the audit log", "--permission", "project.read",
			"--permission", "stacks.read", "--permission", "deployments.read", "--permission", "monitoring.read",
			"--permission", "logs.read", "--permission", "audit.read")
		s.setID("role", "e2e-reader", r.str("id"))
	}
	for _, lu := range labUsers {
		s.seedUser(t, admin, lu)
	}
	operator := s.user(t, "operator")
	s.lab(t, admin, "user", "set-roles", operator.Email, "--role", "project-creator")
	if s.labPoll(t, operator, "project", "get", "e2e-operator").exit != 0 {
		s.labObj(t, operator, "project", "create", "e2e-operator")
	}
	s.setID("project", "e2e-operator", s.labObj(t, operator, "project", "get", "e2e-operator").str("id"))

	maintainer := s.user(t, "maintainer")
	s.seedVariables(t, admin, maintainer, s.user(t, "maintainer-b"))
	for name, file := range map[string]string{"e2e-check": "check.yaml", "e2e-sleep": "sleep.yaml"} {
		if s.labPoll(t, maintainer, "playbook", "get", name, "--project", "e2e").exit != 0 {
			s.labObj(t, maintainer, "playbook", "create", name, "-f", "/e2e/playbooks/"+file, "--project", "e2e")
		}
	}
	key := read("lab_ed25519")
	s.seedKey(t, maintainer, "e2e", key)
	s.seedKey(t, s.user(t, "maintainer-b"), "e2e-b", key)
	s.seedServers(t, maintainer, "e2e", map[int]string{1: "manager", 2: "worker", 3: "worker"}, "")
	s.seedServers(t, s.user(t, "maintainer-b"), "e2e-b", map[int]string{4: ""}, "")
	if s.labPoll(t, maintainer, "registry", "get", "lab", "--project", "e2e").exit != 0 {
		r := s.run(t, call{user: maintainer, args: []string{"registry", "create", "lab", "--url", "http://registry:5000",
			"--username", "lab", "--password-file", "-", "--description", "The lab's registry", "--project", "e2e", "-o", "json"},
			stdin: read("registry-password")}).obj(t)
		s.setID("registry", "lab", r.str("id"))
	} else {
		s.setID("registry", "lab", s.labObj(t, maintainer, "registry", "get", "lab", "--project", "e2e").str("id"))
	}
	s.seedWorkers(t, maintainer, "e2e", "swarm-cluster", "vm-1", "vm-2", "vm-3")
	s.seedRevokedWorker(t, maintainer)
	s.seedContexts(t)

	if os.Getenv("E2E_LAB_K8S") == "1" {
		s.seedKubernetes(t, admin, key)
	}
	t.Logf("the lab is seeded: make lab-snapshot keeps it")
}

// labPoll runs labctl as u, and returns how it ended, whatever its exit
// code: a check of whether something exists.
func (s *suite) labPoll(t *testing.T, u *user, args ...string) result {
	t.Helper()
	return s.run(t, call{user: u, args: args, poll: true})
}

// signedIn reports whether u's session still works.
func (s *suite) signedIn(t *testing.T, u *user) bool {
	t.Helper()
	if u.Token == "" {
		return false
	}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, masterURL+"/api/v1/me", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+u.Token)
	res, err := s.http.Do(req)
	if err != nil {
		t.Fatalf("GET /api/v1/me: %v", err)
	}
	_ = res.Body.Close()
	return res.StatusCode == http.StatusOK
}

// newMail waits for an email to the address with the subject, beyond the
// before that there were, and returns its text.
func (s *suite) newMail(t *testing.T, to, subject string, before int) string {
	t.Helper()
	var got []mailMessage
	waitFor(t, time.Minute, fmt.Sprintf("a new email %q to %s", subject, to), func() (bool, string) {
		got = s.mails(t, to, subject)
		return len(got) > before, fmt.Sprintf("%d", len(got))
	})
	var msg struct {
		Text string `json:"Text"`
	}
	s.mailpit(t, http.MethodGet, "/message/"+got[0].ID, &msg)
	return strings.ReplaceAll(msg.Text, "\r\n", "\n")
}

// seedLogin logs labctl in as u, in the client, unless it is already.
func (s *suite) seedLogin(t *testing.T, u *user) {
	t.Helper()
	if s.labPoll(t, u, "auth", "status").exit != 0 {
		s.login(t, u)
	}
}

// seedAdmin sets the master up with the lab's admin, unless it is, and
// signs them in.
func (s *suite) seedAdmin(t *testing.T, setupToken string) *user {
	t.Helper()
	admin := s.st.Users["admin"]
	if admin == nil {
		admin = &user{Name: "admin", Email: labAdminEmail}
		s.st.Users["admin"] = admin
	}
	if s.get(t, nil, "/api/v1/setup").str("open") == "true" {
		s.api(t, apiCall{method: http.MethodPost, path: "/api/v1/setup/admin", want: http.StatusCreated,
			body: map[string]string{"setup_token": setupToken, "email": admin.Email, "display_name": "Lab Admin", "password": labAdminPassword}})
	}
	if !s.signedIn(t, admin) {
		admin.Token = s.signIn(t, admin, labAdminPassword)
	}
	admin.ID = s.get(t, admin, "/api/v1/me").str("id")
	s.st.Values["admin password"] = labAdminPassword
	s.seedLogin(t, admin)
	return admin
}

// seedProject creates a project, unless it exists.
func (s *suite) seedProject(t *testing.T, admin *user, name string, args ...string) {
	t.Helper()
	if s.labPoll(t, admin, "project", "get", name).exit != 0 {
		s.labObj(t, admin, append([]string{"project", "create", name, "--description", "The dev lab's project " + name + " (make lab-seed-data)"},
			args...)...)
	}
	s.setID("project", name, s.labObj(t, admin, "project", "get", name).str("id"))
}

// seedUser invites a user, unless they exist, signs them in, and logs
// labctl in.
func (s *suite) seedUser(t *testing.T, admin *user, lu labUser) {
	t.Helper()
	u := s.st.Users[lu.name]
	if u == nil {
		u = &user{Name: lu.name, Email: lu.name + "@lab.test"}
		s.st.Users[lu.name] = u
	}
	if got := s.labPoll(t, admin, "user", "get", u.Email, "-o", "json"); got.exit == 0 {
		u.ID = got.obj(t).str("id")
	} else {
		const subject = "You're invited to mylab"
		before := len(s.mails(t, u.Email, subject))
		s.labObj(t, admin, "invite", "create", u.Email, "--grant", lu.grant)
		token := linkToken(t, s.newMail(t, u.Email, subject, before), "/accept-invite")
		a := s.api(t, apiCall{method: http.MethodPost, path: "/api/v1/invites/accept",
			body: map[string]string{"token": token, "display_name": lu.displayName}, want: http.StatusOK}).obj(t)
		u.ID, u.Token = a.str("user.id"), a.str("token")
	}
	if !s.signedIn(t, u) {
		const subject = "Your mylab sign-in link"
		before := len(s.mails(t, u.Email, subject))
		s.api(t, apiCall{method: http.MethodPost, path: "/api/v1/auth/sign-in-links", body: map[string]string{"email": u.Email},
			want: http.StatusAccepted})
		token := linkToken(t, s.newMail(t, u.Email, subject, before), "/sign-in")
		u.Token = s.api(t, apiCall{method: http.MethodPost, path: "/api/v1/auth/sign-in-links/redeem",
			body: map[string]string{"token": token}, want: http.StatusOK}).obj(t).str("token")
	}
	s.seedLogin(t, u)
	project, _, _ := strings.Cut(lu.grant, "=")
	if !lu.leave {
		s.lab(t, u, "project", "use", project)
		return
	}
	if find(s.labObj(t, admin, "member", "list", "--project", project).items(), "email", u.Email) != nil {
		s.lab(t, admin, "member", "remove", u.Email, "--project", project)
	}
}

// seedVariables sets area 11's variables, unless they're set: DB_PASSWORD
// gets a new value when the state has none, which is a secret's value that
// nobody can read back.
func (s *suite) seedVariables(t *testing.T, admin, maintainer, maintainerB *user) {
	t.Helper()
	if s.labPoll(t, maintainer, "variable", "get", "E2E_PLAIN", "--project", "e2e").exit != 0 {
		s.run(t, call{user: maintainer, args: []string{"variable", "create", "E2E_PLAIN", "--value-file", "-", "--description",
			"A plain variable", "--project", "e2e"}, stdin: []byte("plain value 2\n")})
	}
	password := s.st.Values["DB_PASSWORD"]
	fresh := password == ""
	if fresh {
		password = newSecret(t)
	}
	for _, u := range []*user{maintainer, maintainerB} {
		project := "e2e"
		if u == maintainerB {
			project = "e2e-b"
		}
		exists := s.labPoll(t, u, "variable", "get", "DB_PASSWORD", "--project", project).exit == 0
		switch {
		case !exists:
			s.run(t, call{user: u, args: []string{"variable", "create", "DB_PASSWORD", "--secret", "--value-file", "-", "--project", project},
				stdin: []byte(password + "\n")})
		case fresh:
			s.run(t, call{user: u, args: []string{"variable", "update", "DB_PASSWORD", "--value-file", "-", "--project", project},
				stdin: []byte(password + "\n")})
		}
	}
	s.st.Values["DB_PASSWORD"] = password
	if s.labPoll(t, admin, "platform-variable", "get", "APP_GREETING").exit != 0 {
		s.run(t, call{user: admin, args: []string{"platform-variable", "create", "APP_GREETING", "--value-file", "-", "--description", "A greeting"},
			stdin: []byte("hello from the platform\n")})
	}
}

// seedKey adds the lab's SSH key to a project, as a key named after it,
// unless it's there.
func (s *suite) seedKey(t *testing.T, u *user, project string, key []byte) {
	t.Helper()
	if s.labPoll(t, u, "ssh-key", "get", project, "--project", project).exit != 0 {
		s.run(t, call{user: u, args: []string{"ssh-key", "create", project, "--private-key-file", "-",
			"--description", "The dev lab's key (dev/.secrets/lab_ed25519)", "--project", project, "-o", "json"}, stdin: key})
	}
	s.setID("ssh-key", project, s.labObj(t, u, "ssh-key", "get", project, "--project", project).str("id"))
}

// seedServers adds vm-N to a project as its servers, with the cluster
// roles given, "" for none, pinning their host keys, unless they're there.
// The IDs are recorded as "server vm-N", and the suffix after it.
func (s *suite) seedServers(t *testing.T, u *user, project string, roles map[int]string, suffix string) {
	t.Helper()
	for n := 1; n <= 7; n++ {
		role, ok := roles[n]
		if !ok {
			continue
		}
		name := fmt.Sprintf("vm-%d", n)
		if s.labPoll(t, u, "server", "get", name, "--project", project).exit != 0 {
			fp := strings.Fields(s.vm(t, n, "ssh-keygen", "-lf", "/etc/ssh/ssh_host_ed25519_key.pub"))
			if len(fp) < 2 {
				t.Fatalf("%s's host key: %v", name, fp)
			}
			args := []string{"server", "create", name, "--address", s.vmAddress(t, n), "--ssh-user", "root", "--ssh-key", project,
				"--expected-host-key-fingerprint", fp[1], "--project", project}
			if role != "" {
				args = append(args, "--cluster-role", role)
			}
			s.labObj(t, u, args...)
		}
		s.setID("server", name+suffix, s.labObj(t, u, "server", "get", name, "--project", project).str("id"))
	}
}

// seedWorkers installs the servers' workers, unless every one is
// connected, and forms the project's cluster with its built-in playbook,
// unless it's formed, and records e2e's workers' IDs.
func (s *suite) seedWorkers(t *testing.T, u *user, project, cluster string, servers ...string) {
	t.Helper()
	connected := func() map[string]obj {
		out := map[string]obj{}
		for _, w := range s.labObj(t, u, "worker", "list", "--project", project).items() {
			if w.str("status") == "active" && w.str("connected") == "true" {
				out[w.str("server_name")] = w
			}
		}
		return out
	}
	ws := connected()
	installed := len(ws) < len(servers)
	if installed {
		s.lab(t, u, "run", "worker-install", "--builtin", "--follow", "--project", project)
	}
	// cluster get answers once the cluster is formed: a Kubernetes
	// project's workers connect before k3s runs.
	if installed || s.labPoll(t, u, "cluster", "get", "--project", project).exit != 0 {
		s.lab(t, u, "run", cluster, "--builtin", "--follow", "--project", project)
	}
	waitFor(t, 2*time.Minute, "the workers and the cluster of "+project, func() (bool, string) {
		ws = connected()
		if len(ws) < len(servers) {
			return false, fmt.Sprintf("%d of %d workers connected", len(ws), len(servers))
		}
		res := s.labPoll(t, u, "cluster", "get", "--project", project)
		return res.exit == 0, res.stderr
	})
	for _, name := range servers {
		if project == "e2e" {
			s.setID("worker", name, ws[name].str("id"))
		}
	}
}

// seedRevokedWorker revokes vm-3's worker and installs a new one, as area 14
// does, unless a revoked worker of vm-3 is recorded, as "worker vm-3
// revoked", which areas 18 and 19 read.
func (s *suite) seedRevokedWorker(t *testing.T, u *user) {
	t.Helper()
	e2e := []string{"--project", "e2e"}
	if id := s.st.IDs["worker vm-3 revoked"]; id != "" {
		if w := s.labPoll(t, u, append([]string{"worker", "get", id, "-o", "json"}, e2e...)...); w.exit == 0 && w.obj(t).str("status") == "revoked" {
			return
		}
	}
	old := s.id(t, "worker", "vm-3")
	s.lab(t, u, append([]string{"worker", "revoke", old}, e2e...)...)
	s.setID("worker", "vm-3 revoked", old)
	waitFor(t, time.Minute, "the revoked worker disconnected", func() (bool, string) {
		w := s.labObj(t, u, append([]string{"worker", "get", old}, e2e...)...)
		return w.str("status") == "revoked" && w.str("connected") == "false", w.str("status") + " " + w.str("connected")
	})
	s.lab(t, u, append([]string{"run", "worker-install", "--builtin", "--server", "vm-3", "--follow"}, e2e...)...)
	var id string
	waitFor(t, 2*time.Minute, "vm-3's new worker connected", func() (bool, string) {
		for _, w := range s.labObj(t, u, append([]string{"worker", "list"}, e2e...)...).items() {
			if w.str("server_name") == "vm-3" && w.str("status") == "active" && w.str("connected") == "true" {
				id = w.str("id")
				return true, ""
			}
		}
		return false, "none"
	})
	s.setID("worker", "vm-3", id)
}

// labctlConfig is labctl's file of contexts, as far as the seed reads it.
type labctlConfig struct {
	Current  string                     `json:"current,omitempty"`
	Contexts map[string]json.RawMessage `json:"contexts"`
}

// seedContexts gives the client's own HOME, /home/lab, a context for each
// user, named after them, from the context that their HOME has, and the
// context maintainer-token, a personal access token of the maintainer's,
// limited to e2e. The admin's is the current one.
func (s *suite) seedContexts(t *testing.T) {
	t.Helper()
	const home, path = "/home/lab", "/home/lab/.config/labctl/config.json"
	lab := &user{Name: "lab"}
	readConfig := func(p string) labctlConfig {
		t.Helper()
		c := labctlConfig{Contexts: map[string]json.RawMessage{}}
		out, _, code := s.shCode(t, "client", "cat", p)
		if code == 0 {
			if err := json.Unmarshal([]byte(out), &c); err != nil {
				t.Fatalf("%s: %v", p, err)
			}
		}
		return c
	}
	cfg := readConfig(path)
	names := []string{"admin"}
	for _, lu := range labUsers {
		names = append(names, lu.name)
	}
	for _, name := range names {
		own := readConfig("/home/" + name + "/.config/labctl/config.json")
		c, ok := own.Contexts[own.Current]
		if !ok {
			t.Fatalf("%s's labctl has no current context", name)
		}
		cfg.Contexts[name] = c
	}
	cfg.Current = "admin"
	b, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	s.shIn(t, "client", b, "sh", "-c", "umask 077 && mkdir -p "+home+"/.config/labctl && cat > "+path)

	if s.labPoll(t, lab, "auth", "status", "--context", "maintainer-token").exit == 0 {
		return
	}
	maintainer := s.user(t, "maintainer")
	if find(s.labObj(t, maintainer, "token", "list").items(), "name", "lab-seed") != nil {
		s.lab(t, maintainer, "token", "revoke", "lab-seed")
	}
	tok := s.labObj(t, maintainer, "token", "create", "lab-seed", "--preset", "provisioning", "--limit-project", "e2e",
		"--expires-in", "365d")
	s.run(t, call{user: lab, args: []string{"login", masterURL, "--token-file", "-", "--context", "maintainer-token"},
		stdin: []byte(tok.str("token") + "\n")})
	s.lab(t, lab, "context", "use", "admin")
}

// seedKubernetes forms the project e2e-k8s, as area 25 leaves it: k3s on
// vm-5, its control plane, and vm-6, with the lab's key, and the namespace
// shop.
func (s *suite) seedKubernetes(t *testing.T, admin *user, key []byte) {
	t.Helper()
	s.seedProject(t, admin, "e2e-k8s", "--cluster-type", "kubernetes")
	s.seedKey(t, admin, "e2e-k8s", key)
	s.seedServers(t, admin, "e2e-k8s", map[int]string{5: "manager", 6: "worker"}, " of e2e-k8s")
	s.seedWorkers(t, admin, "e2e-k8s", "k3s-cluster", "vm-5", "vm-6")
	if s.labPoll(t, admin, "namespace", "get", "shop", "--project", "e2e-k8s").exit != 0 {
		s.labObj(t, admin, "namespace", "create", "shop", "--description", "The shop", "--project", "e2e-k8s")
	}
	s.setID("namespace", "shop", s.labObj(t, admin, "namespace", "get", "shop", "--project", "e2e-k8s").str("id"))
}
