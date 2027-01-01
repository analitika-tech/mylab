package web

import (
	"cmp"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"
)

// fakeAPI is the JSON API that the UI's tests call in process: the
// operations of the pages under test, which answer as the API does, with
// its problems, request IDs and Retry-After.
type fakeAPI struct {
	mu sync.Mutex
	// setupToken is setup's token. Setup is open while there are no
	// users.
	setupToken string
	// noEmail makes it a master without email.
	noEmail bool
	// users are the users, by email; sessions the sessions, by token; and
	// links the emails of the sign-in links, by token.
	users    map[string]fakeUser
	sessions map[string]*fakeSession
	links    map[string]string
	// deviceLogins are the device logins, by user code.
	deviceLogins map[string]*fakeDeviceLogin
	// mfa is the fake's MFA (UI-47).
	mfa fakeMFA
	// projects are the projects, in the order of their IDs, which is the
	// order that they were created in.
	projects []*fakeProject
	// roles are the roles, in the order of their IDs, and roleSeq numbers
	// them.
	roles   []*fakeRole
	roleSeq int
	// invites are the invites, in the order of their IDs, which is the
	// order that they were sent in.
	invites []*fakeInvite
	// events are the audit log's events, in the order of their IDs, which
	// is the order that they happened in.
	events []fakeAuditEvent
	// hosts are the hosts that the servers' probes and pings reach, by
	// address.
	hosts map[string]*fakeHost
	// calls are the calls that the UI made, in order.
	calls []fakeCall
	// idempotent are the runs that the starts with an Idempotency-Key
	// created, by key.
	idempotent map[string]string
	// platform holds the platform's playbooks and variables, as a project
	// holds its own.
	platform *fakeProject
	// platformVariablesBroken makes the list of the platform's variables in a
	// project answer 500.
	platformVariablesBroken bool
	// nextID numbers sessions, links, projects, SSH keys, servers,
	// registries, playbooks and runs.
	nextID int
	// noBinaries makes the worker's downloads answer 503
	// worker_binaries_unavailable, as a master without them does.
	noBinaries bool
	// docsCode makes the docs answer with an error: internal_error for
	// every operation, or rate_limited for search.
	docsCode string
	// noCLI makes labctl's checksums answer 503 cli_binaries_unavailable, and
	// cliCode, when it's set, with the problem of that code.
	noCLI   bool
	cliCode string
	// alertData are the alerts, and each user's silences, view and
	// notification rules (UI-40).
	alertData fakeAlerts
	// git are the git repositories, their bindings and the company docs
	// (UI-42).
	git fakeGit
	// notes are the notes of the platform and of the projects (UI-41), in
	// the order that they were created.
	notes []*fakeNote
	// pats are the users' personal access tokens (UI-46), in the order
	// that they were created.
	pats []*fakePAT
	// sso are the OpenID Connect providers, the links and the sign-ins
	// through them (UI-53).
	sso fakeSSO
}

// fakeUser is a user of fakeAPI.
type fakeUser struct {
	displayName, password string
	// admin holds the admin role, and creator the project-creator role,
	// which gives projects.create.
	admin, creator bool
	// platformRoles are the names of the custom platform roles that the
	// user holds.
	platformRoles []string
	// state is the user's status, disabled or removed, or "" for an active
	// user.
	state string
	// mfa says that the user has MFA on (UI-47).
	mfa bool
}

// fakeProject is a project of fakeAPI.
type fakeProject struct {
	id, name, description string
	// clusterType is swarm unless it's kubernetes (K8S-01), and
	// clusterSource formed unless it's connected (K8S-11).
	clusterType, clusterSource string
	created, updated           time.Time
	// roles are the project roles of its members, by email.
	roles map[string][]string
	// guarded makes a delete guard refuse its deletion, as one does while
	// a run is active.
	guarded bool
	// sshKeys are its SSH keys, servers its servers, and registries its
	// registries, each in the order of their IDs.
	sshKeys    []*fakeSSHKey
	servers    []*fakeServer
	registries []*fakeRegistry
	// variables are its variables, in the order that they were added:
	// the list sorts them by name, as the API does.
	variables []*fakeVariable
	// playbooks are its playbooks, in the order of their IDs, and runs
	// its runs, in the order that they were created.
	playbooks []*fakePlaybook
	runs      []*fakeRun
	// workers are its workers, in the order that they registered, and
	// joinTokens its join tokens, in the order that they were created.
	workers    []*fakeWorker
	joinTokens []*fakeJoinToken
	// stacks are its stacks, in the order that they were created, and
	// deployments their deployments, in the same order.
	stacks      []*fakeStack
	deployments []*fakeDeployment
	// clusterDown makes a deploy, or a removal, a 503 cluster_unavailable,
	// as with no manager's worker connected.
	clusterDown bool
	// cluster is its live cluster, or nil, whose views are then a 503
	// cluster_unavailable.
	cluster *fakeCluster
	// webhooks are its services' webhooks, by service name.
	webhooks []*fakeWebhook
	// inventory is its inventory's document, or "", which answers 500, and
	// inventoryForbidden, when it's set, the one that a caller without
	// webhooks.manage gets.
	inventory, inventoryForbidden string
	// attention are the items of its inventory's JSON, or nil, which
	// answers 500, and inventoryReads how often it was read (#254).
	attention      []map[string]any
	inventoryReads int
	// containerSessions are its container sessions, in the order that
	// they started.
	containerSessions []*fakeContainerSession
	// containers are a bare-metal project's servers' containers (P45), in
	// the list's order, and containerErrors why a server can't say which
	// it has, by the server's ID: a code.
	containers      []*fakeContainer
	containerErrors map[string]string
	// namespaces and resources are a Kubernetes project's, in the order
	// that they were created (K8S-04, K8S-05); foreignNamespaces are the
	// cluster's namespaces that myLab doesn't manage, which creating one
	// of their names refuses.
	namespaces        []*fakeNamespace
	resources         []*fakeResource
	foreignNamespaces []string
	// namespaceTimeout makes deleting a namespace a 504 worker_timeout, and
	// previewTimeout a resource's preview.
	namespaceTimeout, previewTimeout bool
	// kube is a Kubernetes project's live cluster (UI-38), or nil, whose
	// views are then a 503 cluster_unavailable.
	kube *fakeKube
	// serverExec is its server_exec setting, on when it's "", and execs
	// its commands on its servers, in the order that they started
	// (RUN-07, UI-39).
	serverExec string
	execs      []*fakeExec
	// checks are its custom checks (ALR-04, UI-43), as the API shows them.
	checks []map[string]any
	// clusterKinds are a Kubernetes project's cluster-scoped kinds
	// (K8S-14).
	clusterKinds []apiClusterKind
	// jobs are its jobs (RUN-10, UI-52), in the order that they were
	// created.
	jobs []*fakeJob
	// ci is a bare-metal project's CI jobs (P46).
	ci fakeCI
}

// fakeProjectPermissions are the project permissions that the fake's
// roles give, in the catalog's order: an owner, and an admin, hold them
// all.
var fakeProjectPermissions = map[string][]string{
	"owner": {
		"project.read", "project.update", "project.delete", "members.read", "members.manage", "audit.read",
		"ssh_keys.read", "ssh_keys.create", "ssh_keys.update", "ssh_keys.delete",
		"servers.read", "servers.create", "servers.update", "servers.delete", "servers.exec",
		"registries.read", "registries.create", "registries.update", "registries.delete",
		"variables.read", "variables.read_values", "variables.create", "variables.update", "variables.delete",
		"playbooks.read", "playbooks.create", "playbooks.update", "playbooks.delete",
		"playbook_runs.read", "playbook_runs.execute", "playbook_runs.cancel", "jobs.read", "jobs.manage", "join_tokens.manage", "workers.read", "workers.manage",
		"stacks.read", "stacks.create", "stacks.update", "stacks.delete", "stacks.undeploy",
		"deployments.read", "deployments.create", "deployments.cancel", "monitoring.read", "logs.read",
		"container_sessions.create", "container_sessions.manage", "webhooks.manage",
		"namespaces.read", "namespaces.manage",
		"resources.read", "resources.create", "resources.update", "resources.delete", "resources.undeploy",
		"alerts.read", "alerts.checks.manage", "git_bindings.manage", "notes.read", "notes.manage",
	},
	"maintainer": {"project.read", "project.update", "members.read", "audit.read", "ssh_keys.read", "playbook_runs.execute", "git_bindings.manage"},
	"viewer":     {"project.read", "members.read"},
}

// fakeAdminPermissions are the platform permissions of an admin, and
// fakeCreatorPermissions those of a project-creator.
var (
	fakeAdminPermissions   = []string{"projects.create", "users.read", "users.invite", "users.manage", "roles.read", "roles.manage", "audit.read_all", "platform_playbooks.manage", "platform_variables.manage", "git_repositories.manage", "platform_notes.read", "platform_notes.manage", "settings.read", "settings.manage"}
	fakeCreatorPermissions = []string{"projects.create"}
)

// fakeCreated is when the projects that the tests add were created.
var fakeCreated = utcTime(2026, time.March, 14, 9, 26)

// fakeSession is a session of fakeAPI.
type fakeSession struct {
	// id sorts in the order that the sessions started, as the API's
	// UUIDv7s do.
	id, email string
	// method is how the user signed in: password, sign_in_link, invite or
	// device, and clientName the client's name of a device login, or "".
	method, clientName string
	// created is when they did, and lastSeen when a request last used the
	// session, which the fake doesn't change.
	created, lastSeen time.Time
}

// fakeCall is a call that the UI made to fakeAPI.
type fakeCall struct {
	method, path, query string
	header              http.Header
	remoteAddr          string
	body                string
}

// Values that make fakeAPI fail as the API can: the emails of a sign-in
// that gets a 429, which says to try again in 42 seconds, and of one that
// gets a 500, and a display name and a session ID that get a 500.
const (
	limitedEmail    = "limited@lab.test"
	brokenEmail     = "broken@lab.test"
	brokenName      = "Broken Name"
	brokenSessionID = "sess-broken"
)

// The fake's admin, and its setup token, and a member, who has no
// password, as the users that invites add.
const (
	adminEmail     = "admin@lab.test"
	adminName      = "Ada Admin"
	adminPassword  = "correct horse battery staple"
	fakeSetupToken = "fake-setup-token-7d1e"
	memberEmail    = "member@lab.test"
	memberName     = "Mo Member"
)

const (
	// fakeSessionTTL is how long a session lasts, however active, and
	// fakeIdleTTL how long one lasts that no request uses.
	fakeSessionTTL = 30 * 24 * time.Hour
	fakeIdleTTL    = 7 * 24 * time.Hour
	// fakePageSize is the most items that a page of a list has, whatever
	// the limit, so that the tests follow its cursor.
	fakePageSize = 2
)

func newFakeAPI() *fakeAPI {
	roles := fakeRoles()
	return &fakeAPI{
		setupToken: fakeSetupToken,
		users:      map[string]fakeUser{},
		sessions:   map[string]*fakeSession{},
		links:      map[string]string{},
		roles:      roles,
		roleSeq:    len(roles),
		hosts:      map[string]*fakeHost{},
		platform:   &fakeProject{},
	}
}

// withAdmin closes setup, with the fake's admin as its user.
func (f *fakeAPI) withAdmin() *fakeAPI {
	f.users[adminEmail] = fakeUser{displayName: adminName, password: adminPassword, admin: true}
	return f
}

// withMember adds the fake's member.
func (f *fakeAPI) withMember() *fakeAPI {
	f.users[memberEmail] = fakeUser{displayName: memberName}
	return f
}

// withCreator adds the fake's member as a project-creator, who may create
// projects.
func (f *fakeAPI) withCreator() *fakeAPI {
	f.users[memberEmail] = fakeUser{displayName: memberName, creator: true}
	return f
}

// addProject adds a project named name, created at fakeCreated, whose
// members hold roles, by email, and returns it.
func (f *fakeAPI) addProject(name string, roles map[string][]string) *fakeProject {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.addProjectLocked(name, "", roles, fakeCreated)
}

func (f *fakeAPI) addProjectLocked(name, description string, roles map[string][]string, created time.Time) *fakeProject {
	f.nextID++
	p := &fakeProject{
		id: fmt.Sprintf("proj-%04d", f.nextID), name: name, description: description,
		created: created, updated: created, roles: roles,
	}
	f.projects = append(f.projects, p)
	return p
}

// project returns the project with id, or nil if there's none.
func (f *fakeAPI) project(id string) *fakeProject {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, p := range f.projects {
		if p.id == id {
			return p
		}
	}
	return nil
}

// visibleProjectLocked returns the project with id, if the user with email
// sees it: an admin sees every project, and other users those in which
// they hold a role. It returns nil otherwise.
func (f *fakeAPI) visibleProjectLocked(email, id string) *fakeProject {
	for _, p := range f.projects {
		if p.id == id && (f.users[email].admin || len(p.roles[email]) > 0) {
			return p
		}
	}
	return nil
}

// projectPermissionsLocked returns what the user with email may do in p:
// what their roles give, in the catalog's order, or every permission for
// an admin.
func (f *fakeAPI) projectPermissionsLocked(email string, p *fakeProject) []string {
	all := fakeProjectPermissions["owner"]
	if f.users[email].admin {
		return all
	}
	perms := []string{}
	for _, perm := range all {
		for _, role := range p.roles[email] {
			if slices.Contains(f.projectRolePermissionsLocked(role), perm) {
				perms = append(perms, perm)
				break
			}
		}
	}
	return perms
}

// projectRolePermissionsLocked returns the permissions of the project role
// named name: those of fakeProjectPermissions for owner, maintainer and
// viewer, whatever a test makes of the roles of those names, and else
// those of the custom project role of that name, if there's one.
func (f *fakeAPI) projectRolePermissionsLocked(name string) []string {
	if perms, ok := fakeProjectPermissions[name]; ok {
		return perms
	}
	if r := f.roleNamedLocked(name); r != nil && r.scope == "project" {
		return r.permissions
	}
	return nil
}

// signIn starts a session of the user with email, who signs in with their
// password now, and returns its token.
func (f *fakeAPI) signIn(email string) string {
	now := time.Now()
	return f.signInWith(email, "password", now, now)
}

// signInWith starts a session of the user with email, who signed in with
// method at created, and whose session a request last used at lastSeen.
// It returns the session's token.
func (f *fakeAPI) signInWith(email, method string, created, lastSeen time.Time) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.newSessionLocked(email, method, created, lastSeen)
}

func (f *fakeAPI) newSessionLocked(email, method string, created, lastSeen time.Time) string {
	f.nextID++
	token := fmt.Sprintf("mls_session%d", f.nextID)
	f.sessions[token] = &fakeSession{
		id: fmt.Sprintf("sess-%04d", f.nextID), email: email, method: method,
		created: created, lastSeen: lastSeen,
	}
	return token
}

// sessionID returns the ID of the session with token, or "" if there's
// none.
func (f *fakeAPI) sessionID(token string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if s, ok := f.sessions[token]; ok {
		return s.id
	}
	return ""
}

// sessionsOfLocked returns the sessions of the user with email, in the
// order that they started.
func (f *fakeAPI) sessionsOfLocked(email string) []*fakeSession {
	var own []*fakeSession
	for _, s := range f.sessions {
		if s.email == email {
			own = append(own, s)
		}
	}
	slices.SortFunc(own, func(a, b *fakeSession) int { return strings.Compare(a.id, b.id) })
	return own
}

// linkFor returns the token of the sign-in link of the user with email, or
// "" if there's none.
func (f *fakeAPI) linkFor(email string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	for token, e := range f.links {
		if e == email {
			return token
		}
	}
	return ""
}

// callsTo returns the calls that the UI made to path.
func (f *fakeAPI) callsTo(path string) []fakeCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	var calls []fakeCall
	for _, c := range f.calls {
		if c.path == apiPath+path {
			calls = append(calls, c)
		}
	}
	return calls
}

func (f *fakeAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// A session's WebSocket lasts as long as the session: it takes the
	// lock as it needs.
	// A command on servers lasts as long as its stream too.
	if rest, ok := strings.CutPrefix(r.URL.Path, apiPath+"/projects/"); ok && r.Method == http.MethodPost {
		if id, ok := strings.CutSuffix(rest, "/server-execs"); ok && !strings.Contains(id, "/") {
			f.serveRunExec(w, r, id)
			return
		}
	}
	if rest, ok := strings.CutPrefix(r.URL.Path, apiPath+"/projects/"); ok && r.Method == http.MethodGet {
		if parts := strings.Split(rest, "/"); len(parts) == 4 && (parts[1] == "tasks" || parts[1] == "services") && parts[3] == "session" {
			f.serveSession(w, r, parts[0], parts[1], parts[2])
			return
		} else if len(parts) == 7 && parts[1] == "cluster" && parts[4] == "pods" && parts[6] == "session" {
			f.serveSession(w, r, parts[0], "pods", parts[3]+"/"+parts[5])
			return
		} else if len(parts) == 6 && parts[1] == "servers" && parts[3] == "containers" && parts[5] == "session" {
			f.serveSession(w, r, parts[0], "containers", parts[2]+"/"+parts[4])
			return
		}
	}
	b, _ := io.ReadAll(r.Body)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, fakeCall{
		method: r.Method, path: r.URL.Path, query: r.URL.RawQuery, header: r.Header.Clone(), remoteAddr: r.RemoteAddr, body: string(b),
	})
	var in map[string]string
	if len(b) > 0 {
		_ = json.Unmarshal(b, &in)
	}
	// session is the email of the caller's user, or "" if the caller has
	// no session.
	token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	session := ""
	if s, ok := f.sessions[token]; ok {
		session = s.email
	}

	if r.URL.Path == "/version" {
		writeJSON(w, http.StatusOK, map[string]string{
			"version": fakeVersion, "commit": fakeCommit, "built_at": fakeBuiltAt, "cli_version": fakeVersion,
			"source": fakeSource,
		})
		return
	}
	if rest, ok := strings.CutPrefix(r.URL.Path, apiPath+"/docs/"); ok {
		f.serveDocs(w, r, rest)
		return
	}
	if rest, ok := strings.CutPrefix(r.URL.Path, apiPath+"/cli/downloads/"); ok {
		f.serveCLIChecksum(w, rest)
		return
	}
	op := r.Method + " " + strings.TrimPrefix(r.URL.Path, apiPath)
	if f.serveMFA(w, op, session, in) || f.serveSSO(w, r, op, session, b) {
		return
	}
	if path := strings.TrimPrefix(r.URL.Path, apiPath); path == "/alerts" || strings.HasPrefix(path, "/alerts/") ||
		strings.HasPrefix(path, "/me/alert-") {
		if session == "" {
			writeUnauthenticated(w)
			return
		}
		f.serveAlerts(w, r, session, op, b)
		return
	}
	if path := strings.TrimPrefix(r.URL.Path, apiPath); path == "/me/tokens" || strings.HasPrefix(path, "/me/tokens/") {
		if session == "" {
			writeUnauthenticated(w)
			return
		}
		f.serveMyTokens(w, r, session, strings.TrimPrefix(strings.TrimPrefix(path, "/me/tokens"), "/"), b)
		return
	}
	if id, ok := strings.CutPrefix(op, "DELETE /me/sessions/"); ok {
		if session == "" {
			writeUnauthenticated(w)
			return
		}
		f.revokeSession(w, session, id)
		return
	}
	if rest, ok := strings.CutPrefix(r.URL.Path, apiPath+"/company-docs"); ok && (rest == "" || strings.HasPrefix(rest, "/")) {
		if session == "" {
			writeUnauthenticated(w)
			return
		}
		f.serveCompanyDocs(w, r, session, "", strings.TrimPrefix(rest, "/"))
		return
	}
	if rest, ok := strings.CutPrefix(r.URL.Path, apiPath+"/platform-notes"); ok && (rest == "" || strings.HasPrefix(rest, "/")) {
		if session == "" {
			writeUnauthenticated(w)
			return
		}
		f.serveNotes(w, r, session, "", strings.TrimPrefix(rest, "/"), b)
		return
	}
	if r.URL.Path == apiPath+"/notes" && r.Method == http.MethodGet {
		if session == "" {
			writeUnauthenticated(w)
			return
		}
		f.serveNotesBoard(w, r, session)
		return
	}
	if rest, ok := strings.CutPrefix(r.URL.Path, apiPath+"/git/"); ok {
		if session == "" {
			writeUnauthenticated(w)
			return
		}
		f.serveGit(w, r, session, rest, b)
		return
	}
	if id, ok := strings.CutPrefix(r.URL.Path, apiPath+"/projects/"); ok {
		if session == "" {
			writeUnauthenticated(w)
			return
		}
		// First, since a page of the docs may have any path.
		if id, rest, ok := strings.Cut(id, "/company-docs"); ok && !strings.Contains(id, "/") && (rest == "" || strings.HasPrefix(rest, "/")) {
			f.serveCompanyDocs(w, r, session, id, strings.TrimPrefix(rest, "/"))
			return
		}
		if parts := strings.Split(id, "/"); len(parts) == 2 && parts[1] == "containers" ||
			len(parts) >= 5 && parts[1] == "servers" && parts[3] == "containers" {
			f.serveContainers(w, r, session, parts[0], parts[2:])
			return
		}
		if id, rest, ok := strings.Cut(id, "/git/binding"); ok && !strings.Contains(id, "/") && (rest == "" || strings.HasPrefix(rest, "/")) {
			f.serveProjectGit(w, r, session, id, strings.TrimPrefix(rest, "/"), b)
			return
		}
		if id, rest, ok := strings.Cut(id, "/ci-jobs/"); ok && !strings.Contains(id, "/") {
			f.serveCI(w, r, session, id, rest, b)
			return
		}
		if id, rest, ok := strings.Cut(id, "/notes"); ok && !strings.Contains(id, "/") && (rest == "" || strings.HasPrefix(rest, "/")) {
			f.serveNotes(w, r, session, id, strings.TrimPrefix(rest, "/"), b)
			return
		}
		if id, ok := strings.CutSuffix(id, "/audit-events"); ok {
			f.serveAuditEvents(w, r, session, id)
			return
		}
		if id, member, ok := strings.Cut(id, "/members"); ok && (member == "" || strings.HasPrefix(member, "/")) {
			f.serveMembers(w, r, session, id, strings.TrimPrefix(member, "/"), b)
			return
		}
		if id, key, ok := strings.Cut(id, "/ssh-keys"); ok && (key == "" || strings.HasPrefix(key, "/")) {
			f.serveSSHKeys(w, r, session, id, strings.TrimPrefix(key, "/"), b)
			return
		}
		if id, rest, ok := strings.Cut(id, "/server-execs"); ok && (rest == "" || strings.HasPrefix(rest, "/")) {
			f.serveExecs(w, r, session, id, strings.TrimPrefix(rest, "/"))
			return
		}
		if id, rest, ok := strings.Cut(id, "/alert-checks"); ok && (rest == "" || strings.HasPrefix(rest, "/")) {
			f.serveChecks(w, r, session, id, strings.TrimPrefix(rest, "/"), b)
			return
		}
		if id, rest, ok := strings.Cut(id, "/servers"); ok && (rest == "" || strings.HasPrefix(rest, "/")) {
			f.serveServers(w, r, session, id, strings.TrimPrefix(rest, "/"), b)
			return
		}
		if id, rest, ok := strings.Cut(id, "/registries"); ok && (rest == "" || strings.HasPrefix(rest, "/")) {
			f.serveRegistries(w, r, session, id, strings.TrimPrefix(rest, "/"), b)
			return
		}
		if id, ok := strings.CutSuffix(id, "/platform-variables"); ok {
			f.serveProjectPlatformVariables(w, r, session, id)
			return
		}
		if id, rest, ok := strings.Cut(id, "/variables"); ok && (rest == "" || strings.HasPrefix(rest, "/")) {
			f.serveVariables(w, r, session, id, strings.TrimPrefix(rest, "/"), b)
			return
		}
		if id, rest, ok := strings.Cut(id, "/jobs"); ok && !strings.Contains(id, "/") && (rest == "" || strings.HasPrefix(rest, "/")) {
			f.serveJobs(w, r, session, id, strings.TrimPrefix(rest, "/"), b)
			return
		}
		if id, rest, ok := strings.Cut(id, "/playbook-runs"); ok && (rest == "" || strings.HasPrefix(rest, "/")) {
			f.servePlaybookRuns(w, r, session, id, strings.TrimPrefix(rest, "/"), b)
			return
		}
		if id, rest, ok := strings.Cut(id, "/workers"); ok && (rest == "" || strings.HasPrefix(rest, "/")) {
			f.serveWorkers(w, r, session, id, strings.TrimPrefix(rest, "/"))
			return
		}
		if id, ok := strings.CutSuffix(id, "/monitoring"); ok && r.Method == http.MethodGet {
			f.serveOverview(w, session, id)
			return
		}
		// Before the stacks, which /cluster/stacks would reach.
		if id, rest, ok := strings.Cut(id, "/cluster"); ok && (rest == "" || strings.HasPrefix(rest, "/")) {
			f.serveMonitoring(w, r, session, id, "cluster"+rest)
			return
		}
		if id, rest, ok := strings.Cut(id, "/stacks"); ok && (rest == "" || strings.HasPrefix(rest, "/")) {
			f.serveStacks(w, r, session, id, strings.TrimPrefix(rest, "/"), b)
			return
		}
		// A Kubernetes project's namespaces and resources (K8S-04, K8S-05),
		// after the cluster's, whose paths have /namespaces, and before the
		// deployments, which a resource's paths have.
		if id, rest, ok := strings.Cut(id, "/namespaces"); ok && (rest == "" || strings.HasPrefix(rest, "/")) {
			f.serveNamespaces(w, r, session, id, strings.TrimPrefix(rest, "/"), b)
			return
		}
		if id, rest, ok := strings.Cut(id, "/resources"); ok && (rest == "" || strings.HasPrefix(rest, "/")) {
			f.serveResources(w, r, session, id, strings.TrimPrefix(rest, "/"), b)
			return
		}
		// After the stacks, whose paths have their own /deployments and
		// /services.
		if id, rest, ok := strings.Cut(id, "/deployments"); ok && (rest == "" || strings.HasPrefix(rest, "/")) {
			f.serveDeployments(w, r, session, id, strings.TrimPrefix(rest, "/"))
			return
		}
		// A service's webhook and refresh name it, rather than its ID.
		if id, rest, ok := strings.Cut(id, "/services/"); ok {
			if name, sub, ok := strings.Cut(rest, "/"); ok && (sub == "webhook" || sub == "webhook/token" || sub == "refresh" ||
				sub == "restart") {
				f.serveServiceWebhook(w, r, session, id, name, sub)
				return
			}
		}
		if id, ok := strings.CutSuffix(id, "/inventory"); ok {
			f.serveInventory(w, r, session, id)
			return
		}
		if id, ok := strings.CutSuffix(id, "/webhooks"); ok {
			f.serveWebhookList(w, r, session, id)
			return
		}
		if id, rest, ok := strings.Cut(id, "/services"); ok && (rest == "" || strings.HasPrefix(rest, "/")) {
			f.serveMonitoring(w, r, session, id, "services"+rest)
			return
		}
		if id, rest, ok := strings.Cut(id, "/container-sessions"); ok && (rest == "" || strings.HasPrefix(rest, "/")) {
			f.serveContainerSessions(w, r, session, id, strings.TrimPrefix(rest, "/"))
			return
		}
		if id, rest, ok := strings.Cut(id, "/join-tokens"); ok && (rest == "" || strings.HasPrefix(rest, "/")) {
			f.serveJoinTokens(w, r, session, id, strings.TrimPrefix(rest, "/"), b)
			return
		}
		if id, rest, ok := strings.Cut(id, "/playbooks"); ok && (rest == "" || strings.HasPrefix(rest, "/")) {
			f.servePlaybooks(w, r, session, id, strings.TrimPrefix(rest, "/"), b)
			return
		}
		var kinds struct {
			ClusterKinds *[]apiClusterKind `json:"cluster_kinds"`
		}
		if r.Method == http.MethodPatch && json.Unmarshal(b, &kinds) == nil && kinds.ClusterKinds != nil {
			f.updateClusterKinds(w, session, id, *kinds.ClusterKinds)
			return
		}
		f.serveProject(w, r, session, id, in)
		return
	}
	if rest, ok := strings.CutPrefix(r.URL.Path, apiPath+"/invites"); ok && (rest == "" || strings.HasPrefix(rest, "/")) {
		f.serveInvites(w, r, session, strings.TrimPrefix(rest, "/"), b)
		return
	}
	if rest, ok := strings.CutPrefix(r.URL.Path, apiPath+"/roles"); ok && (rest == "" || strings.HasPrefix(rest, "/")) {
		if session == "" {
			writeUnauthenticated(w)
			return
		}
		f.serveRoles(w, r, session, strings.TrimPrefix(rest, "/"), b)
		return
	}
	if rest, ok := strings.CutPrefix(r.URL.Path, apiPath+"/users"); ok && (rest == "" || strings.HasPrefix(rest, "/")) {
		if session == "" {
			writeUnauthenticated(w)
			return
		}
		f.serveUsers(w, r, session, strings.TrimPrefix(rest, "/"), b)
		return
	}
	if rest, ok := strings.CutPrefix(r.URL.Path, apiPath+"/worker/downloads/"); ok {
		if session == "" {
			writeUnauthenticated(w)
			return
		}
		f.serveWorkerDownload(w, r, rest)
		return
	}
	if rest, ok := strings.CutPrefix(r.URL.Path, apiPath+"/builtin-playbooks"); ok && (rest == "" || strings.HasPrefix(rest, "/")) {
		if session == "" {
			writeUnauthenticated(w)
			return
		}
		serveBuiltins(w, r, strings.TrimPrefix(rest, "/"))
		return
	}
	if rest, ok := strings.CutPrefix(r.URL.Path, apiPath+"/platform-playbooks"); ok && (rest == "" || strings.HasPrefix(rest, "/")) {
		if session == "" {
			writeUnauthenticated(w)
			return
		}
		f.servePlatformPlaybooks(w, r, session, strings.TrimPrefix(rest, "/"), b)
		return
	}
	if rest, ok := strings.CutPrefix(r.URL.Path, apiPath+"/platform-variables"); ok && (rest == "" || strings.HasPrefix(rest, "/")) {
		if session == "" {
			writeUnauthenticated(w)
			return
		}
		f.servePlatformVariables(w, r, session, strings.TrimPrefix(rest, "/"), b)
		return
	}
	if r.URL.Path == apiPath+"/audit-events" {
		if session == "" {
			writeUnauthenticated(w)
			return
		}
		f.serveAuditEvents(w, r, session, "")
		return
	}
	if rest, ok := strings.CutPrefix(op, "POST /auth/device-logins/"); ok && (rest == "preview" || rest == "approve" || rest == "deny") {
		if session == "" {
			writeUnauthenticated(w)
			return
		}
		f.serveDeviceLogin(w, session, rest, in)
		return
	}
	switch op {
	case "GET /setup":
		writeJSON(w, http.StatusOK, map[string]bool{"open": len(f.users) == 0, "email_configured": !f.noEmail})
	case "POST /setup/admin":
		f.createAdmin(w, in)
	case "POST /auth/password":
		email := in["email"]
		switch u, ok := f.users[email]; {
		case email == limitedEmail:
			w.Header().Set("Retry-After", "42")
			writeProblem(w, http.StatusTooManyRequests, "rate_limited", "too many requests: try again later")
		case email == brokenEmail:
			writeProblem(w, http.StatusInternalServerError, "internal", "internal server error")
		case !ok || u.password != in["password"]:
			writeProblem(w, http.StatusUnauthorized, "invalid_credentials", "the email address or the password is wrong")
		default:
			f.writeSignIn(w, email)
		}
	case "POST /auth/sign-in-links":
		if f.noEmail {
			writeProblem(w, http.StatusConflict, "email_not_configured", "email isn't set up on this master")
			return
		}
		email := in["email"]
		if !strings.Contains(email, "@") {
			writeProblem(w, http.StatusUnprocessableEntity, "validation_failed", "the request is invalid",
				fieldProblem{Location: "body.email", Message: "isn't an email address, such as ann@example.com"})
			return
		}
		if _, ok := f.users[email]; ok {
			// A newer link replaces the user's last.
			for token, e := range f.links {
				if e == email {
					delete(f.links, token)
				}
			}
			f.nextID++
			f.links[fmt.Sprintf("mll_link%d", f.nextID)] = email
		}
		writeJSON(w, http.StatusAccepted, map[string]any{})
	case "POST /auth/sign-in-links/redeem":
		email, ok := f.links[in["token"]]
		switch {
		case in["token"] == "mll_broken":
			writeProblem(w, http.StatusInternalServerError, "internal", "internal server error")
		case !ok:
			writeProblem(w, http.StatusUnauthorized, "invalid_or_expired_link", "the sign-in link is invalid, used, replaced by a newer one or expired: request a new one")
		default:
			delete(f.links, in["token"])
			f.writeSignIn(w, email)
		}
	case "POST /auth/sign-out":
		if session == "" {
			writeUnauthenticated(w)
			return
		}
		delete(f.sessions, token)
		w.WriteHeader(http.StatusNoContent)
	case "GET /me":
		if session == "" {
			writeUnauthenticated(w)
			return
		}
		f.writeUser(w, session)
	case "PATCH /me":
		if session == "" {
			writeUnauthenticated(w)
			return
		}
		f.updateMe(w, session, in)
	case "PUT /me/password":
		if session == "" {
			writeUnauthenticated(w)
			return
		}
		f.changePassword(w, token, in)
	case "GET /me/sessions":
		if session == "" {
			writeUnauthenticated(w)
			return
		}
		f.listSessions(w, r, token)
	case "GET /me/permissions":
		if session == "" {
			writeUnauthenticated(w)
			return
		}
		if f.mfa.required && !f.users[session].mfa {
			writeProblem(w, http.StatusForbidden, "mfa_enrollment_required", "MFA is required")
			return
		}
		f.writePermissions(w, r, session)
	case "GET /projects":
		if session == "" {
			writeUnauthenticated(w)
			return
		}
		f.listProjects(w, r, session)
	case "POST /projects":
		if session == "" {
			writeUnauthenticated(w)
			return
		}
		f.createProject(w, session, in)
	case "GET /permissions":
		if session == "" {
			writeUnauthenticated(w)
			return
		}
		writeCatalog(w)
	default:
		writeProblem(w, http.StatusNotFound, "not_found", "no such operation")
	}
}

// createAdmin answers POST /setup/admin as the API does: the setup token is
// checked first, then the fields.
func (f *fakeAPI) createAdmin(w http.ResponseWriter, in map[string]string) {
	if len(f.users) > 0 {
		writeProblem(w, http.StatusConflict, "setup_closed", "setup is closed: there's an admin already")
		return
	}
	if in["setup_token"] != f.setupToken {
		writeProblem(w, http.StatusUnauthorized, "invalid_setup_token", "the setup token is wrong")
		return
	}
	var errs []fieldProblem
	if !strings.Contains(in["email"], "@") {
		errs = append(errs, fieldProblem{Location: "body.email", Message: "isn't an email address, such as ann@example.com"})
	}
	if strings.TrimSpace(in["display_name"]) == "" {
		errs = append(errs, fieldProblem{Location: "body.display_name", Message: "is empty"})
	}
	if len(in["password"]) < 12 {
		errs = append(errs, fieldProblem{Location: "body.password", Message: "must be at least 12 characters long"})
	}
	if errs != nil {
		writeProblem(w, http.StatusUnprocessableEntity, "validation_failed", "the request is invalid", errs...)
		return
	}
	f.users[in["email"]] = fakeUser{displayName: in["display_name"], password: in["password"], admin: true}
	writeJSON(w, http.StatusCreated, map[string]any{"id": "u-admin", "email": in["email"], "display_name": in["display_name"]})
}

// writeSignIn answers a sign-in of the user with email: a new session,
// which expires in fakeSessionTTL.
func (f *fakeAPI) writeSignIn(w http.ResponseWriter, email string) {
	if f.users[email].mfa {
		f.writeChallenge(w, email)
		return
	}
	f.writeSession(w, email)
}

// writeSession answers a sign-in of the user with email with a new
// session.
func (f *fakeAPI) writeSession(w http.ResponseWriter, email string) {
	now := time.Now()
	token := f.newSessionLocked(email, "password", now, now)
	u := f.users[email]
	writeJSON(w, http.StatusOK, map[string]any{
		"token":   token,
		"session": map[string]any{"id": f.sessions[token].id, "method": "password", "expires_at": now.Add(fakeSessionTTL)},
		"user":    map[string]any{"id": fakeUserID(email), "email": email, "display_name": u.displayName},
	})
}

// writeUser answers with the user with email.
func (f *fakeAPI) writeUser(w http.ResponseWriter, email string) {
	u := f.users[email]
	writeJSON(w, http.StatusOK, map[string]any{
		"id": fakeUserID(email), "email": email, "display_name": u.displayName, "status": u.apiStatus(), "has_password": u.password != "",
		"mfa": map[string]any{"enabled": u.mfa, "required": f.mfa.required},
	})
}

// updateMe answers PATCH /me of the user with email, whose display name
// must be valid, as checkDisplayName says.
func (f *fakeAPI) updateMe(w http.ResponseWriter, email string, in map[string]string) {
	name, ok := checkDisplayName(w, in["display_name"])
	if !ok {
		return
	}
	u := f.users[email]
	u.displayName = name
	f.users[email] = u
	f.writeUser(w, email)
}

// checkDisplayName returns name, trimmed, as the API stores a display
// name, and reports whether it's valid: 1 to 100 characters, without
// control characters. Otherwise it answers what's wrong with a 422; and a
// name of brokenName gets a 500.
func checkDisplayName(w http.ResponseWriter, name string) (string, bool) {
	name = strings.TrimSpace(name)
	problem := ""
	switch {
	case name == brokenName:
		writeProblem(w, http.StatusInternalServerError, "internal", "internal server error")
		return "", false
	case name == "":
		problem = "is empty"
	case utf8.RuneCountInString(name) > 100:
		problem = "is longer than 100 characters"
	case strings.ContainsFunc(name, unicode.IsControl):
		problem = "has a control character"
	}
	if problem != "" {
		writeProblem(w, http.StatusUnprocessableEntity, "validation_failed", "the display name is invalid",
			fieldProblem{Location: "body.display_name", Message: problem})
		return "", false
	}
	return name, true
}

// changePassword answers PUT /me/password of the session with token, in
// the API's order: a user without a password can't change it, the new
// password must meet the policy, and then the current one must be right.
// A change ends the user's other sessions.
func (f *fakeAPI) changePassword(w http.ResponseWriter, token string, in map[string]string) {
	email := f.sessions[token].email
	u := f.users[email]
	switch next := in["new_password"]; {
	case u.password == "":
		writeProblem(w, http.StatusConflict, "no_password", "the user has no password: users who were invited sign in with links")
	case utf8.RuneCountInString(next) < 12:
		writeProblem(w, http.StatusUnprocessableEntity, "validation_failed", "the password doesn't meet the password policy",
			fieldProblem{Location: "body.new_password", Message: "must be at least 12 characters long"})
	case in["current_password"] != u.password:
		writeProblem(w, http.StatusUnauthorized, "invalid_credentials",
			"the current password is wrong, or too many wrong passwords locked the account for 15 minutes")
	default:
		u.password = next
		f.users[email] = u
		for t, s := range f.sessions {
			if s.email == email && t != token {
				delete(f.sessions, t)
			}
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

// listSessions answers GET /me/sessions of the session with token: a page
// of its user's sessions, in the order that they started.
func (f *fakeAPI) listSessions(w http.ResponseWriter, r *http.Request, token string) {
	own := f.sessions[token]
	items := []map[string]any{}
	for _, s := range f.sessionsOfLocked(own.email) {
		var client any
		if s.clientName != "" {
			client = s.clientName
		}
		items = append(items, map[string]any{
			"id": s.id, "current": s == own, "method": s.method, "client_name": client,
			"created_at": s.created, "last_seen_at": s.lastSeen,
			"expires_at": s.created.Add(fakeSessionTTL), "idle_expires_at": s.lastSeen.Add(fakeIdleTTL),
		})
	}
	writePage(w, r, items)
}

// writePage answers a list's operation with a page of items, which are in
// the order of their IDs: those after the request's cursor, up to its
// limit, and fakePageSize at most. As the API's, a page has a next_cursor
// only when more items follow.
func writePage(w http.ResponseWriter, r *http.Request, items []map[string]any) {
	writePageBy(w, r, items, "id")
}

// writePageBy answers as writePage does, with items that are in the order
// of their field key, such as user_id, which the cursor holds.
func writePageBy(w http.ResponseWriter, r *http.Request, items []map[string]any, key string) {
	writeOrderedPage(w, r, items, key, false)
}

// writeOrderedPage answers as writePageBy does, with items in the order of
// their field key, or, if newestFirst, in its reverse, as the audit log's
// events are: the page has those that follow the cursor's in that order.
func writeOrderedPage(w http.ResponseWriter, r *http.Request, items []map[string]any, key string, newestFirst bool) {
	q := r.URL.Query()
	limit := 50
	if l := q.Get("limit"); l != "" {
		n, err := strconv.Atoi(l)
		if err != nil || n < 1 || n > 200 {
			writeProblem(w, http.StatusUnprocessableEntity, "validation_failed", "the request is invalid",
				fieldProblem{Location: "query.limit", Message: "must be 1 to 200"})
			return
		}
		limit = n
	}
	after := ""
	if c := q.Get("cursor"); c != "" {
		key, err := base64.RawURLEncoding.DecodeString(c)
		if err != nil {
			writeProblem(w, http.StatusUnprocessableEntity, "validation_failed", "the cursor is invalid",
				fieldProblem{Location: "query.cursor", Message: "isn't a next_cursor that the API returned"})
			return
		}
		after = string(key)
	}
	rest := []map[string]any{}
	for _, item := range items {
		if k := item[key].(string); after == "" || newestFirst && k < after || !newestFirst && k > after {
			rest = append(rest, item)
		}
	}
	page := map[string]any{"items": rest, "next_cursor": nil}
	if n := min(limit, fakePageSize); len(rest) > n {
		page["items"] = rest[:n]
		page["next_cursor"] = base64.RawURLEncoding.EncodeToString([]byte(rest[n-1][key].(string)))
	}
	writeJSON(w, http.StatusOK, page)
}

// writePermissions answers GET /me/permissions of the user with email: what
// they may do on the platform, and in the project of the query's
// project_id, if it has one, which is a 404 if they don't see it.
func (f *fakeAPI) writePermissions(w http.ResponseWriter, r *http.Request, email string) {
	res := map[string]any{"is_admin": f.users[email].admin, "platform": f.platformPermissionsLocked(email)}
	if id := r.URL.Query().Get("project_id"); id != "" {
		p := f.visibleProjectLocked(email, id)
		if p == nil {
			writeProjectNotFound(w)
			return
		}
		roles := p.roles[email]
		if roles == nil {
			roles = []string{}
		}
		res["project"] = map[string]any{"project_id": p.id, "roles": roles, "permissions": f.projectPermissionsLocked(email, p)}
	}
	writeJSON(w, http.StatusOK, res)
}

// json returns p as the API shows a project.
func (p *fakeProject) json() map[string]any {
	return map[string]any{
		"id": p.id, "name": p.name, "description": p.description, "cluster_type": cmp.Or(p.clusterType, "swarm"),
		"cluster_source": cmp.Or(p.clusterSource, "formed"), "server_exec": cmp.Or(p.serverExec, serverExecOn),
		"cluster_kinds": append([]apiClusterKind{}, p.clusterKinds...),
		"created_at":    p.created, "created_by": "u-creator", "updated_at": p.updated, "updated_by": "u-creator",
	}
}

// listProjects answers GET /projects of the user with email: a page of the
// projects that they see.
func (f *fakeAPI) listProjects(w http.ResponseWriter, r *http.Request, email string) {
	items := []map[string]any{}
	for _, p := range f.projects {
		if f.visibleProjectLocked(email, p.id) != nil {
			items = append(items, p.json())
		}
	}
	writePage(w, r, items)
}

// createProject answers POST /projects of the user with email, in the
// API's order: they need projects.create, and then the name, trimmed, the
// description and the cluster type must be valid. They become the new
// project's owner. A name of brokenName gets a 500.
func (f *fakeAPI) createProject(w http.ResponseWriter, email string, in map[string]string) {
	if u := f.users[email]; !u.admin && !u.creator {
		writePermissionDenied(w, "projects.create")
		return
	}
	name := strings.TrimSpace(in["name"])
	if name == brokenName {
		writeProblem(w, http.StatusInternalServerError, "internal", "internal server error")
		return
	}
	if !checkProjectFields(w, name, in["description"]) {
		return
	}
	switch in["cluster_type"] {
	case "", "swarm", "kubernetes", "bare-metal", "database":
	default:
		writeProblem(w, http.StatusUnprocessableEntity, "cluster_type_unsupported",
			"the project type isn't supported: it's swarm, kubernetes, bare-metal or database",
			fieldProblem{Location: "body.cluster_type", Message: "must be swarm, kubernetes, bare-metal or database"})
		return
	}
	p := f.addProjectLocked(name, in["description"], map[string][]string{email: {"owner"}}, time.Now())
	p.clusterType, p.clusterSource = in["cluster_type"], in["cluster_source"]
	writeJSON(w, http.StatusCreated, p.json())
}

// checkProjectFields checks a project's name, trimmed, and its description,
// as the API does, in its order, and answers the first problem with a 422.
// It reports whether both are valid.
func checkProjectFields(w http.ResponseWriter, name, description string) bool {
	var problem fieldProblem
	switch {
	case name == "":
		problem = fieldProblem{Location: "body.name", Message: "is empty"}
	case utf8.RuneCountInString(name) > 100:
		problem = fieldProblem{Location: "body.name", Message: "is longer than 100 characters"}
	case strings.ContainsFunc(name, unicode.IsControl):
		problem = fieldProblem{Location: "body.name", Message: "has a control character"}
	case utf8.RuneCountInString(description) > 10000:
		problem = fieldProblem{Location: "body.description", Message: "is longer than 10000 characters"}
	case strings.ContainsFunc(description, func(r rune) bool { return unicode.IsControl(r) && !strings.ContainsRune("\t\n\r", r) }):
		problem = fieldProblem{Location: "body.description", Message: "has a control character other than a tab or a line break"}
	default:
		return true
	}
	writeProblem(w, http.StatusUnprocessableEntity, "validation_failed", "the project is invalid", problem)
	return false
}

// serveProject answers the operations of the project with id, of the user
// with email: GET, PATCH and DELETE. As the API does, it checks first that
// they see the project, which is a 404 otherwise, as one that doesn't
// exist is, and then that they hold the operation's permission.
func (f *fakeAPI) serveProject(w http.ResponseWriter, r *http.Request, email, id string, in map[string]string) {
	p := f.visibleProjectLocked(email, id)
	if p == nil {
		writeProjectNotFound(w)
		return
	}
	need, ok := map[string]string{
		http.MethodGet: "project.read", http.MethodPatch: "project.update", http.MethodDelete: "project.delete",
	}[r.Method]
	switch {
	case !ok:
		writeProblem(w, http.StatusMethodNotAllowed, "method_not_allowed", "the method isn't allowed")
	case !slices.Contains(f.projectPermissionsLocked(email, p), need):
		writePermissionDenied(w, need)
	case r.Method == http.MethodGet:
		writeJSON(w, http.StatusOK, p.json())
	case r.Method == http.MethodPatch && in["server_exec"] != "" && in["server_exec"] != cmp.Or(p.serverExec, serverExecOn) &&
		!slices.Contains(f.projectPermissionsLocked(email, p), "members.manage"):
		// Only a change of the setting takes members.manage (RUN-07).
		writePermissionDenied(w, "members.manage")
	case r.Method == http.MethodPatch:
		updateProject(w, p, in)
	default:
		f.deleteProject(w, r, p)
	}
}

// updateProject answers PATCH /projects/{id} of p: it changes the fields
// that the request has. A cluster type can't change, and a name of
// brokenName gets a 500.
func updateProject(w http.ResponseWriter, p *fakeProject, in map[string]string) {
	if _, ok := in["cluster_type"]; ok {
		writeProblem(w, http.StatusUnprocessableEntity, "cluster_type_immutable", "a project's cluster type can't change",
			fieldProblem{Location: "body.cluster_type", Message: "can't change"})
		return
	}
	name, description := p.name, p.description
	if n, ok := in["name"]; ok {
		name = strings.TrimSpace(n)
	}
	if d, ok := in["description"]; ok {
		description = d
	}
	if name == brokenName {
		writeProblem(w, http.StatusInternalServerError, "internal", "internal server error")
		return
	}
	if !checkProjectFields(w, name, description) {
		return
	}
	if x, ok := in["server_exec"]; ok {
		if x != serverExecOn && x != serverExecReads && x != serverExecOff {
			writeProblem(w, http.StatusUnprocessableEntity, "validation_failed", "server_exec is on, reads or off",
				fieldProblem{Location: "body.server_exec", Message: "must be on, reads or off"})
			return
		}
		p.serverExec = x
	}
	p.name, p.description, p.updated = name, description, time.Now()
	writeJSON(w, http.StatusOK, p.json())
}

// deleteProject answers DELETE /projects/{id} of p, in the API's order: the
// query's confirm must be p's name, and then every delete guard must pass.
func (f *fakeAPI) deleteProject(w http.ResponseWriter, r *http.Request, p *fakeProject) {
	switch {
	case r.URL.Query().Get("confirm") != p.name:
		writeProblem(w, http.StatusUnprocessableEntity, "confirmation_mismatch", "the confirmation isn't the project's name",
			fieldProblem{Location: "query.confirm", Message: "isn't the project's current name"})
	case p.guarded:
		writeProblem(w, http.StatusConflict, "run_active", "a run is active in the project: wait for it to end")
	default:
		f.projects = slices.DeleteFunc(f.projects, func(q *fakeProject) bool { return q == p })
		w.WriteHeader(http.StatusNoContent)
	}
}

func writeProjectNotFound(w http.ResponseWriter) {
	writeProblem(w, http.StatusNotFound, "project_not_found", "the project doesn't exist")
}

func writePermissionDenied(w http.ResponseWriter, perm string) {
	writeProblem(w, http.StatusForbidden, "permission_denied", "the operation requires the permission "+perm)
}

// revokeSession answers DELETE /me/sessions/{id} of the user with email:
// another user's session, like one that has ended, is a 404.
func (f *fakeAPI) revokeSession(w http.ResponseWriter, email, id string) {
	if id == brokenSessionID {
		writeProblem(w, http.StatusInternalServerError, "internal", "internal server error")
		return
	}
	for token, s := range f.sessions {
		if s.id == id && s.email == email {
			delete(f.sessions, token)
			w.WriteHeader(http.StatusNoContent)
			return
		}
	}
	writeProblem(w, http.StatusNotFound, "session_not_found", "the session doesn't exist")
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Request-Id", "req-ok")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// writeProblem answers with a problem, as the API does, whose request ID
// is "req-" and its code.
func writeProblem(w http.ResponseWriter, status int, code, detail string, errs ...fieldProblem) {
	if errs == nil {
		errs = []fieldProblem{}
	}
	h := w.Header()
	h.Set("Content-Type", "application/problem+json")
	h.Set("X-Request-Id", "req-"+code)
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"type": "about:blank", "title": http.StatusText(status), "status": status, "detail": detail,
		"instance": "req-" + code, "code": code, "errors": errs,
	})
}

func writeUnauthenticated(w http.ResponseWriter) {
	w.Header().Set("Www-Authenticate", "Bearer")
	writeProblem(w, http.StatusUnauthorized, "unauthenticated", "the session token is invalid, or its session ended: sign in again")
}

// browser is a browser of the UI, which keeps the cookies that the UI sets
// and sends them back, but follows no redirects.
type browser struct {
	t       *testing.T
	h       http.Handler
	cookies map[string]string
}

// newBrowser returns a browser of the UI, whose handler calls api, and logs
// to log, if it isn't nil.
func newBrowser(t *testing.T, cfg Config, api http.Handler, log *slog.Logger) *browser {
	t.Helper()
	cfg.API = api
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return &browser{t: t, h: Handler(cfg, log), cookies: map[string]string{}}
}

// do sends req with the browser's cookies, and keeps the cookies of the
// answer.
func (b *browser) do(req *http.Request) *httptest.ResponseRecorder {
	b.t.Helper()
	pairs := make([]string, 0, len(b.cookies))
	for name, value := range b.cookies {
		pairs = append(pairs, name+"="+value)
	}
	if len(pairs) > 0 {
		req.Header.Add("Cookie", strings.Join(pairs, "; "))
	}
	rec := serve(b.h, req)
	for _, c := range rec.Result().Cookies() {
		if c.MaxAge < 0 {
			delete(b.cookies, c.Name)
		} else {
			b.cookies[c.Name] = c.Value
		}
	}
	return rec
}

func (b *browser) get(target string) *httptest.ResponseRecorder {
	b.t.Helper()
	return b.do(httptest.NewRequestWithContext(b.t.Context(), http.MethodGet, target, nil))
}

func (b *browser) post(target string, form map[string]string) *httptest.ResponseRecorder {
	b.t.Helper()
	values := map[string][]string{}
	for k, v := range form {
		values[k] = []string{v}
	}
	return b.do(postForm(b.t, target, values))
}
