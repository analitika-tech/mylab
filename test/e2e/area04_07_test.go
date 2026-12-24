//go:build e2e

package e2e

import (
	"net/http"
	"slices"
	"strings"
	"testing"
)

// areaProjects: projects, and the context's default one.
func areaProjects(t *testing.T, s *suite) {
	admin := s.user(t, "admin")

	for _, name := range []string{"e2e", "e2e-b"} {
		p := s.labObj(t, admin, "project", "create", name, "--description", "The end-to-end suite's project "+name)
		mustEqual(t, "project create "+name, p.str("name"), name)
		mustEqual(t, "project create "+name+": its cluster type", p.str("cluster_type"), "swarm")
		s.setID("project", name, p.str("id"))
	}
	list := s.labObj(t, admin, "project", "list").items()
	mustEqual(t, "project list", strings.Join(names(list, "name"), " "), "e2e e2e-b")
	p := s.labObj(t, admin, "project", "get", "e2e")
	mustEqual(t, "project get e2e", p.str("id"), s.id(t, "project", "e2e"))
	p = s.labObj(t, admin, "project", "get", s.id(t, "project", "e2e-b"))
	mustEqual(t, "project get by ID", p.str("name"), "e2e-b")
	p = s.labObj(t, admin, "project", "update", "e2e", "--description", "The cluster of vm-1 to vm-3")
	mustEqual(t, "project update", p.str("description"), "The cluster of vm-1 to vm-3")
	mustEqual(t, "project use", s.lab(t, admin, "project", "use", "e2e"), "The default project of "+masterHost+" is e2e.\n")
	mustEqual(t, "the context's default project", s.labObj(t, admin, "project", "get", "e2e").str("description"), "The cluster of vm-1 to vm-3")

	// Refusals. A role's are area 6's, once there are users: here, the
	// project's own rules.
	s.labRefused(t, admin, "confirmation_mismatch", "project", "delete", "e2e-b", "--confirm", "e2e")

	s.kubernetesProject(t)
}

// kubernetesProject: a Kubernetes project (K8S-01), e2e-k8s, whose cluster
// K8S-02 forms, and which has no stacks, services or tasks. Area 27 creates
// a connected one (K8S-11).
func (s *suite) kubernetesProject(t *testing.T) {
	t.Helper()
	admin := s.user(t, "admin")
	p := s.labObj(t, admin, "project", "create", "e2e-k8s", "--cluster-type", "kubernetes",
		"--description", "The end-to-end suite's Kubernetes project")
	mustEqual(t, "project create e2e-k8s: its cluster type", p.str("cluster_type"), "kubernetes")
	mustEqual(t, "project create e2e-k8s: its cluster's source", p.str("cluster_source"), "formed")
	s.setID("project", "e2e-k8s", p.str("id"))
	mustContain(t, "project get e2e-k8s", s.lab(t, admin, "project", "get", "e2e-k8s"), "kubernetes")
	s.labRefused(t, admin, "validation_failed", "project", "create", "e2e-ext", "--cluster-source", "connected")
	s.labRefused(t, admin, "cluster_type_unsupported", "project", "create", "e2e-ext", "--cluster-type", "nomad")

	// The Swarm endpoints refuse it, and its cluster has no worker yet
	// (K8S-07 reads it).
	for _, args := range [][]string{
		{"stack", "list"}, {"stack", "apply", "-f", stacksDir + "alpha/compose.yaml"}, {"service", "list"},
		{"cluster", "stacks"},
	} {
		r := s.labRefused(t, admin, "cluster_type_mismatch", append(args, "--project", "e2e-k8s")...)
		mustContain(t, "labctl "+strings.Join(args, " ")+" in e2e-k8s", r.stderr, "is kubernetes")
	}
	r := s.labRefused(t, admin, "cluster_unavailable", "cluster", "get", "--project", "e2e-k8s")
	mustContain(t, "labctl cluster get in e2e-k8s", r.stderr, "no worker of the project is connected with Kubernetes credentials")
	s.labRefused(t, admin, "cluster_unavailable", "node", "list", "--project", "e2e-k8s")
	// The built-in that forms a Swarm is for Swarm projects.
	s.labRefused(t, admin, "builtin_cluster_type_mismatch", "run", "swarm-cluster", "--builtin", "--project", "e2e-k8s")
}

// The default project roles and their permissions are testdata/roles.yaml's,
// which area 18 checks whole.

// areaRoles: the catalog, the built-in roles, and a custom one.
func areaRoles(t *testing.T, s *suite) {
	admin := s.user(t, "admin")
	files := loadRBACFiles(t)

	catalog := s.labObj(t, admin, "role", "permissions").items()
	var got []string
	for _, p := range catalog {
		got = append(got, p.str("name"))
	}
	slices.Sort(got)
	mustEqual(t, "role permissions: the catalog, as testdata/permissions.yaml maps it", strings.Join(got, " "), strings.Join(files.permissionNames(), " "))

	roles := s.labObj(t, admin, "role", "list").items()
	for _, name := range []string{"admin", "project-creator", "owner", "maintainer", "operator", "viewer"} {
		r := find(roles, "name", name)
		if r == nil {
			t.Fatalf("role list has no %s: %v", name, names(roles, "name"))
		}
		s.setID("role", name, r.str("id"))
	}

	r := s.labObj(t, admin, "role", "create", "e2e-reader", "--scope", "project", "--description", "Reads the stacks and their deployments",
		"--permission", "project.read", "--permission", "stacks.read", "--permission", "deployments.read",
		"--permission", "monitoring.read", "--permission", "logs.read")
	s.setID("role", "e2e-reader", r.str("id"))
	mustEqual(t, "role create: the kind", r.str("kind"), "custom")
	r = s.labObj(t, admin, "role", "get", "e2e-reader")
	mustEqual(t, "role get e2e-reader", strings.Join(sorted(r.strs("permissions")), " "),
		"deployments.read logs.read monitoring.read project.read stacks.read")
	r = s.labObj(t, admin, "role", "replace", "e2e-reader", "--name", "e2e-reader", "--description", "Reads the stacks, their deployments and the audit log",
		"--permission", "project.read", "--permission", "stacks.read", "--permission", "deployments.read",
		"--permission", "monitoring.read", "--permission", "logs.read", "--permission", "audit.read")
	mustEqual(t, "role replace e2e-reader", strings.Join(sorted(r.strs("permissions")), " "), strings.Join(files.Roles["e2e-reader"].sortedPermissions(), " "))

	// The protected roles, and a role that someone holds.
	s.labRefused(t, admin, "role_immutable", "role", "replace", "owner", "--name", "owner", "--permission", "project.read")
	s.labRefused(t, admin, "role_immutable", "role", "delete", "owner")
	s.lab(t, admin, "member", "set", admin.Email, "--role", "owner", "--role", "e2e-reader")
	s.labRefused(t, admin, "role_in_use", "role", "delete", "e2e-reader")
	s.lab(t, admin, "member", "set", admin.Email, "--role", "owner")
	// A project role must hold project.read.
	s.labRefused(t, admin, "project_read_required", "role", "create", "e2e-blind", "--scope", "project", "--permission", "stacks.read")
}

func sorted(s []string) []string {
	s = slices.Clone(s)
	slices.Sort(s)
	return s
}

// invitee is a user whom area 6 invites, with their grant.
type invitee struct {
	name, grant, displayName string
}

var invitees = []invitee{
	{"maintainer", "e2e=maintainer", "E2E Maintainer"},
	{"operator", "e2e=operator", "E2E Operator"},
	{"viewer", "e2e=viewer", "E2E Viewer"},
	{"auditor", "e2e=e2e-reader", "E2E Auditor"},
	{"maintainer-b", "e2e-b=maintainer", "E2E Maintainer B"},
	{"throwaway", "e2e=viewer", "E2E Throwaway"},
}

// signInWithLink asks for a sign-in link for u, reads it from Mailpit, and
// redeems it, as the user does in the web UI: n is the number of links
// that u got so far, this one included.
func (s *suite) signInWithLink(t *testing.T, u *user, n int) string {
	t.Helper()
	s.api(t, apiCall{method: http.MethodPost, path: "/api/v1/auth/sign-in-links", body: map[string]string{"email": u.Email}, want: http.StatusAccepted})
	token := linkToken(t, s.waitMails(t, u.Email, "Your myLab sign-in link", n), "/sign-in")
	s.secret(u.Name+"'s sign-in link", token)
	o := s.api(t, apiCall{method: http.MethodPost, path: "/api/v1/auth/sign-in-links/redeem", body: map[string]string{"token": token}, want: http.StatusOK}).obj(t)
	mustEqual(t, "the user who signed in with the link", o.str("user.email"), u.Email)
	s.secret(u.Name+"'s session from a sign-in link", o.str("token"))
	return o.str("token")
}

// areaInvites: invites, and the users who accept them.
func areaInvites(t *testing.T, s *suite) {
	admin := s.user(t, "admin")

	ids := map[string]string{}
	for _, in := range invitees {
		email := userEmails[in.name]
		o := s.labObj(t, admin, "invite", "create", email, "--grant", in.grant)
		mustEqual(t, "invite create "+email, o.str("status"), "pending")
		ids[in.name] = o.str("id")
	}
	extra := s.labObj(t, admin, "invite", "create", "extra@example.test", "--grant", "e2e=viewer")
	list := s.labObj(t, admin, "invite", "list").items()
	for _, in := range invitees {
		if find(list, "id", ids[in.name]) == nil {
			t.Fatalf("invite list lacks %s's invite", in.name)
		}
	}

	// Resent, an invite has a second email, whose link alone works.
	s.waitMails(t, userEmails["operator"], "You're invited to myLab", 1)
	first := linkToken(t, s.waitMails(t, userEmails["operator"], "You're invited to myLab", 1), "/accept-invite")
	o := s.labObj(t, admin, "invite", "resend", ids["operator"])
	mustEqual(t, "invite resend: resent_count", o.str("resent_count"), "1")
	second := linkToken(t, s.waitMails(t, userEmails["operator"], "You're invited to myLab", 2), "/accept-invite")
	s.secret("the operator's first invite", first)
	s.api(t, apiCall{method: http.MethodPost, path: "/api/v1/invites/preview", body: map[string]string{"token": first},
		want: http.StatusUnauthorized, code: "invalid_or_expired_invite"})
	if first == second {
		t.Fatal("the resent invite has the first email's token")
	}

	// A revoked invite's link is refused.
	revoked := linkToken(t, s.waitMails(t, "extra@example.test", "You're invited to myLab", 1), "/accept-invite")
	s.secret("the revoked invite", revoked)
	mustEqual(t, "invite revoke", s.lab(t, admin, "invite", "revoke", extra.str("id")), "Invite revoked.\n")
	s.api(t, apiCall{method: http.MethodPost, path: "/api/v1/invites/preview", body: map[string]string{"token": revoked},
		want: http.StatusUnauthorized, code: "invalid_or_expired_invite"})

	// Each user previews and accepts their invite, signs in with a link,
	// and logs labctl in.
	for _, in := range invitees {
		u := &user{Name: in.name, Email: userEmails[in.name]}
		n := 1
		if in.name == "operator" {
			n = 2
		}
		token := linkToken(t, s.waitMails(t, u.Email, "You're invited to myLab", n), "/accept-invite")
		s.secret(in.name+"'s invite", token)
		p := s.api(t, apiCall{method: http.MethodPost, path: "/api/v1/invites/preview", body: map[string]string{"token": token}, want: http.StatusOK}).obj(t)
		mustEqual(t, "the invite's email", p.str("email"), u.Email)
		mustEqual(t, "the inviter", p.str("inviter_display_name"), "E2E Admin Renamed")
		a := s.api(t, apiCall{method: http.MethodPost, path: "/api/v1/invites/accept",
			body: map[string]string{"token": token, "display_name": in.displayName}, want: http.StatusOK}).obj(t)
		u.ID = a.str("user.id")
		mustEqual(t, "the accepted invite's dropped grants", a.str("dropped_grants"), "[]")
		s.secret(in.name+"'s session from the invite", a.str("token"))
		s.st.Users[in.name] = u
		u.Token = s.signInWithLink(t, u, 1)
		s.login(t, u)
		project, _, _ := strings.Cut(in.grant, "=")
		s.lab(t, u, "project", "use", project)
	}
	s.api(t, apiCall{method: http.MethodPost, path: "/api/v1/invites/accept",
		body: map[string]string{"token": second, "display_name": "Again"}, want: http.StatusUnauthorized, code: "invalid_or_expired_invite"})

	// Users.
	users := s.labObj(t, admin, "user", "list").items()
	mustEqual(t, "user list", strings.Join(names(users, "email"), " "),
		strings.Join(sorted([]string{admin.Email, "maintainer@example.test", "operator@example.test", "viewer@example.test",
			"auditor@example.test", "maintainer-b@example.test", "throwaway@example.test"}), " "))
	maintainer := s.user(t, "maintainer")
	u := s.labObj(t, admin, "user", "get", maintainer.Email)
	mustEqual(t, "user get", u.str("id"), maintainer.ID)
	u = s.labObj(t, admin, "user", "update", maintainer.Email, "--display-name", "E2E Maintainer Renamed")
	mustEqual(t, "user update", u.str("display_name"), "E2E Maintainer Renamed")

	// A project creator creates a project, which they own.
	operator := s.user(t, "operator")
	viewer := s.user(t, "viewer")
	s.labRefused(t, operator, "permission_denied", "project", "create", "e2e-operator")
	u = s.labObj(t, admin, "user", "set-roles", operator.Email, "--role", "project-creator")
	mustEqual(t, "user set-roles", nameList(u, "platform_roles"), `["project-creator"]`)
	p := s.labObj(t, operator, "project", "create", "e2e-operator")
	s.setID("project", "e2e-operator", p.str("id"))
	members := s.labObj(t, operator, "member", "list", "--project", "e2e-operator").items()
	mustEqual(t, "the creator's roles in their project", roleNames(find(members, "email", operator.Email)), `["owner"]`)

	// A disabled user's labctl is refused; enabled, they sign in again.
	u = s.labObj(t, admin, "user", "disable", viewer.Email)
	mustEqual(t, "user disable", u.str("status"), "disabled")
	res := s.labExit(t, viewer, 3, "project", "list")
	mustContain(t, "a disabled user's labctl", res.stderr, "your session has ended, or was revoked")
	u = s.labObj(t, admin, "user", "enable", viewer.Email)
	mustEqual(t, "user enable", u.str("status"), "active")
	viewer.Token = s.signInWithLink(t, viewer, 2)
	s.login(t, viewer)

	// Signed out everywhere, a user's sessions end.
	mustEqual(t, "user sign-out", s.lab(t, admin, "user", "sign-out", maintainer.Email), "The user is signed out everywhere.\n")
	s.labExit(t, maintainer, 3, "project", "list")
	s.api(t, apiCall{user: maintainer, method: http.MethodGet, path: "/api/v1/me", want: http.StatusUnauthorized})
	maintainer.Token = s.signInWithLink(t, maintainer, 2)
	s.login(t, maintainer)

	// The refusals of this area's permissions, and of areas 4 and 5's, which
	// ran before there were users without them.
	s.labRefused(t, viewer, "permission_denied", "invite", "create", "nobody@example.test", "--grant", "e2e=viewer")
	s.labRefused(t, viewer, "permission_denied", "invite", "list")
	s.labRefused(t, viewer, "permission_denied", "user", "list")
	s.labRefused(t, maintainer, "permission_denied", "user", "disable", viewer.Email)
	s.labRefused(t, viewer, "permission_denied", "project", "update", "e2e", "--description", "not the viewer's to change")
	s.labRefused(t, maintainer, "permission_denied", "project", "delete", "e2e", "--confirm", "e2e")
	s.labRefused(t, maintainer, "permission_denied", "role", "create", "e2e-mine", "--scope", "project", "--permission", "project.read")
}

// areaMembers: a project's members and their roles.
func areaMembers(t *testing.T, s *suite) {
	admin := s.user(t, "admin")
	auditor := s.user(t, "auditor")
	throwaway := s.user(t, "throwaway")

	members := s.labObj(t, admin, "member", "list").items()
	want := map[string]string{
		admin.Email: `["owner"]`, "maintainer@example.test": `["maintainer"]`, "operator@example.test": `["operator"]`,
		"viewer@example.test": `["viewer"]`, "auditor@example.test": `["e2e-reader"]`, "throwaway@example.test": `["viewer"]`,
	}
	mustEqual(t, "member list's size", len(members), len(want))
	for email, roles := range want {
		m := find(members, "email", email)
		if m == nil {
			t.Fatalf("member list lacks %s", email)
		}
		mustEqual(t, "member list: "+email+"'s roles", roleNames(m), roles)
	}

	// The auditor's roles change, and what they may do with them.
	s.labRefused(t, auditor, "permission_denied", "member", "list")
	m := s.labObj(t, admin, "member", "set", auditor.Email, "--role", "e2e-reader", "--role", "viewer")
	mustEqual(t, "member set", roleNames(m), `["e2e-reader","viewer"]`)
	s.labObj(t, auditor, "member", "list")
	m = s.labObj(t, admin, "member", "set", auditor.Email, "--role", "e2e-reader")
	mustEqual(t, "member set back", roleNames(m), `["e2e-reader"]`)
	s.labRefused(t, auditor, "permission_denied", "member", "list")

	// The refusal: managing members takes members.manage.
	s.labRefused(t, s.user(t, "maintainer"), "permission_denied", "member", "remove", throwaway.ID)

	mustEqual(t, "member remove", s.lab(t, admin, "member", "remove", throwaway.Email), "Member removed.\n")
	mustEqual(t, "the removed member's projects", len(s.labObj(t, throwaway, "project", "list").items()), 0)
	s.labRefused(t, throwaway, "project_not_found", "member", "list", "--project", s.id(t, "project", "e2e"))
}

// roleNames returns a member's role names as JSON, in order.
func roleNames(m obj) string { return nameList(m, "roles") }

// nameList returns the names of a list of objects, such as roles, as JSON,
// in order.
func nameList(o obj, field string) string {
	var out []string
	for _, r := range toObjs(o.get(field)) {
		out = append(out, r.str("name"))
	}
	if len(out) == 0 {
		return `[]`
	}
	slices.Sort(out)
	return `["` + strings.Join(out, `","`) + `"]`
}
