//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

// principal is who runs the matrix's actions: a user, with the role under
// test, or none for a user without a binding in e2e (or without a platform
// role).
type principal struct {
	name string
	user *user
	role string
}

// matrix runs the permission matrix's actions, with the placeholders that
// the earlier areas give them.
type matrix struct {
	s     *suite
	f     rbacFiles
	admin *user
	vars  map[string]string
}

// expand replaces the placeholders of args.
func (m *matrix) expand(t *testing.T, args []string, vars map[string]string) []string {
	t.Helper()
	out := make([]string, len(args))
	for i, a := range args {
		a = regexp.MustCompile(`\{[A-Za-z0-9_]+\}`).ReplaceAllStringFunc(a, func(ph string) string {
			v, ok := vars[strings.Trim(ph, "{}")]
			if !ok {
				t.Fatalf("permissions.yaml: the placeholder %s has no value", ph)
			}
			return v
		})
		out[i] = a
	}
	return out
}

// admin runs a command of permissions.yaml as the admin, which must exit
// with its exit code, and saves the fields that it names.
func (m *matrix) adminRun(t *testing.T, c command, vars map[string]string, project string) {
	t.Helper()
	args := m.expand(t, c.Labctl, vars)
	if project != "" {
		args = withProject(args, project)
	}
	if len(c.Save) > 0 {
		args = append(args, "-o", "json")
	}
	var stdin []byte
	if c.Stdin != "" {
		stdin = []byte(c.Stdin + "\n")
	}
	res := m.s.run(t, call{user: m.admin, args: args, stdin: stdin, want: c.Exit})
	for name, field := range c.Save {
		vars[name] = res.obj(t).str(field)
	}
}

// check runs a permission's action as the principal, and fails t, naming the
// role, the permission and the action, unless it ends as roles.yaml and
// permissions.yaml expect.
func (m *matrix) check(t *testing.T, perm string, spec permissionSpec, p principal) {
	t.Helper()
	s := m.s
	vars := map[string]string{}
	for k, v := range m.vars {
		vars[k] = v
	}
	vars["principal"] = p.name
	vars["PRINCIPAL"] = strings.ToUpper(strings.ReplaceAll(p.name, "-", "_"))
	project := ""
	if spec.Scope == "project" {
		project = vars["project"]
	}

	holds := p.role != "" && m.f.holds(p.role, perm)
	for _, n := range spec.Needs {
		holds = holds && m.f.holds(p.role, n)
	}
	code := "permission_denied"
	switch {
	case spec.Scope == "project" && p.role == "":
		code = "project_not_found"
	case !holds:
		for other, c := range spec.RefusedBy {
			if p.role != "" && m.f.holds(p.role, other) {
				code = c
			}
		}
	}
	role := p.role
	if role == "" {
		role = "no role"
	}
	what := fmt.Sprintf("%s (%s) and %s", p.name, role, perm)

	// The hooks' and the setup's preparations.
	var after func(refused bool)
	switch spec.Hook {
	case "":
	case "throwaway-project":
		o := s.labObj(t, m.admin, "project", "create", "matrix-"+p.name)
		vars["project"], project = o.str("id"), o.str("id")
		if p.role != "" {
			s.lab(t, m.admin, "member", "set", p.user.ID, "--role", p.role, "--project", project)
		}
	case "kubernetes":
		// e2e-k8s, whose workers reach its cluster (K8S-04).
		vars["project"], project = vars["project_k8s"], vars["project_k8s"]
		if p.role != "" {
			s.lab(t, m.admin, "member", "set", p.user.ID, "--role", p.role, "--project", project)
			after = func(bool) { s.lab(t, m.admin, "member", "remove", p.user.ID, "--project", project) }
		}
	case "vm-4":
		s.lab(t, m.admin, "server", "delete", vars["vm4"], "--project", vars["project_b"])
		after = func(bool) {
			o := s.labObj(t, m.admin, "server", "create", "vm-4", "--address", vars["vm4_address"], "--ssh-user", "root",
				"--ssh-key", "e2e-b", "--expected-host-key-fingerprint", s.hostKeyFingerprint(t, 4), "--project", vars["project_b"])
			vars["vm4"], m.vars["vm4"] = o.str("id"), o.str("id")
			s.setID("server", "vm-4", o.str("id"))
		}
	case "slow-deployment":
		stack := "matrix-slow-" + p.name
		s.labObj(t, m.admin, "stack", "apply", "-f", stacksDir+"gamma/compose.yaml", "--stack", stack, "--project", project)
		vars["deployment"] = s.labObj(t, m.admin, "deploy", stack, "--project", project).str("id")
		after = func(refused bool) {
			if refused {
				s.labObj(t, m.admin, "deployment", "cancel", vars["deployment"], "--project", project)
			}
			s.lab2(t, m.admin, 2, "deployment", "output", vars["deployment"], "--follow", "--project", project)
			s.waitNoStackDeploy(t)
			s.lab2(t, m.admin, 0, "stack", "undeploy", stack, "--confirm", stack, "--follow", "--project", project)
			s.lab(t, m.admin, "stack", "delete", stack, "--project", project)
		}
	case "admin-session":
		b := s.start(t, call{user: m.admin, args: []string{"exec", "beta_ticker", "--project", project, "--", "sleep", "300"}, want: 3}, false)
		waitFor(t, time.Minute, "the admin's container session", func() (bool, string) {
			for _, it := range s.labObj(t, m.admin, "container-session", "list", "--status", "active", "--project", project).items() {
				if it.str("program") == "sleep" && it.str("user_id") == m.admin.ID {
					vars["session"] = it.str("id")
					return true, ""
				}
			}
			return false, "none"
		})
		after = func(refused bool) {
			if refused {
				s.lab(t, m.admin, "container-session", "end", vars["session"], "--project", project)
			}
			b.wait(t, time.Minute)
		}
	default:
		t.Fatalf("permissions.yaml: %s: the hook %q", perm, spec.Hook)
	}
	for _, c := range spec.Setup {
		m.adminRun(t, c, vars, project)
	}

	// The action.
	refused := !holds
	if spec.Web != "" {
		want := http.StatusOK
		if !holds {
			want = http.StatusForbidden
		}
		if got := s.webPage(t, p.user, spec.Web); got != want {
			t.Fatalf("%s: GET %s: got %d, want %d", what, spec.Web, got, want)
		}
	} else {
		args := m.expand(t, spec.Labctl, vars)
		if spec.Scope == "project" {
			args = withProject(args, project)
		}
		var stdin []byte
		if spec.Stdin != "" {
			stdin = []byte(spec.Stdin + "\n")
		}
		c := call{user: p.user, args: args, stdin: stdin, want: spec.Exit, what: "the matrix: " + what + ", whose action is "}
		if !holds {
			c.want, c.code = 3, code
		}
		s.run(t, c)
	}
	list := spec.AfterSuccess
	if refused {
		list = spec.AfterRefusal
	}
	for _, c := range list {
		m.adminRun(t, c, vars, project)
	}
	if after != nil {
		after(refused)
	}
}

// checkAll checks the permission's action, then each of its also, of its
// scope.
func (m *matrix) checkAll(t *testing.T, perm string, spec permissionSpec, p principal) {
	t.Helper()
	m.check(t, perm, spec, p)
	for _, a := range spec.Also {
		a.Scope = spec.Scope
		m.check(t, perm, a, p)
	}
}

// withProject adds --project to labctl's arguments, before the command's of
// exec, which follow --.
func withProject(args []string, project string) []string {
	i := slices.Index(args, "--")
	if i < 0 {
		i = len(args)
	}
	return slices.Concat(args[:i], []string{"--project", project}, args[i:])
}

// webPage gets a page of the web UI with the user's session, as a browser
// does, and returns its status.
func (s *suite) webPage(t *testing.T, u *user, path string) int {
	t.Helper()
	status, _ := s.webGet(t, u, path)
	return status
}

// webBody gets a page of the web UI as webPage does, and returns its HTML,
// which must come with a 200.
func (s *suite) webBody(t *testing.T, u *user, path string) string {
	t.Helper()
	status, body := s.webGet(t, u, path)
	if status != http.StatusOK {
		t.Fatalf("GET %s as %s: %d, want 200", path, u.Name, status)
	}
	return body
}

// webPost posts a form of the web UI with the user's session, as a browser
// without the page's scripts does, and returns its status and the
// redirect's location. A client that sends neither Origin nor
// Sec-Fetch-Site isn't a browser, so the UI's cross-origin protection
// lets it through.
func (s *suite) webPost(t *testing.T, u *user, path string, form url.Values) (int, string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, masterURL+path, strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(&http.Cookie{Name: "__Host-session", Value: u.Token}) //nolint:gosec // G124: not a cookie that's set.
	c := *s.http
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	res, err := c.Do(req)
	if err != nil {
		t.Fatalf("POST %s: %v", path, err)
	}
	_ = res.Body.Close()
	s.rec.write(s.rec.api, apiRecord{Step: s.step, User: u.Name, Method: http.MethodPost, Path: path, Status: res.StatusCode, At: time.Now().UTC(), OK: true})
	return res.StatusCode, res.Header.Get("Location")
}

// webGet gets a page of the web UI with the user's session, as a browser
// does, and returns its status and its body.
func (s *suite) webGet(t *testing.T, u *user, path string) (int, string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, masterURL+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	// A request's cookie: the attributes are a response's. The dev lab's
	// master, on http, names it without the prefix, which only Secure
	// cookies take (P25).
	req.AddCookie(&http.Cookie{Name: "__Host-session", Value: u.Token}) //nolint:gosec // G124: not a cookie that's set.
	req.AddCookie(&http.Cookie{Name: "session", Value: u.Token})        //nolint:gosec // G124: not a cookie that's set.
	c := *s.http
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	res, err := c.Do(req)
	if err != nil {
		t.Fatalf("GET %s: %v", path, err)
	}
	body, err := io.ReadAll(io.LimitReader(res.Body, 8<<20))
	_ = res.Body.Close()
	if err != nil {
		t.Fatalf("GET %s: the body: %v", path, err)
	}
	s.rec.write(s.rec.api, apiRecord{Step: s.step, User: u.Name, Method: http.MethodGet, Path: path, Status: res.StatusCode, At: time.Now().UTC(), OK: true})
	return res.StatusCode, string(body)
}

// areaPermissions: DESIGN §7, end to end, against testdata/roles.yaml and
// testdata/permissions.yaml.
func areaPermissions(t *testing.T, s *suite) {
	f := loadRBACFiles(t)
	admin := s.user(t, "admin")
	maintainer := s.user(t, "maintainer")
	operator := s.user(t, "operator")
	viewer := s.user(t, "viewer")
	auditor := s.user(t, "auditor")
	maintainerB := s.user(t, "maintainer-b")
	throwaway := s.user(t, "throwaway")

	// The catalog is exactly what permissions.yaml maps, scope by scope.
	catalog := s.labObj(t, admin, "role", "permissions").items()
	byScope := map[string][]string{}
	for _, p := range catalog {
		name := p.str("name")
		spec, ok := f.Permissions[name]
		switch {
		case !ok:
			t.Errorf("the catalog has %s, which testdata/permissions.yaml doesn't map", name)
		case spec.Scope != p.str("scope"):
			t.Errorf("%s is a %s permission, which testdata/permissions.yaml maps as %s", name, p.str("scope"), spec.Scope)
		}
		byScope[p.str("scope")] = append(byScope[p.str("scope")], name)
	}
	for name := range f.Permissions {
		if find(catalog, "name", name) == nil {
			t.Errorf("testdata/permissions.yaml maps %s, which the catalog doesn't have", name)
		}
	}
	if t.Failed() {
		t.FailNow()
	}

	m := &matrix{s: s, f: f, admin: admin, vars: map[string]string{
		"project":        s.id(t, "project", "e2e"),
		"project_b":      s.id(t, "project", "e2e-b"),
		"project_k8s":    s.id(t, "project", "e2e-k8s"),
		"auditor_id":     auditor.ID,
		"viewer_id":      viewer.ID,
		"e2e_key":        s.id(t, "ssh-key", "e2e"),
		"vm1":            s.id(t, "server", "vm-1"),
		"vm1_address":    s.vmAddress(t, 1),
		"vm4":            s.id(t, "server", "vm-4"),
		"vm4_address":    s.vmAddress(t, 4),
		"registry":       s.id(t, "registry", "lab"),
		"revoked_worker": s.id(t, "worker", "vm-3 revoked"),
		"ticker_pod":     tickerPod(t, s),
	}}

	// The project roles, each as the user who holds it in e2e: the auditor
	// holds owner for its row. maintainer-b has no binding in e2e.
	projectPerms := f.scopePermissions("project")
	for _, p := range []principal{
		{"owner", auditor, "owner"}, {"maintainer", maintainer, "maintainer"}, {"operator", operator, "operator"},
		{"viewer", viewer, "viewer"}, {"e2e-reader", auditor, "e2e-reader"}, {"outsider", maintainerB, ""},
	} {
		role := "e2e-reader"
		if p.name == "owner" {
			role = "owner"
		}
		s.lab(t, admin, "member", "set", auditor.ID, "--role", role)
		for _, perm := range projectPerms {
			m.checkAll(t, perm, f.Permissions[perm], p)
		}
	}
	mustEqual(t, "the auditor's roles after the matrix", roleNames(find(s.labObj(t, admin, "member", "list").items(), "email", auditor.Email)), `["e2e-reader"]`)

	// The platform roles: the admin, a project-creator, and a user without
	// a platform role.
	for _, p := range []principal{{"admin", admin, "admin"}, {"creator", operator, "project-creator"}, {"nobody", viewer, ""}} {
		for _, perm := range f.scopePermissions("platform") {
			m.checkAll(t, perm, f.Permissions[perm], p)
		}
	}

	// Each role holds exactly what roles.yaml says; owner and admin every
	// permission of their scope. After the matrix, which names the role, the
	// permission and the action that differ.
	for name, r := range f.Roles {
		got := s.labObj(t, admin, "role", "get", name)
		mustEqual(t, "role get "+name+": the scope", got.str("scope"), r.Scope)
		want := f.permissionsOf(name)
		if r.all {
			want = sorted(byScope[r.Scope])
		}
		mustEqual(t, "role get "+name+": the permissions, as testdata/roles.yaml has them", strings.Join(sorted(got.strs("permissions")), " "), strings.Join(want, " "))
	}

	// The admin sees every project, and acts as owner without a binding;
	// the project-creator owns what they create.
	projects := s.labObj(t, admin, "project", "list").items()
	mustEqual(t, "the admin's projects", strings.Join(names(projects, "name"), " "), "e2e e2e-b e2e-k8s e2e-operator")
	members := s.labObj(t, admin, "member", "list", "--project", "e2e-operator").items()
	if find(members, "email", admin.Email) != nil {
		t.Fatal("the admin has a binding in e2e-operator")
	}
	mustEqual(t, "the creator's role in e2e-operator", roleNames(find(members, "email", operator.Email)), `["owner"]`)
	p := s.labObj(t, admin, "project", "update", "e2e-operator", "--description", "The operator's")
	mustEqual(t, "the admin, as owner, updates e2e-operator", p.str("description"), "The operator's")
	mustEqual(t, "the admin's permissions in e2e-operator", strings.Join(sorted(s.labObj(t, admin, "auth", "status", "--project", "e2e-operator").strs("permissions.project.permissions")), " "),
		strings.Join(sorted(byScope["project"]), " "))

	// Escalation: granting a role takes every permission that it holds.
	s.lab(t, admin, "role", "create", "e2e-members", "--scope", "project", "--permission", "project.read", "--permission", "members.manage", "--permission", "members.read")
	s.lab(t, admin, "member", "set", throwaway.ID, "--role", "e2e-members", "--project", "e2e")
	s.labRefused(t, throwaway, "escalation_denied", "member", "set", viewer.ID, "--role", "maintainer", "--project", "e2e")
	withMaintainer := []string{"role", "replace", "e2e-members", "--name", "e2e-members"}
	for _, perm := range append(f.permissionsOf("maintainer"), "members.manage") {
		withMaintainer = append(withMaintainer, "--permission", perm)
	}
	s.lab(t, admin, withMaintainer...)
	s.lab(t, throwaway, "member", "set", viewer.ID, "--role", "maintainer", "--project", "e2e")
	s.lab(t, throwaway, "member", "set", viewer.ID, "--role", "viewer", "--project", "e2e")
	s.lab(t, admin, "member", "remove", throwaway.ID, "--project", "e2e")
	s.lab(t, admin, "role", "delete", "e2e-members")

	// An invite that grants more than the inviter holds.
	s.lab(t, admin, "role", "create", "e2e-inviter", "--scope", "platform", "--permission", "users.invite")
	s.lab(t, admin, "user", "set-roles", throwaway.ID, "--role", "e2e-inviter")
	s.labRefused(t, throwaway, "escalation_denied", "invite", "create", "escalated@example.test", "--grant", "project-creator")
	s.labRefused(t, throwaway, "escalation_denied", "invite", "create", "escalated@example.test", "--grant", "admin")

	// Only an admin changes, disables or removes an admin.
	s.lab(t, admin, "role", "replace", "e2e-inviter", "--name", "e2e-inviter", "--permission", "users.invite", "--permission", "users.read", "--permission", "users.manage")
	s.labRefused(t, throwaway, "escalation_denied", "user", "disable", admin.ID)
	s.labRefused(t, throwaway, "escalation_denied", "user", "update", admin.ID, "--display-name", "Not the admin")
	s.labRefused(t, throwaway, "escalation_denied", "user", "remove", admin.ID)
	// labctl can't take a user's last platform role away (user set-roles
	// requires --role): the harness calls the API, and the PR lists the gap.
	s.api(t, apiCall{user: admin, method: http.MethodPut, path: "/api/v1/users/" + throwaway.ID + "/platform-roles",
		body: map[string]any{"role_ids": []string{}}, want: http.StatusOK})
	s.lab(t, admin, "role", "delete", "e2e-inviter")

	// The protected roles. The only active admin is the last: they can't
	// demote, disable or remove themselves. (Both rules forbid the last
	// two, and the master answers last_admin.)
	s.labRefused(t, admin, "last_admin", "user", "set-roles", admin.ID, "--role", "project-creator")
	s.labRefused(t, admin, "last_admin", "user", "disable", admin.ID)
	s.labRefused(t, admin, "last_admin", "user", "remove", admin.ID)
	// With a second admin, neither is the last, and still no user disables
	// or removes themselves.
	s.lab(t, admin, "user", "set-roles", throwaway.ID, "--role", "admin")
	s.labRefused(t, throwaway, "cannot_modify_self", "user", "disable", throwaway.ID)
	s.labRefused(t, throwaway, "cannot_modify_self", "user", "remove", throwaway.ID)
	s.labRefused(t, admin, "cannot_modify_self", "user", "disable", admin.ID)
	s.api(t, apiCall{user: admin, method: http.MethodPut, path: "/api/v1/users/" + throwaway.ID + "/platform-roles",
		body: map[string]any{"role_ids": []string{}}, want: http.StatusOK})
	s.labRefused(t, admin, "last_owner", "member", "remove", operator.ID, "--project", "e2e-operator")

	// Freshness: a permission taken away is refused at the next command,
	// and given back, works at the next one.
	s.lab(t, auditor, "logs", "beta_ticker", "--tail", "1")
	s.lab(t, admin, "member", "set", auditor.ID, "--role", "viewer")
	s.labRefused(t, auditor, "permission_denied", "logs", "beta_ticker", "--tail", "1")
	s.lab(t, admin, "member", "set", auditor.ID, "--role", "e2e-reader")
	s.lab(t, auditor, "logs", "beta_ticker", "--tail", "1")

	// Events: without deployments.read, no deployment events; granted it,
	// the next ones, on the same stream.
	s.lab(t, admin, "role", "create", "e2e-blind", "--scope", "project", "--permission", "project.read", "--permission", "logs.read")
	s.lab(t, admin, "member", "set", auditor.ID, "--role", "e2e-blind")
	blind := s.startStream(t, call{user: auditor, args: []string{"events", "--type", "deployment", "-o", "json", "--debug"}, want: 130}, "/api/v1/events")
	seeing := s.startStream(t, call{user: operator, args: []string{"events", "--type", "deployment", "-o", "json", "--debug"}, want: 130}, "/api/v1/events")
	first := s.labObj(t, operator, "deploy", "beta").str("id")
	waitEvent(t, seeing, first, "succeeded")
	s.lab(t, admin, "member", "set", auditor.ID, "--role", "e2e-reader")
	second := s.labObj(t, operator, "deploy", "beta").str("id")
	waitEvent(t, seeing, second, "succeeded")
	// A stream's events come in order: what the auditor got before the
	// second deployment's end is all that they got of the first's.
	for _, line := range waitEvent(t, blind, second, "succeeded") {
		if strings.Contains(line, first) {
			t.Fatalf("a user without deployments.read got the deployment's event: %s", line)
		}
	}
	for _, b := range []*background{blind, seeing} {
		b.interrupt()
		b.wait(t, 30*time.Second)
	}
	s.lab(t, admin, "role", "delete", "e2e-blind")

	// A seeded role is editable: every operator holds what it gains at
	// their next command. Put back, roles.yaml holds again.
	s.labRefused(t, operator, "permission_denied", "stack", "update", "alpha", "--description", "The suite's first stack")
	gain := []string{"role", "replace", "operator", "--name", "operator", "--description", s.labObj(t, admin, "role", "get", "operator").str("description")}
	back := slices.Clone(gain)
	for _, perm := range f.permissionsOf("operator") {
		gain = append(gain, "--permission", perm)
		back = append(back, "--permission", perm)
	}
	s.lab(t, admin, append(gain, "--permission", "stacks.update")...)
	s.lab(t, operator, "stack", "update", "alpha", "--description", "The suite's first stack")
	s.lab(t, admin, back...)
	s.labRefused(t, operator, "permission_denied", "stack", "update", "alpha", "--description", "The suite's first stack")
	mustEqual(t, "the operator role, put back", strings.Join(sorted(s.labObj(t, admin, "role", "get", "operator").strs("permissions")), " "),
		strings.Join(f.permissionsOf("operator"), " "))

	applyDeploy(t, s, admin, throwaway)
	restoreDeploy(t, s, admin, throwaway)

	// Audited denials: the viewer's refused deploy, of a sensitive
	// permission, is a denial in e2e's audit log.
	s.labRefused(t, viewer, "permission_denied", "deploy", "alpha")
	events := s.labObj(t, admin, "audit", "list", "--action", "authz.denied", "--actor", viewer.ID).items()
	var denied obj
	for _, e := range events {
		if strings.Contains(fmt.Sprint(e.get("details")), "deployments.create") {
			denied = e
		}
	}
	if denied == nil {
		b, _ := json.Marshal(events)
		t.Fatalf("e2e's audit log has no denial of the viewer's deploy: %s", b)
	}
	mustEqual(t, "the denial's outcome", denied.str("outcome"), "denied")
}

// applyDeploy: apply --deploy saves the revision and its deployment
// together, or neither (#244). A role that may save a stack's revisions,
// but not deploy, is refused with the permission that it lacks; one that
// may deploy too, but not cancel, while another deployment of the stack
// runs, which it may not replace (DEP-10), with deployment_in_progress.
// Neither saves a revision.
func applyDeploy(t *testing.T, s *suite, admin, u *user) {
	t.Helper()
	e2e := []string{"--project", "e2e"}
	saver := []string{"--scope", "project", "--permission", "project.read", "--permission", "stacks.read", "--permission", "stacks.update",
		"--permission", "deployments.read"}
	revisions := func(stack string) int {
		t.Helper()
		return len(s.labObj(t, admin, append([]string{"revision", "list", stack}, e2e...)...).items())
	}
	apply := func(stack string, extra ...string) []string {
		return slices.Concat([]string{"stack", "apply", "-f", stacksDir + "alpha-v2/compose.yaml", "--stack", stack, "--deploy"}, extra, e2e)
	}
	s.lab(t, admin, append([]string{"role", "create", "e2e-saver"}, saver...)...)
	s.lab(t, admin, append([]string{"member", "set", u.ID, "--role", "e2e-saver"}, e2e...)...)
	before := revisions("alpha")
	s.labRefused(t, u, "permission_denied", apply("alpha")...)
	mustEqual(t, "alpha's revisions after an apply --deploy without deployments.create", revisions("alpha"), before)

	// gamma turns healthy only after 120 s: its deploy runs meanwhile.
	s.lab(t, admin, slices.Concat([]string{"role", "replace", "e2e-saver", "--name", "e2e-saver"}, saver[2:],
		[]string{"--permission", "deployments.create"})...)
	s.labObj(t, admin, append([]string{"stack", "apply", "-f", stacksDir + "gamma/compose.yaml", "--stack", "e2e-slow"}, e2e...)...)
	slow := s.labObj(t, admin, append([]string{"deploy", "e2e-slow"}, e2e...)...).str("id")
	s.run(t, call{user: u, args: apply("e2e-slow", "--timeout", "90s"), want: 3, code: "deployment_in_progress"})
	mustEqual(t, "e2e-slow's revisions after an apply --deploy during its deployment", revisions("e2e-slow"), 1)

	s.labObj(t, admin, append([]string{"deployment", "cancel", slow}, e2e...)...)
	s.lab2(t, admin, 2, append([]string{"deployment", "output", slow, "--follow"}, e2e...)...)
	s.waitNoStackDeploy(t)
	s.lab2(t, admin, 0, append([]string{"stack", "undeploy", "e2e-slow", "--confirm", "e2e-slow", "--follow"}, e2e...)...)
	s.lab(t, admin, append([]string{"stack", "delete", "e2e-slow"}, e2e...)...)
	s.lab(t, admin, append([]string{"member", "remove", u.ID}, e2e...)...)
	s.lab(t, admin, "role", "delete", "e2e-saver")
}

// restoreDeploy: a resource's revision restore --deploy saves the revision
// and its deployment together, or neither (#253), as a stack's does. A role
// that may restore a resource's revisions, but not deploy, is refused with
// the permission that it lacks, and saves no revision; without --deploy, its
// restore is saved.
func restoreDeploy(t *testing.T, s *suite, admin, u *user) {
	t.Helper()
	k8s := []string{"--project", "e2e-k8s"}
	revisions := func() int {
		t.Helper()
		return len(s.labObj(t, admin, append([]string{"revision", "list", "e2e-restore"}, k8s...)...).items())
	}
	for _, v := range []string{"1", "2"} {
		s.run(t, call{user: admin, args: append([]string{"resource", "apply", "-f", "-", "--resource", "e2e-restore"}, k8s...),
			stdin: []byte("apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: e2e-restore\n  namespace: shop\ndata:\n  version: \"" + v + "\"\n")})
	}
	s.lab(t, admin, "role", "create", "e2e-restorer", "--scope", "project", "--permission", "project.read", "--permission", "resources.read",
		"--permission", "resources.update", "--permission", "deployments.read")
	s.lab(t, admin, append([]string{"member", "set", u.ID, "--role", "e2e-restorer"}, k8s...)...)
	s.labRefused(t, u, "permission_denied", append([]string{"revision", "restore", "e2e-restore", "1", "--deploy"}, k8s...)...)
	mustEqual(t, "e2e-restore's revisions after a restore --deploy without deployments.create", revisions(), 2)
	restored := s.labObj(t, u, append([]string{"revision", "restore", "e2e-restore", "1"}, k8s...)...)
	mustEqual(t, "revision restore e2e-restore 1, without --deploy: its number", restored.str("number"), "3")

	s.lab(t, admin, append([]string{"resource", "delete", "e2e-restore"}, k8s...)...)
	s.lab(t, admin, append([]string{"member", "remove", u.ID}, k8s...)...)
	s.lab(t, admin, "role", "delete", "e2e-restorer")
}

// waitEvent waits for a deployment's event with the status on a stream of
// labctl events -o json, and returns the lines that came before it.
func waitEvent(t *testing.T, b *background, deployment, status string) []string {
	t.Helper()
	deadline := time.After(2 * time.Minute)
	var before []string
	for {
		select {
		case line, ok := <-b.lines:
			if !ok {
				t.Fatalf("labctl events ended: %s", b.stderr())
			}
			var e struct {
				Data obj `json:"data"`
			}
			if json.Unmarshal([]byte(line), &e) == nil && e.Data.str("resource.id") == deployment && e.Data.str("resource.status") == status {
				return before
			}
			before = append(before, line)
		case <-deadline:
			t.Fatalf("no event of the deployment %s %s within 2 minutes", deployment, status)
		}
	}
}
