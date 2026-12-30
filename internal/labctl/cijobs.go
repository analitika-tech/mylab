package labctl

// The columns of the CI jobs' commands (P46).
var (
	ciRunCols = cols("REPOSITORY repository, WORKFLOW workflow, BRANCH branch, EVENT event, STATUS status, RESULT result, " +
		"JOBS_DONE jobs_done, JOBS jobs_total, STARTED started_at, TOOK_(s) duration_seconds, ID id")
	ciRunInfo = cols("ID id, Forge forge, Connection connection.name, Repository repository, Workflow workflow, Branch branch, " +
		"Event event, Attempt attempt, Status status, Result result, Jobs jobs_total, Jobs_done jobs_done, Started started_at, " +
		"Ended ended_at, Took_(s) duration_seconds, Times_approximate times_approximate, URL url, First_heard_of created_at, " +
		"Last_heard_of updated_at")
	ciJobCols = cols("NAME name, ATTEMPT attempt, SUPERSEDED superseded, STATUS status, RESULT result, RUNNER runner, LABELS labels, " +
		"STARTED started_at, TOOK_(s) duration_seconds, URL url, ID id")
	ciConnectionCols = cols("NAME name, FORGE forge, FORGE_URL forge_url, STATUS status, LAST_DELIVERY last_delivery_at, " +
		"LAST_PROBLEM last_problem, ID id")
	ciConnectionInfo = cols("Name name, ID id, Forge forge, Forge_URL forge_url, Webhook_URL webhook_url, Status status, " +
		"Last_delivery last_delivery_at, Last_event last_event, Last_job last_job_at, Last_problem last_problem, " +
		"Last_problem_at last_problem_at, Secret_changed secret_changed_at, Created created_at")
	// ciSecretInfo is a connection with its webhook's secret, which only its
	// creation and a replacement show.
	ciSecretInfo = append(cols("Webhook_secret webhook_secret"), ciConnectionInfo...)
)

// ciJobCommands are the commands of a bare-metal project's CI jobs (P46):
// the runs that its connections' webhooks told of, and the connections.
func ciJobCommands() *command {
	run := []arg{{"run", "run_id", ""}}
	connection := []arg{{"connection", "connection_id", "ci-connection"}}
	return group("ci-jobs", "CI jobs: what GitHub's and Forgejo's runners do for a bare-metal project, from the forges' webhooks",
		group("run", "The runs of the forges' workflows, and their jobs",
			spec{name: "list", op: "list-ci-runs", cols: ciRunCols}.command(),
			spec{name: "get", op: "get-ci-run", args: run, cols: ciRunInfo}.command(),
			spec{name: "jobs", op: "list-ci-jobs", args: run, cols: ciJobCols,
				doc: "The attempts that a rerun replaced come last, as superseded. --json has each job's steps too, where the forge sends them."}.command(),
		),
		group("connection", "The webhooks through which the forges tell of their jobs",
			spec{name: "list", op: "list-ci-connections", cols: ciConnectionCols}.command(),
			spec{name: "get", op: "get-ci-connection", args: connection, cols: ciConnectionInfo}.command(),
			spec{name: "create", op: "create-ci-connection", cols: ciSecretInfo, check: "labctl ci-jobs connection list",
				doc: "Its webhook_secret is shown only now: give it to the forge's webhook, with the webhook_url."}.command(),
			spec{name: "update", op: "update-ci-connection", args: connection, cols: ciConnectionInfo,
				check: "labctl ci-jobs connection get"}.command(),
			spec{name: "replace-secret", op: "replace-ci-connection-secret", args: connection, cols: ciSecretInfo,
				check: "labctl ci-jobs connection get"}.command(),
			spec{name: "delete", op: "delete-ci-connection", args: connection, done: "Connection deleted, with its runs."}.command(),
		),
	)
}
