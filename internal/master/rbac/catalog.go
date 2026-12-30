package rbac

// Permission is the name of a permission of the catalog (DESIGN §7.1), such
// as servers.read.
type Permission string

// Scope is where a permission applies, and where a role is granted: the
// whole platform, or one project.
type Scope string

// The scopes.
const (
	// ScopePlatform is the whole platform.
	ScopePlatform Scope = "platform"
	// ScopeProject is one project.
	ScopeProject Scope = "project"
)

// The permissions of the catalog, in its order.
const (
	ProjectsCreate          Permission = "projects.create"
	UsersRead               Permission = "users.read"
	UsersInvite             Permission = "users.invite"
	UsersManage             Permission = "users.manage"
	RolesRead               Permission = "roles.read"
	RolesManage             Permission = "roles.manage"
	AuditReadAll            Permission = "audit.read_all"
	PlatformPlaybooksManage Permission = "platform_playbooks.manage"
	PlatformVariablesManage Permission = "platform_variables.manage"
	AlertsReadAll           Permission = "alerts.read_all"
	GitRepositoriesManage   Permission = "git_repositories.manage"
	PlatformNotesRead       Permission = "platform_notes.read"
	PlatformNotesManage     Permission = "platform_notes.manage"
	SettingsRead            Permission = "settings.read"
	SettingsManage          Permission = "settings.manage"

	ProjectRead             Permission = "project.read"
	ProjectUpdate           Permission = "project.update"
	ProjectDelete           Permission = "project.delete"
	MembersRead             Permission = "members.read"
	MembersManage           Permission = "members.manage"
	AuditRead               Permission = "audit.read"
	SSHKeysRead             Permission = "ssh_keys.read"
	SSHKeysCreate           Permission = "ssh_keys.create"
	SSHKeysUpdate           Permission = "ssh_keys.update"
	SSHKeysDelete           Permission = "ssh_keys.delete"
	ServersRead             Permission = "servers.read"
	ServersCreate           Permission = "servers.create"
	ServersUpdate           Permission = "servers.update"
	ServersDelete           Permission = "servers.delete"
	ServersExec             Permission = "servers.exec"
	RegistriesRead          Permission = "registries.read"
	RegistriesCreate        Permission = "registries.create"
	RegistriesUpdate        Permission = "registries.update"
	RegistriesDelete        Permission = "registries.delete"
	VariablesRead           Permission = "variables.read"
	VariablesReadValues     Permission = "variables.read_values"
	VariablesCreate         Permission = "variables.create"
	VariablesUpdate         Permission = "variables.update"
	VariablesDelete         Permission = "variables.delete"
	PlaybooksRead           Permission = "playbooks.read"
	PlaybooksCreate         Permission = "playbooks.create"
	PlaybooksUpdate         Permission = "playbooks.update"
	PlaybooksDelete         Permission = "playbooks.delete"
	PlaybookRunsRead        Permission = "playbook_runs.read"
	PlaybookRunsExecute     Permission = "playbook_runs.execute"
	PlaybookRunsCancel      Permission = "playbook_runs.cancel"
	JobsRead                Permission = "jobs.read"
	JobsManage              Permission = "jobs.manage"
	JoinTokensManage        Permission = "join_tokens.manage" //nolint:gosec // G101: a permission's name, not a credential.
	WorkersRead             Permission = "workers.read"
	WorkersManage           Permission = "workers.manage"
	StacksRead              Permission = "stacks.read"
	StacksCreate            Permission = "stacks.create"
	StacksUpdate            Permission = "stacks.update"
	StacksDelete            Permission = "stacks.delete"
	StacksUndeploy          Permission = "stacks.undeploy"
	DeploymentsRead         Permission = "deployments.read"
	DeploymentsCreate       Permission = "deployments.create"
	DeploymentsCancel       Permission = "deployments.cancel"
	MonitoringRead          Permission = "monitoring.read"
	LogsRead                Permission = "logs.read"
	ContainerSessionsCreate Permission = "container_sessions.create"
	ContainerSessionsManage Permission = "container_sessions.manage"
	WebhooksManage          Permission = "webhooks.manage"
	NamespacesRead          Permission = "namespaces.read"
	NamespacesManage        Permission = "namespaces.manage"
	ResourcesRead           Permission = "resources.read"
	ResourcesCreate         Permission = "resources.create"
	ResourcesUpdate         Permission = "resources.update"
	ResourcesDelete         Permission = "resources.delete"
	ResourcesUndeploy       Permission = "resources.undeploy"
	AlertsRead              Permission = "alerts.read"
	// AlertsChecksManage is the catalog's only name of three parts, as
	// ALR-04 named it (decided with the user on 2026-12-15).
	AlertsChecksManage Permission = "alerts.checks.manage"
	GitBindingsManage  Permission = "git_bindings.manage"
	NotesRead          Permission = "notes.read"
	NotesManage        Permission = "notes.manage"
)

// Definition describes a permission of the catalog.
type Definition struct {
	Name  Permission
	Scope Scope
	// Description says what the permission grants.
	Description string
	// Sensitive permissions are root-equivalent or destructive: their
	// denials are audited, and no other permission implies them.
	Sensitive bool
	// Restricted permissions belong only to the built-in admin role: no
	// other role may hold them.
	Restricted bool
}

// catalog is the permission catalog: DESIGN §7.1's table, in its order. A
// golden test keeps it the same as testdata/catalog.golden, and another as
// the table, so that changing it means changing both in the same PR.
var catalog = []Definition{
	{Name: ProjectsCreate, Scope: ScopePlatform, Description: "Create projects. The creator becomes the project's owner."},
	{Name: UsersRead, Scope: ScopePlatform, Description: "List and read users."},
	{Name: UsersInvite, Scope: ScopePlatform, Description: "Create, list, revoke and resend invites."},
	{Name: UsersManage, Scope: ScopePlatform, Description: "Disable, enable and remove users, revoke their sessions, and change their platform roles."},
	{Name: RolesRead, Scope: ScopePlatform, Description: "Read role definitions."},
	{Name: RolesManage, Scope: ScopePlatform, Description: "Create, update and delete roles.", Restricted: true},
	{Name: AuditReadAll, Scope: ScopePlatform, Description: "Read the whole audit log."},
	{Name: PlatformPlaybooksManage, Scope: ScopePlatform, Description: "Create, update, delete and validate platform playbooks, which every project can run, and detach them from git or attach them again.", Sensitive: true, Restricted: true},
	{Name: PlatformVariablesManage, Scope: ScopePlatform, Description: "Create, read, update and delete platform variables, which every project can use.", Sensitive: true, Restricted: true},
	{Name: AlertsReadAll, Scope: ScopePlatform, Description: "See every project's alerts, deleted projects' too, and their history."},
	{Name: GitRepositoriesManage, Scope: ScopePlatform, Description: "Connect, change, sync and delete the git repositories that myLab follows, read their webhooks' deliveries, bind their folders to the platform's docs, and see every binding.", Restricted: true},
	{Name: PlatformNotesRead, Scope: ScopePlatform, Description: "Read the platform's notes, which reference its variables, playbooks, users and projects, and the projects' workers and join tokens, and their timelines."},
	{Name: PlatformNotesManage, Scope: ScopePlatform, Description: "Create, change, mark done, archive, reopen and delete the platform's notes."},
	{Name: SettingsRead, Scope: ScopePlatform, Description: "Read the platform's settings: its OpenID Connect providers, without their client secrets."},
	{Name: SettingsManage, Scope: ScopePlatform, Description: "Change the platform's settings: create, update and delete its OpenID Connect providers, which decide who signs in as whom.", Sensitive: true, Restricted: true},

	{Name: ProjectRead, Scope: ScopeProject, Description: "See the project. Every project role includes it."},
	{Name: ProjectUpdate, Scope: ScopeProject, Description: "Rename the project and change its description."},
	{Name: ProjectDelete, Scope: ScopeProject, Description: "Delete the project.", Sensitive: true},
	{Name: MembersRead, Scope: ScopeProject, Description: "List the project's members and their roles."},
	{Name: MembersManage, Scope: ScopeProject, Description: "Grant, change and revoke project roles."},
	{Name: AuditRead, Scope: ScopeProject, Description: "Read the project's audit events."},
	{Name: SSHKeysRead, Scope: ScopeProject, Description: "List and read SSH keys. Private keys are never readable."},
	{Name: SSHKeysCreate, Scope: ScopeProject, Description: "Create SSH keys."},
	{Name: SSHKeysUpdate, Scope: ScopeProject, Description: "Update SSH keys."},
	{Name: SSHKeysDelete, Scope: ScopeProject, Description: "Delete SSH keys."},
	{Name: ServersRead, Scope: ScopeProject, Description: "List and read servers, and ping them."},
	{Name: ServersCreate, Scope: ScopeProject, Description: "Create servers."},
	{Name: ServersUpdate, Scope: ScopeProject, Description: "Update servers, and accept a server's changed host key."},
	{Name: ServersDelete, Scope: ScopeProject, Description: "Delete servers."},
	{Name: ServersExec, Scope: ScopeProject, Description: "Run commands on the project's servers over SSH, as root unless the command asks otherwise, and list your own.", Sensitive: true},
	{Name: RegistriesRead, Scope: ScopeProject, Description: "List and read registries, and test a saved registry."},
	{Name: RegistriesCreate, Scope: ScopeProject, Description: "Create registries, and test credentials before saving them."},
	{Name: RegistriesUpdate, Scope: ScopeProject, Description: "Update registries."},
	{Name: RegistriesDelete, Scope: ScopeProject, Description: "Delete registries."},
	{Name: VariablesRead, Scope: ScopeProject, Description: "List variables and read their metadata."},
	{Name: VariablesReadValues, Scope: ScopeProject, Description: "Read the values of non-secret variables."},
	{Name: VariablesCreate, Scope: ScopeProject, Description: "Create variables."},
	{Name: VariablesUpdate, Scope: ScopeProject, Description: "Update variables."},
	{Name: VariablesDelete, Scope: ScopeProject, Description: "Delete variables."},
	{Name: PlaybooksRead, Scope: ScopeProject, Description: "List and read playbooks, and validate a playbook without saving it."},
	{Name: PlaybooksCreate, Scope: ScopeProject, Description: "Create playbooks."},
	{Name: PlaybooksUpdate, Scope: ScopeProject, Description: "Update playbooks, and detach them from git or attach them again."},
	{Name: PlaybooksDelete, Scope: ScopeProject, Description: "Delete playbooks."},
	{Name: PlaybookRunsRead, Scope: ScopeProject, Description: "List playbook runs and read their output."},
	{Name: PlaybookRunsExecute, Scope: ScopeProject, Description: "Start playbook runs and dry runs.", Sensitive: true},
	{Name: PlaybookRunsCancel, Scope: ScopeProject, Description: "Cancel playbook runs."},
	{Name: JobsRead, Scope: ScopeProject, Description: "List and read jobs, the project's playbooks on a schedule, without their extra vars' values."},
	{Name: JobsManage, Scope: ScopeProject, Description: "Create, change, pause, resume and delete jobs, and read their extra vars' values: creating, changing and resuming a job also needs playbook_runs.execute, and makes you the owner whose permissions its runs use; approving its playbook's content, as a creation does, needs playbooks.read for a project's playbook.", Sensitive: true},
	{Name: JoinTokensManage, Scope: ScopeProject, Description: "Create, list and revoke join tokens.", Sensitive: true},
	{Name: WorkersRead, Scope: ScopeProject, Description: "Read workers, their status and their vitals."},
	{Name: WorkersManage, Scope: ScopeProject, Description: "Revoke and delete workers."},
	{Name: StacksRead, Scope: ScopeProject, Description: "List and read stacks and their revisions."},
	{Name: StacksCreate, Scope: ScopeProject, Description: "Create stacks."},
	{Name: StacksUpdate, Scope: ScopeProject, Description: "Update stacks: create revisions, restore them, and detach the stacks from git or attach them again."},
	{Name: StacksDelete, Scope: ScopeProject, Description: "Delete stack definitions."},
	{Name: StacksUndeploy, Scope: ScopeProject, Description: "Remove a stack from the cluster.", Sensitive: true},
	{Name: DeploymentsRead, Scope: ScopeProject, Description: "Read the deployment history and the deployments' output."},
	{Name: DeploymentsCreate, Scope: ScopeProject, Description: "Deploy stacks, and restore a revision and deploy it.", Sensitive: true},
	{Name: DeploymentsCancel, Scope: ScopeProject, Description: "Cancel deployments."},
	{Name: MonitoringRead, Scope: ScopeProject, Description: "See the live cluster: its nodes, stacks, services and tasks, and the overview."},
	{Name: LogsRead, Scope: ScopeProject, Description: "Read service logs: live, from history, and as a download."},
	{Name: ContainerSessionsCreate, Scope: ScopeProject, Description: "Open container sessions, and list and end your own.", Sensitive: true},
	{Name: ContainerSessionsManage, Scope: ScopeProject, Description: "List and end everyone's container sessions."},
	{Name: WebhooksManage, Scope: ScopeProject, Description: "Create, rotate, list and revoke the services' webhook URLs; creating and rotating also needs deployments.create.", Sensitive: true},
	{Name: NamespacesRead, Scope: ScopeProject, Description: "List and read a Kubernetes project's namespaces."},
	{Name: NamespacesManage, Scope: ScopeProject, Description: "Create, change and delete a Kubernetes project's namespaces; deleting one deletes everything in it.", Sensitive: true},
	{Name: ResourcesRead, Scope: ScopeProject, Description: "List and read a Kubernetes project's resources, their revisions and objects, and validate files."},
	{Name: ResourcesCreate, Scope: ScopeProject, Description: "Create a Kubernetes project's resources."},
	{Name: ResourcesUpdate, Scope: ScopeProject, Description: "Save, and restore, a Kubernetes project's resources' revisions, change their descriptions and default namespaces, and detach them from git or attach them again."},
	{Name: ResourcesDelete, Scope: ScopeProject, Description: "Delete a Kubernetes project's resources."},
	{Name: ResourcesUndeploy, Scope: ScopeProject, Description: "Remove a Kubernetes project's resources' objects from the cluster.", Sensitive: true},
	{Name: AlertsRead, Scope: ScopeProject, Description: "See the project's alerts and their history, as a list and as a live stream."},
	{Name: AlertsChecksManage, Scope: ScopeProject, Description: "Create and delete the project's custom checks, which raise alerts: a command check needs servers.exec too."},
	{Name: GitBindingsManage, Scope: ScopeProject, Description: "Bind the project's folder of a git repository to the project, turn the binding's auto-deploy on or off, and pause, resume and delete the binding; and connect a bare-metal project to forges whose CI jobs it shows."},
	{Name: NotesRead, Scope: ScopeProject, Description: "Read the project's notes, with the names of the resources that they reference which you may read too, and their timelines."},
	{Name: NotesManage, Scope: ScopeProject, Description: "Create, change, mark done, archive, reopen and delete the project's notes."},
}

// byName indexes the catalog by name.
var byName = func() map[Permission]int {
	m := make(map[Permission]int, len(catalog))
	for i, d := range catalog {
		m[d.Name] = i
	}
	return m
}()

// Catalog returns the permission catalog, in the order of DESIGN §7.1.
func Catalog() []Definition {
	return append([]Definition(nil), catalog...)
}

// Lookup returns the definition of the permission called name, and whether
// the catalog has it.
func Lookup(name Permission) (Definition, bool) {
	i, ok := byName[name]
	if !ok {
		return Definition{}, false
	}
	return catalog[i], true
}

// InScope returns the permissions of the scope, in catalog order.
func InScope(s Scope) []Permission {
	var ps []Permission
	for _, d := range catalog {
		if d.Scope == s {
			ps = append(ps, d.Name)
		}
	}
	return ps
}

// set is a set of permissions of the catalog. Once it's built, it doesn't
// change, so that the cache can share it.
type set map[Permission]struct{}

// has reports whether the set holds p.
func (s set) has(p Permission) bool {
	_, ok := s[p]
	return ok
}

// sorted returns the permissions of the set in catalog order.
func (s set) sorted() []Permission {
	var ps []Permission
	for _, d := range catalog {
		if s.has(d.Name) {
			ps = append(ps, d.Name)
		}
	}
	return ps
}
