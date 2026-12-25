package labctl

// The columns of GitOps' commands (GIT-01).
var (
	gitRepoCols = cols("NAME name, URL url, BRANCH branch, AUTH auth, LAST_COMMIT last_commit, LAST_ERROR last_error_code, " +
		"NEW_HOST_KEY pending_host_key.fingerprint, ID id")
	gitRepoInfo = cols("Name name, ID id, URL url, Branch branch, Auth auth, Deploy_key deploy_key, HTTPS_user https_username, " +
		"Insecure insecure, Webhook_URL webhook_url, Poll_(s) poll_interval_seconds, " +
		"Host_key host_key.fingerprint, New_host_key pending_host_key.fingerprint, Next_poll next_poll_at, " +
		"Last_sync last_sync_at, Last_commit last_commit, Last_error last_error, Created created_at")
	// gitSecretInfo is a repository with its webhook's secret, which only
	// its creation and a rotation show.
	gitSecretInfo = append(cols("Webhook_secret webhook_secret"), gitRepoInfo...)
	gitSyncInfo   = cols("OK ok, Commit commit, Unchanged unchanged, Trigger trigger, Error_code error_code, Error error, " +
		"Started started_at, Ended ended_at")
	gitBindingCols = cols("KIND kind, PROJECT project_id, PATH path, STATUS status, LAST_COMMIT last_commit, FILES file_count, " +
		"REPOSITORY repository_id, ID id")
	gitBindingInfo = cols("ID id, Kind kind, Repository repository_id, Project project_id, Path path, User user_id, " +
		"Status status, Reason reason, Auto-deploy auto_deploy, Auto-deploy_paused auto_deploy_paused, " +
		"Last_commit last_commit, Last_synced last_synced_at, Last_error last_error, Files file_count, Created created_at")
	gitFileCols     = cols("PATH path, SIZE size, HASH hash, COMMIT commit, CHANGED changed_at")
	gitDeliveryCols = cols("RECEIVED received_at, FORGE forge, EVENT event, REF ref, OUTCOME outcome, REASON reason, " +
		"STATUS status, IP ip, ID id")
)

// gitCommands are GitOps' commands (GIT-01): the repositories, the
// bindings, and the webhooks' deliveries.
func gitCommands() *command {
	repo := []arg{{"repository", "repository_id", "git-repository"}}
	return group("git", "GitOps: the git repositories that myLab follows, and the bindings that map their folders into it",
		group("repo", "The git repositories, which an admin connects",
			spec{name: "list", op: "list-git-repositories", cols: gitRepoCols}.command(),
			spec{name: "get", op: "get-git-repository", args: repo, cols: gitRepoInfo}.command(),
			spec{name: "create", op: "create-git-repository", cols: gitSecretInfo, check: "labctl git repo list",
				doc: "Its webhook_secret is shown only now: give it to the forge's webhook, with the webhook_url."}.command(),
			spec{name: "update", op: "update-git-repository", args: repo, cols: gitRepoInfo, check: "labctl git repo get"}.command(),
			spec{name: "sync", op: "sync-git-repository", args: repo, cols: gitSyncInfo}.command(),
			group("host-key", "The repository's SSH host key",
				spec{name: "accept", op: "accept-git-host-key", args: repo, cols: gitRepoInfo, check: "labctl git repo get"}.command()),
			spec{name: "rotate-secret", op: "rotate-git-webhook-secret", args: repo, cols: gitSecretInfo,
				check: "labctl git repo get"}.command(),
			spec{name: "delete", op: "delete-git-repository", args: repo, done: "Repository deleted."}.command(),
		),
		group("binding", "The project's binding of a git repository's folder, and every binding that you see",
			spec{name: "list", op: "list-git-bindings", cols: gitBindingCols}.command(),
			spec{name: "get", op: "get-git-binding", cols: gitBindingInfo}.command(),
			spec{name: "create", op: "create-git-binding", cols: gitBindingInfo, check: "labctl git binding get"}.command(),
			spec{name: "update", op: "update-git-binding", cols: gitBindingInfo, check: "labctl git binding get",
				doc: "--auto-deploy deploys each revision of a stack or a resource that the binding's syncs write, and " +
					"--auto-deploy=false stops it. Turning it on needs your deployments.create in the project too."}.command(),
			spec{name: "pause", op: "pause-git-binding", cols: gitBindingInfo}.command(),
			spec{name: "resume", op: "resume-git-binding", cols: gitBindingInfo}.command(),
			spec{name: "files", op: "list-git-binding-files", cols: gitFileCols}.command(),
			spec{name: "sync", op: "sync-git-binding", cols: gitSyncInfo}.command(),
			spec{name: "delete", op: "delete-git-binding", done: "Binding deleted."}.command(),
		),
		platformBindingCommands("docs", "The binding of the company's docs, an admin's"),
		platformBindingCommands("playbooks", "The binding of the platform's playbooks"),
		group("delivery", "The deliveries to a git repository's webhook",
			spec{name: "list", op: "list-git-deliveries", args: repo, cols: gitDeliveryCols}.command(),
		),
	)
}

// platformBindingCommands are the commands of the platform's binding of the
// kind: docs or playbooks.
func platformBindingCommands(kind, summary string) *command {
	ref := "labctl git " + kind + "-binding get"
	return group(kind+"-binding", summary,
		spec{name: "get", op: "get-git-" + kind + "-binding", cols: gitBindingInfo}.command(),
		spec{name: "create", op: "create-git-" + kind + "-binding", cols: gitBindingInfo, check: ref}.command(),
		spec{name: "pause", op: "pause-git-" + kind + "-binding", cols: gitBindingInfo}.command(),
		spec{name: "resume", op: "resume-git-" + kind + "-binding", cols: gitBindingInfo}.command(),
		spec{name: "files", op: "list-git-" + kind + "-binding-files", cols: gitFileCols}.command(),
		spec{name: "sync", op: "sync-git-" + kind + "-binding", cols: gitSyncInfo}.command(),
		spec{name: "delete", op: "delete-git-" + kind + "-binding", done: "Binding deleted."}.command(),
	)
}
