package audit

import (
	"fmt"
	"regexp"
	"slices"
)

// Action names what an event records: <object>.<verb>, such as
// auth.signed_in.
type Action string

// actions is every action, in the order of their definitions.
var actions []Action

// actionName is the form of an action's name.
var actionName = regexp.MustCompile(`^[a-z][a-z_]*\.[a-z][a-z_]*$`)

// action defines the action name. It panics, when the package loads, on a
// malformed or duplicate name.
func action(name string) Action {
	a := Action(name)
	if !actionName.MatchString(name) || slices.Contains(actions, a) {
		panic(fmt.Sprintf("audit: malformed or duplicate action %q", name))
	}
	actions = append(actions, a)
	return a
}

// The actions of DESIGN §6.5, its one list. Recording any other action
// fails: a ticket that records a new one defines it here, and adds it to
// DESIGN §6.5, which TestActionsMatchDesign keeps in step.
var (
	// Accounts and access.

	SetupAdminCreated   = action("setup.admin_created")
	AuthSignedIn        = action("auth.signed_in")
	AuthSignInFailed    = action("auth.sign_in_failed")
	AuthSignedOut       = action("auth.signed_out")
	SessionRevoked      = action("session.revoked")
	TokenCreated        = action("token.created")
	TokenRevoked        = action("token.revoked")
	DeviceLoginApproved = action("device_login.approved")
	DeviceLoginDenied   = action("device_login.denied")
	InviteCreated       = action("invite.created")
	InviteRevoked       = action("invite.revoked")
	InviteResent        = action("invite.resent")
	InviteAccepted      = action("invite.accepted")
	UserUpdated         = action("user.updated")
	UserDisabled        = action("user.disabled")
	UserRemoved         = action("user.removed")
	UserPasswordChanged = action("user.password_changed")
	UserPasswordReset   = action("user.password_reset")
	// MFA (LATER-05).
	AuthMFAFailed               = action("auth.mfa_failed")
	AuthMFALocked               = action("auth.mfa_locked")
	MFAEnrolled                 = action("mfa.enrolled")
	MFADisabled                 = action("mfa.disabled")
	MFAReset                    = action("mfa.reset")
	MFARecoveryCodeUsed         = action("mfa.recovery_code_used")
	MFARecoveryCodesRegenerated = action("mfa.recovery_codes_regenerated")
	// Single sign-on (LATER-06).
	OIDCProviderCreated = action("oidc_provider.created")
	OIDCProviderUpdated = action("oidc_provider.updated")
	OIDCProviderDeleted = action("oidc_provider.deleted")
	UserOIDCLinked      = action("user.oidc_linked")
	UserOIDCUnlinked    = action("user.oidc_unlinked")
	RoleCreated         = action("role.created")
	RoleUpdated         = action("role.updated")
	RoleDeleted         = action("role.deleted")
	RoleBindingGranted  = action("role_binding.granted")
	RoleBindingRevoked  = action("role_binding.revoked")
	// AuthzDenied records a denial of a sensitive permission (DESIGN §7).
	AuthzDenied = action("authz.denied")

	// Projects and resources.

	ProjectCreated          = action("project.created")
	ProjectUpdated          = action("project.updated")
	ProjectDeleted          = action("project.deleted")
	SSHKeyCreated           = action("ssh_key.created")
	SSHKeyUpdated           = action("ssh_key.updated")
	SSHKeyDeleted           = action("ssh_key.deleted")
	ServerCreated           = action("server.created")
	ServerUpdated           = action("server.updated")
	ServerDeleted           = action("server.deleted")
	ServerHostKeyRecorded   = action("server.host_key_recorded")
	ServerHostKeyAccepted   = action("server.host_key_accepted")
	RegistryCreated         = action("registry.created")
	RegistryUpdated         = action("registry.updated")
	RegistryDeleted         = action("registry.deleted")
	RegistryTested          = action("registry.tested")
	VariableCreated         = action("variable.created")
	VariableUpdated         = action("variable.updated")
	VariableDeleted         = action("variable.deleted")
	PlaybookCreated         = action("playbook.created")
	PlaybookUpdated         = action("playbook.updated")
	PlaybookDeleted         = action("playbook.deleted")
	PlatformPlaybookCreated = action("platform_playbook.created")
	PlatformPlaybookUpdated = action("platform_playbook.updated")
	PlatformPlaybookDeleted = action("platform_playbook.deleted")
	PlatformVariableCreated = action("platform_variable.created")
	PlatformVariableUpdated = action("platform_variable.updated")
	PlatformVariableDeleted = action("platform_variable.deleted")
	// Playbooks from git (GIT-02): a user detached one, or attached it again.
	PlaybookDetached         = action("playbook.detached")
	PlaybookAttached         = action("playbook.attached")
	PlatformPlaybookDetached = action("platform_playbook.detached")
	PlatformPlaybookAttached = action("platform_playbook.attached")
	// Notes (NOTE-01), a project's or the platform's.
	NoteCreated  = action("note.created")
	NoteUpdated  = action("note.updated")
	NoteDone     = action("note.done")
	NoteArchived = action("note.archived")
	NoteReopened = action("note.reopened")
	NoteDeleted  = action("note.deleted")

	// Operations.

	PlaybookRunStarted   = action("playbook_run.started")
	PlaybookRunCancelled = action("playbook_run.cancelled")
	PlaybookRunFinished  = action("playbook_run.finished")
	JobCreated           = action("job.created")
	JobUpdated           = action("job.updated")
	JobDeleted           = action("job.deleted")
	JobPaused            = action("job.paused")
	JobResumed           = action("job.resumed")
	JobRunRequested      = action("job.run_requested")
	JobFireRefused       = action("job.fire_refused")
	JoinTokenCreated     = action("join_token.created")
	JoinTokenRevoked     = action("join_token.revoked")
	WorkerRegistered     = action("worker.registered")
	WorkerRevoked        = action("worker.revoked")
	WorkerRejected       = action("worker.rejected")
	StackCreated         = action("stack.created")
	StackUpdated         = action("stack.updated")
	StackDeleted         = action("stack.deleted")
	StackRevisionCreated = action("stack.revision_created")
	StackUndeployed      = action("stack.undeployed")
	// Stacks and resources from git (GIT-03): a user detached one, or
	// attached it again.
	StackDetached              = action("stack.detached")
	StackAttached              = action("stack.attached")
	DeploymentStarted          = action("deployment.started")
	DeploymentCancelled        = action("deployment.cancelled")
	DeploymentFinished         = action("deployment.finished")
	ContainerSessionOpened     = action("container_session.opened")
	ContainerSessionClosed     = action("container_session.closed")
	ContainerRestarted         = action("container.restarted")
	ServerExecStarted          = action("server_exec.started")
	ServerExecEnded            = action("server_exec.ended")
	WebhookTokenCreated        = action("webhook_token.created")
	WebhookTokenRotated        = action("webhook_token.rotated")
	WebhookTokenRevoked        = action("webhook_token.revoked")
	NamespaceCreated           = action("namespace.created")
	NamespaceUpdated           = action("namespace.updated")
	NamespaceDeleted           = action("namespace.deleted")
	ResourceCreated            = action("resource.created")
	ResourceUpdated            = action("resource.updated")
	ResourceDeleted            = action("resource.deleted")
	ResourceRevisionCreated    = action("resource.revision_created")
	ResourceRevisionRestored   = action("resource.revision_restored")
	ResourceUndeployed         = action("resource.undeployed")
	ResourceDetached           = action("resource.detached")
	ResourceAttached           = action("resource.attached")
	AlertCheckCreated          = action("alert_check.created")
	AlertCheckUpdated          = action("alert_check.updated")
	AlertCheckDeleted          = action("alert_check.deleted")
	AlertCheckRunRequested     = action("alert_check.run_requested")
	GitRepositoryCreated       = action("git_repository.created")
	GitRepositoryUpdated       = action("git_repository.updated")
	GitRepositoryDeleted       = action("git_repository.deleted")
	GitWebhookSecretRotated    = action("git_repository.webhook_secret_rotated")
	GitHostKeyRecorded         = action("git_repository.host_key_recorded")
	GitHostKeyAccepted         = action("git_repository.host_key_accepted")
	GitRepositorySynced        = action("git_repository.synced")
	GitBindingCreated          = action("git_binding.created")
	GitBindingPaused           = action("git_binding.paused")
	GitBindingResumed          = action("git_binding.resumed")
	GitBindingUpdated          = action("git_binding.updated")
	GitBindingDeleted          = action("git_binding.deleted")
	CIConnectionCreated        = action("ci_connection.created")
	CIConnectionUpdated        = action("ci_connection.updated")
	CIConnectionSecretReplaced = action("ci_connection.secret_replaced")
	CIConnectionDeleted        = action("ci_connection.deleted")
	AnsibleCollectionInstalled = action("ansible.collection_installed")
	AnsibleCollectionRemoved   = action("ansible.collection_removed")
	AnsiblePythonInstalled     = action("ansible.python_installed")
	AnsiblePythonRemoved       = action("ansible.python_removed")
	MailFailed                 = action("mail.failed")
)

// Actions returns every action, in the order of their definitions.
func Actions() []Action {
	return slices.Clone(actions)
}

// Valid reports whether a is one of the actions.
func (a Action) Valid() bool {
	return slices.Contains(actions, a)
}
