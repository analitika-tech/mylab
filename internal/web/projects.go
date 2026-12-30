package web

import (
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
)

// The types of a project: Docker Swarm, whose project deploys stacks, and
// Kubernetes, whose project deploys Kubernetes resources (K8S-01); and bare
// metal and database, whose projects have no cluster (P44).
const (
	clusterSwarm      = "swarm"
	clusterKubernetes = "kubernetes"
	typeBareMetal     = "bare-metal"
	typeDatabase      = "database"
	// clusterConnected is Create project's choice of a Kubernetes cluster
	// that exists already, whose cluster source is connected (K8S-11).
	clusterConnected = "kubernetes-connected"
	// sourceConnected is a connected cluster's source.
	sourceConnected = "connected"
)

// The messages of the 403 pages of the projects' forms, which say what
// each takes.
const (
	createNotAllowed   = "Creating a project requires the permission projects.create. An admin can grant it with the project-creator role."
	settingsNotAllowed = "Changing the project requires the permission project.update, and deleting it the permission project.delete."
	deleteNotAllowed   = "Deleting the project requires the permission project.delete."
)

// apiProject is a project, as the API returns it. The UI leaves out who
// created and last changed it: they're user IDs, which only the holders of
// users.read can look up.
type apiProject struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// Description is "" for none.
	Description string `json:"description"`
	// ClusterType is the kind of the project's cluster, which can't
	// change: swarm or kubernetes.
	ClusterType string `json:"cluster_type"`
	// ClusterSource is formed, by myLab on the project's servers, or
	// connected, a Kubernetes cluster that exists already (K8S-11).
	ClusterSource string `json:"cluster_source"`
	// ServerExec is whether commands run on the project's servers, and
	// how: on, reads or off (RUN-07).
	ServerExec string `json:"server_exec"`
	// ClusterKinds are the cluster-scoped kinds that a Kubernetes
	// project's resources may hold, which only an admin changes (K8S-14).
	ClusterKinds []apiClusterKind `json:"cluster_kinds"`
	CreatedAt    time.Time        `json:"created_at"`
	UpdatedAt    time.Time        `json:"updated_at"`
	// Notes are the notes that reference it, which its get shows (NOTE-03).
	Notes []apiLinkedNote `json:"notes"`
}

// projectPath returns the path of the overview of the project with id,
// below which are its other pages.
func projectPath(id string) string {
	return "/projects/" + url.PathEscape(id)
}

// settingsPath and deletePath return the paths of the project's settings
// and of the form that deletes it.
func (p apiProject) settingsPath() string { return projectPath(p.ID) + "/settings" }
func (p apiProject) deletePath() string   { return p.settingsPath() + "/delete" }

// clusterLabel names a project's type, such as swarm: "Docker Swarm".
func clusterLabel(clusterType string) string {
	switch clusterType {
	case clusterSwarm:
		return "Docker Swarm"
	case clusterKubernetes:
		return "Kubernetes"
	case typeBareMetal:
		return "Bare metal"
	case typeDatabase:
		return "Database"
	}
	return clusterType
}

// isKubernetes reports whether the project's cluster is a Kubernetes
// cluster, whose project has no stacks, services or tasks (K8S-01).
func (p apiProject) isKubernetes() bool { return p.ClusterType == clusterKubernetes }

// hasCluster reports whether the project's type has a cluster: a Swarm's or
// a Kubernetes one's. A bare-metal or a database project (P44) has none,
// nor its pages: Cluster, what's deployed to it and webhooks. A bare-metal
// project has its servers' containers (P45) and its CI jobs (P46) instead.
func (p apiProject) hasCluster() bool {
	return p.ClusterType != typeBareMetal && p.ClusterType != typeDatabase
}

// isBareMetal reports whether the project is of servers in no cluster, whose
// containers (P45) and CI jobs (P46) it shows.
func (p apiProject) isBareMetal() bool { return p.ClusterType == typeBareMetal }

// isSwarm reports whether the project's cluster is a Docker Swarm, which
// alone has stacks, services and tasks.
func (p apiProject) isSwarm() bool { return p.hasCluster() && !p.isKubernetes() }

// isConnected reports whether the project's cluster is a Kubernetes cluster
// that exists already, with the workers inside it, and no server needed
// (K8S-11).
func (p apiProject) isConnected() bool {
	return p.isKubernetes() && p.ClusterSource == sourceConnected
}

// clusterName names the project's type: its label, or that of a connected
// Kubernetes cluster.
func (p apiProject) clusterName() string {
	if p.isConnected() {
		return "Kubernetes, connected"
	}
	return clusterLabel(p.ClusterType)
}

// orDash returns text, or "—" when it's "", as pages show an empty value.
func orDash(text string) string {
	if text == "" {
		return "—"
	}
	return text
}

// lineFeeds returns text, posted from a textarea, with its line breaks as
// LF: browsers post them as CRLF.
func lineFeeds(text string) string {
	return strings.ReplaceAll(text, "\r\n", "\n")
}

// projectRequest is the body of POST /projects, and of PATCH
// /projects/{id}, which takes no cluster type: it can't change.
type projectRequest struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	ClusterType string `json:"cluster_type,omitempty"`
	// ClusterSource is connected for a Kubernetes cluster that exists
	// already, or "" for the default, formed (K8S-11).
	ClusterSource string `json:"cluster_source,omitempty"`
	// ServerExec changes the project's server_exec setting, which takes
	// members.manage, or is "" to keep it (RUN-07, UI-39).
	ServerExec string `json:"server_exec,omitempty"`
}

// projects returns the projects that the signed-in user sees: those that
// they're a member of, or every project for an admin, in the order that
// they were created.
func (c *apiClient) projects() ([]apiProject, error) {
	return listAll[apiProject](c, "/projects")
}

// project returns the project with id. One that the user doesn't see is a
// 404 project_not_found, as one that doesn't exist.
func (c *apiClient) project(id string) (apiProject, error) {
	var p apiProject
	err := c.call(http.MethodGet, "/projects/"+url.PathEscape(id), nil, &p)
	return p, err
}

// createProject creates a project, whose owner the signed-in user becomes.
func (c *apiClient) createProject(in projectRequest) (apiProject, error) {
	var p apiProject
	err := c.call(http.MethodPost, "/projects", in, &p)
	return p, err
}

// updateProject changes the name and the description of the project with
// id.
func (c *apiClient) updateProject(id string, in projectRequest) error {
	return c.call(http.MethodPatch, "/projects/"+url.PathEscape(id), in, nil)
}

// deleteProject deletes the project with id, and everything in it, if
// confirm is its name.
func (c *apiClient) deleteProject(id, confirm string) error {
	q := url.Values{"confirm": {confirm}}
	return c.call(http.MethodDelete, "/projects/"+url.PathEscape(id)+"?"+q.Encode(), nil, nil)
}

// projectHandler is the handler of a project's page or form, which
// inProject calls with the viewer and the project.
type projectHandler func(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject)

// inProject returns the handler of a project's page or form, whose path
// has the project's ID, {id}, for signed-in users. It loads the viewer with
// what they may do in the project, and the project, which the page's frame
// shows, then calls h. A browser that isn't signed in goes to sign in, as
// signedIn's do, and a project that doesn't exist, or that the viewer
// doesn't see, is the 404 page.
func (s *server) inProject(h projectHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		v, err := s.loadViewer(r, id)
		switch {
		case err != nil:
			s.failPage(w, r, v, err)
			return
		case v == nil:
			s.toSignIn(w, r, false)
			return
		case v.mustEnroll:
			s.toEnrollment(w, r)
			return
		}
		proj, err := v.api.project(id)
		if err != nil {
			s.failPage(w, r, v, err)
			return
		}
		v.project = &proj
		h(w, r, v, proj)
	}
}

// inSwarmProject is inProject for the pages of a Swarm project's stacks,
// services and tasks: a project of another type has none, and they're the
// 404 page there (K8S-01).
func (s *server) inSwarmProject(h projectHandler) http.HandlerFunc {
	return s.inProject(func(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
		if !proj.isSwarm() {
			s.notFound(w, r, v)
			return
		}
		h(w, r, v, proj)
	})
}

// inClusterProject is inProject for the pages of a cluster of either type:
// a project of a type without one (P44) has none of them, and they're the
// 404 page there.
func (s *server) inClusterProject(h projectHandler) http.HandlerFunc {
	return s.inProject(func(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
		if !proj.hasCluster() {
			s.notFound(w, r, v)
			return
		}
		h(w, r, v, proj)
	})
}

// inBareMetalProject is inProject for the pages that only a bare-metal
// project has, its servers' containers (P45) and its CI jobs (P46): they're
// the 404 page in a project of another type.
func (s *server) inBareMetalProject(h projectHandler) http.HandlerFunc {
	return s.inProject(func(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
		if !proj.isBareMetal() {
			s.notFound(w, r, v)
			return
		}
		h(w, r, v, proj)
	})
}

// inKubernetesProject is inProject for the pages of a Kubernetes project's
// namespaces and resources: a project of another type has none, and they're
// the 404 page there (UI-37).
func (s *server) inKubernetesProject(h projectHandler) http.HandlerFunc {
	return s.inProject(func(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
		if !proj.isKubernetes() {
			s.notFound(w, r, v)
			return
		}
		h(w, r, v, proj)
	})
}

// switcher is the project switcher of a project's pages: the project that
// the page is in, and the viewer's other projects, in the list's order.
type switcher struct {
	current apiProject
	others  []apiProject
}

// newSwitcher returns the project switcher of v's project. Should the list
// of projects fail, the switcher has none of the others, and the page still
// renders: they're a shortcut, and All projects leads to them too.
func (s *server) newSwitcher(r *http.Request, v *viewer) *switcher {
	sw := &switcher{current: *v.project}
	projects, err := v.api.projects()
	if err != nil {
		s.log.Warn("can't list the projects of the project switcher", "path", r.URL.Path, "error", err.Error())
		return sw
	}
	for _, p := range projects {
		if p.ID != sw.current.ID {
			sw.others = append(sw.others, p)
		}
	}
	return sw
}

// platformNav is the side navigation of the pages that aren't in a
// project, in three sections (UI-45), each with the pages that perms let
// the viewer see, and left out without one: Operations has Projects, which
// is current on the list of projects, at "/", and on /projects/new,
// Alerts, with count, and Notes, the notes' board (UI-41), for everyone,
// then the platform's Variables, Playbooks and Git; Administration has
// Users, Invites, Roles, Platform notes and Audit log; and Documentation
// has Docs and Command line, for everyone.
func platformNav(perms myPermissions, count *navCount) []navSection {
	ops := []navItem{
		{label: "Projects", href: projectsPath, icon: iconFolders, below: "/projects"},
		{label: "Alerts", href: alertsPath, icon: iconWarningAltFilled, count: count},
		{label: "Notes", href: notesBoardPath, icon: iconNotebook},
	}
	if perms.can("platform_variables.manage") {
		ops = append(ops, navItem{label: "Variables", href: adminVariablesPath, icon: iconParameter})
	}
	if perms.can("platform_playbooks.manage") {
		ops = append(ops, navItem{label: "Playbooks", href: adminPlaybooksPath, icon: iconScript})
	}
	if perms.can("git_repositories.manage") {
		ops = append(ops, navItem{label: "Git", href: adminGitPath, icon: iconBranch})
	}
	var admin []navItem
	if perms.can("users.read") {
		admin = append(admin, navItem{label: "Users", href: usersPath, icon: iconGroup})
	}
	if perms.can("users.invite") {
		admin = append(admin, navItem{label: "Invites", href: invitesPath, icon: iconUserFollow})
	}
	if perms.can("roles.read") {
		admin = append(admin, navItem{label: "Roles", href: rolesPath, icon: iconUserRole})
	}
	if perms.can("settings.read") {
		admin = append(admin, navItem{label: "Single sign-on", href: adminSSOPath, icon: iconPassword})
	}
	if perms.can("platform_notes.read") {
		admin = append(admin, navItem{label: "Platform notes", href: adminNotesPath, icon: iconNotebook})
	}
	if perms.can("audit.read_all") {
		admin = append(admin, navItem{label: "Audit log", href: auditLogPath, icon: iconRecentlyViewed})
	}
	return withSections(nil,
		navSection{title: "Operations", items: ops},
		navSection{title: "Administration", items: admin},
		navSection{title: "Documentation", items: []navItem{
			{label: "Docs", href: docsPath, icon: iconBook},
			{label: "Command line", href: cliPath, icon: iconTerminal},
		}},
	)
}

// projectNav is the side navigation of the pages of proj: its overview, its
// alerts, for those who may read them, its inventory, its docs and its
// notes, for those who may read them; then the sections whose pages the viewer may use, each with the links of
// those pages. Provisioning has its SSH keys, its servers, its registries,
// its variables, its playbooks, their runs and its jobs (UI-52), for those
// who may see them, and
// Administration its members, for those who may see them, its services'
// webhooks, for those who may manage them, its audit log,
// for those who may read it, and its settings, for those who may change or
// delete it. Deployments has its stacks, in a Swarm project (K8S-01), or
// its namespaces and resources, in a Kubernetes project (UI-37), and
// Monitoring the cluster, whose page has its services' drawers, then the
// container sessions, and a bare-metal project's CI jobs (P46).
func projectNav(proj apiProject, perms myPermissions) []navSection {
	var provisioning, deployments, monitoring, admin []navItem
	if perms.canInProject("ssh_keys.read") {
		provisioning = append(provisioning, navItem{label: "SSH keys", href: proj.sshKeysPath(), icon: iconPassword})
	}
	if perms.canInProject("servers.read") {
		provisioning = append(provisioning, navItem{label: "Servers", href: proj.serversPath(), icon: iconBareMetalServer})
	}
	if perms.canInProject("servers.exec") {
		provisioning = append(provisioning, navItem{label: "Server commands", href: proj.serverCommandsPath(), icon: iconTerminal})
	}
	if perms.canInProject("registries.read") {
		provisioning = append(provisioning, navItem{label: "Registries", href: proj.registriesPath(), icon: iconContainerRegistry})
	}
	if perms.canInProject("variables.read") {
		provisioning = append(provisioning, navItem{label: "Variables", href: proj.variablesPath(), icon: iconParameter})
	}
	if perms.canInProject("playbooks.read") {
		provisioning = append(provisioning, navItem{label: "Playbooks", href: proj.playbooksPath(), icon: iconScript})
	}
	if perms.canInProject("playbook_runs.read") {
		provisioning = append(provisioning, navItem{label: "Runs", href: proj.runsPath(), icon: iconRun})
	}
	if perms.canInProject("jobs.read") {
		provisioning = append(provisioning, navItem{label: "Jobs", href: proj.jobsPath(), icon: iconRecentlyViewed})
	}
	if perms.canInProject("workers.read") {
		provisioning = append(provisioning, navItem{label: "Workers", href: proj.workersPath(), icon: iconEdgeNode})
	}
	if perms.canInProject("join_tokens.manage") {
		provisioning = append(provisioning, navItem{label: "Join tokens", href: proj.joinTokensPath(), icon: iconAPIKey})
	}
	switch {
	case proj.isKubernetes():
		// A Kubernetes project has namespaces and resources, never stacks
		// (UI-37); a deployment's page is below the project, not its
		// resource: Resources leads there as well.
		if perms.canInProject("namespaces.read") {
			deployments = append(deployments, navItem{label: "Namespaces", href: proj.namespacesPath(), icon: iconFolders})
		}
		if perms.canInProject("resources.read") {
			deployments = append(deployments, navItem{label: "Resources", href: proj.resourcesPath(), icon: iconLayers,
				below: projectPath(proj.ID) + "/deployments"})
		}
	case proj.isSwarm() && perms.canInProject("stacks.read"):
		// A deployment's page is below the project, not its stack: Stacks
		// leads there as well.
		deployments = append(deployments, navItem{label: "Stacks", href: proj.stacksPath(), icon: iconLayers,
			below: projectPath(proj.ID) + "/deployments"})
	}
	if proj.hasCluster() && perms.canInProject("monitoring.read") {
		// The services' drawers aren't below the cluster's page: Cluster
		// leads there as well.
		monitoring = append(monitoring,
			navItem{label: "Cluster", href: proj.clusterPath(), icon: iconNetwork4, below: projectPath(proj.ID) + "/services"})
	}
	if proj.isBareMetal() && perms.canInProject("monitoring.read") {
		monitoring = append(monitoring, navItem{label: "Containers", href: proj.containersPath(), icon: iconLayers})
	}
	if (proj.hasCluster() || proj.isBareMetal()) && perms.canInProject("container_sessions.create") {
		// A task's terminal is below the project, not the list: Container
		// sessions leads there as well; a service's is below Cluster's.
		monitoring = append(monitoring, navItem{label: "Container sessions", href: proj.containerSessionsPath(), icon: iconTerminal,
			below: projectPath(proj.ID) + "/tasks"})
	}
	if proj.isBareMetal() {
		// What the project's CI runners do (P46), which every member reads.
		monitoring = append(monitoring, navItem{label: "CI jobs", href: proj.ciJobsPath(), icon: iconBranch})
	}
	if perms.canInProject("members.read") {
		admin = append(admin, navItem{label: "Members", href: proj.membersPath(), icon: iconUserMultiple})
	}
	if proj.hasCluster() && perms.canInProject("webhooks.manage") {
		admin = append(admin, navItem{label: "Webhooks", href: proj.webhooksPath(), icon: iconWebhook})
	}
	if perms.canInProject("audit.read") {
		admin = append(admin, navItem{label: "Audit log", href: proj.auditLogPath(), icon: iconRecentlyViewed})
	}
	if perms.canInProject("project.update") || perms.canInProject("project.delete") || perms.canInProject("git_bindings.manage") {
		admin = append(admin, navItem{label: "Settings", href: proj.settingsPath(), icon: iconSettings})
	}
	first := []navItem{{label: "Overview", href: projectPath(proj.ID), icon: iconDashboard}}
	if perms.canInProject("alerts.read") {
		first = append(first, navItem{label: "Alerts", href: proj.alertsPath(), icon: iconWarningAltFilled})
	}
	first = append(first, navItem{label: "Inventory", href: proj.inventoryPath(), icon: iconReport},
		// The project's docs (UI-42), which every member reads.
		navItem{label: "Docs", href: projectDocsPath(proj.ID, ""), icon: iconBook, below: projectPath(proj.ID) + "/docs"})
	if perms.canInProject("notes.read") {
		// The project's notes (UI-41).
		first = append(first, navItem{label: "Notes", href: proj.notesPath(), icon: iconNotebook})
	}
	return withSections([]navSection{{items: first}},
		navSection{title: "Provisioning", items: provisioning},
		navSection{title: "Deployments", items: deployments},
		navSection{title: "Monitoring", items: monitoring},
		navSection{title: "Administration", items: admin},
	)
}

// withSections returns sections, followed by those of more that have
// links: a section without links that the viewer may use isn't shown.
func withSections(sections []navSection, more ...navSection) []navSection {
	for _, sec := range more {
		if len(sec.items) > 0 {
			sections = append(sections, sec)
		}
	}
	return sections
}

// projectListView is the list of projects: those that the viewer sees.
type projectListView struct {
	projects []apiProject
	// isAdmin says that the list has every project, and canCreate that
	// the viewer may create one.
	isAdmin, canCreate bool
	// alerts is the summary of the alerts that the viewer may read, of
	// every project, that fire or are pending (UI-45), or nil when there's
	// none.
	alerts *alertSummary
}

// intro is the line under the list's title.
func (v projectListView) intro() string {
	if v.isAdmin {
		return "Every project on the platform. As an admin, you act as an owner in each one."
	}
	return "The projects that you're a member of."
}

// empty is what the list says when it has no projects.
func (v projectListView) empty() string {
	switch {
	case v.isAdmin:
		return "There are no projects yet."
	case v.canCreate:
		return "You aren't a member of any project yet. Create one, or ask a project's owner to add you."
	}
	return "You aren't a member of any project yet. Ask a project's owner to add you."
}

// projectForm is the form of a project's name and description: Create
// project's, and the settings', which has the server_exec setting too.
type projectForm struct {
	name, description formField
	// serverExec is the settings' radio buttons of the server_exec
	// setting, which only the holders of members.manage change (UI-39).
	serverExec radioField
	// cluster is the cluster type's radio buttons, which only Create
	// project has (K8S-01, UI-37).
	cluster radioField
	// failed is what the form's post failed with, or nil.
	failed *alert
}

func newProjectForm(name, description string) projectForm {
	return projectForm{
		name: formField{
			id: "name", name: "name", label: "Name", kind: "text", value: name,
			autocomplete: "off", hint: "Up to 100 characters.", required: true,
		},
		description: formField{
			id: "description", name: "description", label: "Description", value: description,
			hint: "Optional. Up to 10,000 characters.",
		},
	}
}

// withCluster returns f with the radio buttons of the project's type, at
// clusterType, or Docker Swarm when it's "": each says what the project is
// for, and the group that the type can't change. A value that isn't one of
// theirs checks none, and is the group's error, rather than another type.
func (f projectForm) withCluster(clusterType string) projectForm {
	if clusterType == "" {
		clusterType = clusterSwarm
	}
	f.cluster = radioField{
		id: "cluster_type", name: "cluster_type", label: "Project type", value: clusterType,
		choices: []radioChoice{
			{value: clusterSwarm, label: clusterLabel(clusterSwarm),
				hint: "Deploys stacks, each a Compose file, to a Docker Swarm that swarm-cluster forms on the project's servers."},
			{value: clusterKubernetes, label: clusterLabel(clusterKubernetes),
				hint: "Deploys resources, files of Kubernetes objects, into the project's namespaces, on a cluster that " +
					"k3s-cluster forms with k3s on the project's servers."},
			{value: clusterConnected, label: "Connect an existing Kubernetes cluster",
				hint: "Deploys resources too, on a cluster that exists already, kubeadm's, RKE2's, " +
					"VKS's or a cloud's: its admin runs labctl cluster connect, and myLab's workers run inside it. The " +
					"project needs no server, and myLab never touches the cluster's nodes."},
			{value: typeBareMetal, label: clusterLabel(typeBareMetal),
				hint: "For servers that run containers with plain Docker, or host CI runners, each on its own, in no cluster. myLab manages " +
					"the servers, with playbooks, commands, vitals and alerts. It shows their containers, with logs, a terminal and a " +
					"restart, but never creates, starts, stops or deletes one. It also shows the CI jobs that GitHub and Forgejo send it."},
			{value: typeDatabase, label: clusterLabel(typeDatabase),
				hint: "For database servers alone, in no cluster. postgres-server makes one of them a PostgreSQL server, " +
					"with its backups."},
		},
		hint: "The project type can't change once the project exists.",
	}
	if !slices.ContainsFunc(f.cluster.choices, func(c radioChoice) bool { return c.value == clusterType }) {
		f.cluster.err = "Choose a project type."
	}
	return f
}

// overviewView is a project's overview: the project, and the viewer's roles
// in it, which an admin may not have.
type overviewView struct {
	project apiProject
	roles   []string
	isAdmin bool
	// alerts is the summary of the project's alerts that fire or are
	// pending (UI-44), or nil when there's none, or the viewer may not
	// read them.
	alerts *alertSummary
	// A connected cluster's (K8S-11): the workers inside it, for those who
	// may see them, and whether the viewer may connect it.
	connection *connectionView
	// firstSteps is how to set up a project without a cluster (P44) that has no
	// server yet, or nil.
	firstSteps *firstStepsView
	// notes are the notes about it (UI-41), or nil.
	notes *notesBoxView
}

// firstStepsView is the overview's part of a project without a cluster that has
// no server yet: what comes first, each step with its page for those who
// may open it.
type firstStepsView struct {
	database                    bool
	keys, server, install, runs string
}

// firstSteps returns the overview's first steps, or nil when the project has a
// server, or the viewer can't see whether it does.
func (s *server) firstSteps(v *viewer, proj apiProject) *firstStepsView {
	if !v.perms.canInProject("servers.read") {
		return nil
	}
	list, err := v.api.servers(proj.ID)
	if err != nil {
		s.log.Warn("can't list the servers for the project's overview", "error", err.Error())
		return nil
	}
	if len(list) > 0 {
		return nil
	}
	sv := &firstStepsView{database: proj.ClusterType == typeDatabase}
	if v.perms.canInProject("ssh_keys.read") {
		sv.keys = proj.sshKeysPath()
	}
	sv.server = proj.serversPath()
	if canInstallWorkers(v.perms) {
		sv.install = proj.installWorkersPath()
	}
	if v.perms.canInProject("playbooks.read") {
		sv.runs = proj.builtinPath("postgres-server")
	}
	return sv
}

// connectionView is a connected cluster's part of the overview: the active
// workers inside it, or why they're unknown, and the command that connects
// it, until one of them is connected (K8S-11).
type connectionView struct {
	workers []apiWorker
	// unknown says why the workers aren't shown, or is "".
	unknown    string
	canConnect bool
	command    string
}

// connected reports whether a worker inside the cluster is connected.
func (c connectionView) connected() bool {
	for _, w := range c.workers {
		if w.Connected {
			return true
		}
	}
	return false
}

// version returns the cluster's Kubernetes version, as a connected worker
// says, or "".
func (c connectionView) version() string {
	for _, w := range c.workers {
		if w.Connected && w.Facts != nil && w.Facts.Kubernetes.ServerVersion != "" {
			return w.Facts.Kubernetes.ServerVersion
		}
	}
	return ""
}

// settingsView is a project's settings: the form that changes its name,
// its description, and, for the holders of members.manage, its
// server_exec setting, which the others see, for those who may change
// it, and the way to delete it, for those who may.
type settingsView struct {
	project                         apiProject
	form                            projectForm
	canUpdate, canDelete, canManage bool
	// canGit is a holder of git_bindings.manage, who has the settings' Git
	// tab (UI-42).
	canGit bool
	// kinds is a Kubernetes project's cluster-scoped kinds (K8S-14), which
	// an admin, isAdmin, changes in its form, with what its post failed
	// with, kindsFailed, and the others see.
	kinds       formField
	isAdmin     bool
	kindsFailed *alert
}

func newSettingsView(v *viewer, proj apiProject) settingsView {
	sv := settingsView{
		project:   proj,
		canUpdate: v.perms.canInProject("project.update"),
		canDelete: v.perms.canInProject("project.delete"),
		canManage: v.perms.canInProject("members.manage"),
		canGit:    v.perms.canInProject("git_bindings.manage"),
		isAdmin:   v.perms.IsAdmin,
	}
	if proj.isKubernetes() {
		sv.kinds = clusterKindsField(clusterKindsText(proj.ClusterKinds))
	}
	sv.form = newProjectForm(proj.Name, proj.Description).withServerExec(proj.serverExecSetting())
	return sv
}

// withServerExec returns f with the radio buttons of the server_exec
// setting, at setting.
func (f projectForm) withServerExec(setting string) projectForm {
	if !slices.ContainsFunc(serverExecChoices, func(c radioChoice) bool { return c.value == setting }) {
		setting = serverExecOn
	}
	f.serverExec = radioField{
		id: "server_exec", name: "server_exec", label: "Server commands", value: setting, choices: serverExecChoices,
		hint: "Whether the members who hold servers.exec run commands on the project's servers, and how.",
	}
	return f
}

// serverExecHint says, beside the setting that the viewer can't change,
// who can.
func (v settingsView) serverExecHint() string {
	return "Only someone who holds members.manage, such as an owner, changes it."
}

// deleteView is the form that deletes a project once its name is typed,
// with what was typed, and what the post failed with.
type deleteView struct {
	project apiProject
	confirm formField
	failed  *alert
}

func newDeleteView(proj apiProject, confirm string) deleteView {
	return deleteView{
		project: proj,
		confirm: formField{
			id: "confirm", name: "confirm", label: "Type “" + proj.Name + "” to confirm", kind: "text",
			value: confirm, autocomplete: "off", required: true,
		},
	}
}

// projectsPath is the list of the projects that the viewer sees: the home
// page (UI-45), which UI-40 had moved to /projects.
const projectsPath = "/"

// projectList serves GET /: the projects that the viewer sees, with Create
// project for those who may create one, under the bar of their alerts.
func (s *server) projectList(w http.ResponseWriter, r *http.Request, v *viewer) {
	projects, err := v.api.projects()
	if err != nil {
		s.failPage(w, r, v, err)
		return
	}
	s.render(w, r, http.StatusOK, projectListPage(s.newPage(r, v, "Projects"), projectListView{
		projects:  projects,
		isAdmin:   v.perms.IsAdmin,
		canCreate: v.perms.can("projects.create"),
		alerts:    s.loadAlertSummary(v, "", alertsPath),
	}))
}

// toProjectList serves GET /projects, the list of projects from UI-40 to
// UI-45: it sends the browser home, where the list is now, so that links
// and bookmarks keep working.
func (s *server) toProjectList(w http.ResponseWriter, r *http.Request, _ *viewer) {
	http.Redirect(w, r, projectsPath, http.StatusMovedPermanently)
}

// newProject serves GET /projects/new: the form that creates a project.
func (s *server) newProject(w http.ResponseWriter, r *http.Request, v *viewer) {
	if !v.perms.can("projects.create") {
		s.notAllowed(w, r, v, createNotAllowed)
		return
	}
	s.render(w, r, http.StatusOK, newProjectPage(s.newPage(r, v, "Create project"), newProjectForm("", "").withCluster("")))
}

// createProject serves POST /projects/new: it creates a project of the type
// that the form chose, whose owner the viewer becomes, and sends the
// browser to it.
func (s *server) createProject(w http.ResponseWriter, r *http.Request, v *viewer) {
	form, ok := readForm(w, r)
	if !ok {
		return
	}
	f := newProjectForm(form.Get("name"), lineFeeds(form.Get("description"))).withCluster(form.Get("cluster_type"))
	if f.cluster.err != "" {
		f.failed = &alert{kind: noticeError, title: "Project not created.", message: fixBelow(1)}
		s.render(w, r, http.StatusUnprocessableEntity, newProjectPage(s.newPage(r, v, "Create project"), f))
		return
	}
	req := projectRequest{Name: f.name.value, Description: f.description.value, ClusterType: f.cluster.value}
	if f.cluster.value == clusterConnected {
		req.ClusterType, req.ClusterSource = clusterKubernetes, sourceConnected
	}
	proj, err := v.api.createProject(req)
	switch {
	case err == nil:
		s.setFlash(w, alert{kind: noticeSuccess, title: "Project created."})
		http.Redirect(w, r, projectPath(proj.ID), http.StatusSeeOther)
		return
	case isUnauthenticated(err):
		s.toSignIn(w, r, true)
		return
	case refused(err):
		s.failPage(w, r, v, err)
		return
	}
	var status int
	f.failed, status = s.formFailed(w, r, err, "Project not created.", &f.name, &f.description)
	s.render(w, r, status, newProjectPage(s.newPage(r, v, "Create project"), f))
}

// projectOverview serves GET /projects/{id}: the project, and the viewer's
// roles in it.
func (s *server) projectOverview(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	ov := overviewView{project: proj, isAdmin: v.perms.IsAdmin}
	if v.perms.canInProject("alerts.read") {
		ov.alerts = s.loadAlertSummary(v, proj.ID, proj.alertsPath())
	}
	if v.perms.Project != nil {
		ov.roles = v.perms.Project.Roles
	}
	if proj.isConnected() {
		ov.connection = s.connection(v, proj)
	}
	if !proj.hasCluster() {
		ov.firstSteps = s.firstSteps(v, proj)
	}
	// The platform's notes about the project, for those who read them (UI-41).
	if ov.notes = notesAbout(v, noteScope{}, "project", proj.ID, "this project", proj.Notes); ov.notes != nil {
		ov.notes.title = "Platform notes"
	}
	s.render(w, r, http.StatusOK, projectOverviewPage(s.newPage(r, v, "Overview"), ov))
}

// projectSettings serves GET /projects/{id}/settings: the form that changes
// the project's name and description, and its server_exec setting, which
// those who don't hold members.manage only see, for the holders of
// project.update, and the way to delete it, for those of project.delete. A
// holder of git_bindings.manage alone goes to the Git tab.
func (s *server) projectSettings(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	sv := newSettingsView(v, proj)
	if !sv.canUpdate && !sv.canDelete {
		if sv.canGit {
			// The Git tab is all that the viewer may open.
			http.Redirect(w, r, projectSettingsGitPath(proj.ID), http.StatusSeeOther) //nolint:gosec // G710: projectPath escapes the ID, so the path stays below /projects/ on this site.
			return
		}
		s.notAllowed(w, r, v, settingsNotAllowed)
		return
	}
	s.render(w, r, http.StatusOK, projectSettingsPage(s.newPage(r, v, "Settings"), sv))
}

// updateProject serves POST /projects/{id}/settings: it changes the
// project's name and description, and its server_exec setting, which only
// a holder of members.manage posts.
func (s *server) updateProject(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	form, ok := readForm(w, r)
	if !ok {
		return
	}
	sv := newSettingsView(v, proj)
	sv.form = newProjectForm(form.Get("name"), lineFeeds(form.Get("description"))).withServerExec(proj.serverExecSetting())
	req := projectRequest{Name: sv.form.name.value, Description: sv.form.description.value}
	// Only the holders of members.manage have the setting's radio
	// buttons: the API takes a change of it from them alone.
	if sv.canManage && form.Has("server_exec") {
		sv.form = sv.form.withServerExec(form.Get("server_exec"))
		req.ServerExec = sv.form.serverExec.value
	}
	err := v.api.updateProject(proj.ID, req)
	switch {
	case err == nil:
		s.setFlash(w, alert{kind: noticeSuccess, title: "Project saved."})
		http.Redirect(w, r, proj.settingsPath(), http.StatusSeeOther) //nolint:gosec // G710: projectPath escapes the ID, so the path stays below /projects/ on this site.
		return
	case isUnauthenticated(err):
		s.toSignIn(w, r, true)
		return
	case refused(err):
		s.failPage(w, r, v, err)
		return
	}
	var status int
	sv.form.failed, status = s.formFailed(w, r, err, "Project not saved.", &sv.form.name, &sv.form.description)
	s.render(w, r, status, projectSettingsPage(s.newPage(r, v, "Settings"), sv))
}

// deleteProjectForm serves GET /projects/{id}/settings/delete: the form
// that deletes the project, once its name is typed.
func (s *server) deleteProjectForm(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if !v.perms.canInProject("project.delete") {
		s.notAllowed(w, r, v, deleteNotAllowed)
		return
	}
	s.render(w, r, http.StatusOK, deleteProjectPage(s.newPage(r, v, "Delete project"), newDeleteView(proj, "")))
}

// deleteProject serves POST /projects/{id}/settings/delete: it deletes the
// project, and everything in it, if the name typed is the project's, and
// sends the browser to the list of projects. A delete guard, such as an
// active run, keeps the project, with a 409 that says why.
func (s *server) deleteProject(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	form, ok := readForm(w, r)
	if !ok {
		return
	}
	dv := newDeleteView(proj, strings.TrimSpace(form.Get("confirm")))
	err := v.api.deleteProject(proj.ID, dv.confirm.value)
	status := http.StatusUnprocessableEntity
	switch {
	case err == nil:
		s.setFlash(w, alert{kind: noticeSuccess, title: "Project deleted."})
		http.Redirect(w, r, projectsPath, http.StatusSeeOther)
		return
	case isUnauthenticated(err):
		s.toSignIn(w, r, true)
		return
	case refused(err):
		s.failPage(w, r, v, err)
		return
	case hasCode(err, "confirmation_mismatch"):
		dv.confirm.err = "That isn't the project's current name."
		dv.failed = &alert{kind: noticeError, title: "Project not deleted.", message: fixBelow(1)}
	case statusOf(err) == http.StatusConflict:
		e, _ := asAPIError(err)
		dv.failed = &alert{kind: noticeError, title: "Project not deleted.", message: sentence(e.detail)}
		status = http.StatusConflict
	default:
		dv.failed, status = s.formFailed(w, r, err, "Project not deleted.")
	}
	s.render(w, r, status, deleteProjectPage(s.newPage(r, v, "Delete project"), dv))
}

// connection returns a connected cluster's part of the overview (K8S-11):
// its active workers inside it, which need workers.read, and the command
// that connects it, for the holders of join_tokens.manage.
func (s *server) connection(v *viewer, proj apiProject) *connectionView {
	c := &connectionView{canConnect: v.perms.canInProject("join_tokens.manage"),
		command: "labctl cluster connect --project " + proj.ID + " --kubeconfig <file>"}
	if !v.perms.canInProject("workers.read") {
		c.unknown = workersNotAllowed
		return c
	}
	page, err := v.api.workers(proj.ID, workerFilter{status: "active"})
	if err != nil {
		s.log.Warn("can't list the workers of a connected cluster", "error", err.Error())
		c.unknown = "The workers can't be read now."
		return c
	}
	for _, w := range page.Items {
		if w.InCluster {
			c.workers = append(c.workers, w)
		}
	}
	return c
}
