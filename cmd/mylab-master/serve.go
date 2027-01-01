package main

import (
	"cmp"
	"context"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	docssite "github.com/analitika-tech/mylab/docs/site"
	"github.com/analitika-tech/mylab/internal/master/alerts"
	"github.com/analitika-tech/mylab/internal/master/alerts/alertsapi"
	"github.com/analitika-tech/mylab/internal/master/api"
	"github.com/analitika-tech/mylab/internal/master/audit"
	"github.com/analitika-tech/mylab/internal/master/auditlog"
	"github.com/analitika-tech/mylab/internal/master/auth"
	"github.com/analitika-tech/mylab/internal/master/builtins"
	"github.com/analitika-tech/mylab/internal/master/cijobs"
	"github.com/analitika-tech/mylab/internal/master/cijobs/cijobsapi"
	"github.com/analitika-tech/mylab/internal/master/clibin"
	"github.com/analitika-tech/mylab/internal/master/companydocs"
	"github.com/analitika-tech/mylab/internal/master/config"
	"github.com/analitika-tech/mylab/internal/master/containers"
	"github.com/analitika-tech/mylab/internal/master/containersessions"
	"github.com/analitika-tech/mylab/internal/master/containersessions/containersessionsapi"
	"github.com/analitika-tech/mylab/internal/master/deployments"
	"github.com/analitika-tech/mylab/internal/master/deployments/deploymentsapi"
	"github.com/analitika-tech/mylab/internal/master/encryption"
	"github.com/analitika-tech/mylab/internal/master/events"
	"github.com/analitika-tech/mylab/internal/master/gateway"
	"github.com/analitika-tech/mylab/internal/master/gitdeploy"
	"github.com/analitika-tech/mylab/internal/master/gitops"
	"github.com/analitika-tech/mylab/internal/master/health"
	"github.com/analitika-tech/mylab/internal/master/httpserver"
	"github.com/analitika-tech/mylab/internal/master/idempotency"
	"github.com/analitika-tech/mylab/internal/master/inventory"
	"github.com/analitika-tech/mylab/internal/master/invites"
	"github.com/analitika-tech/mylab/internal/master/jobs"
	"github.com/analitika-tech/mylab/internal/master/lifecycle"
	"github.com/analitika-tech/mylab/internal/master/mail"
	"github.com/analitika-tech/mylab/internal/master/members"
	"github.com/analitika-tech/mylab/internal/master/monitoring"
	"github.com/analitika-tech/mylab/internal/master/namespaces"
	"github.com/analitika-tech/mylab/internal/master/namespaces/namespacesapi"
	"github.com/analitika-tech/mylab/internal/master/notes"
	"github.com/analitika-tech/mylab/internal/master/oidc"
	"github.com/analitika-tech/mylab/internal/master/orchestrator"
	"github.com/analitika-tech/mylab/internal/master/password"
	"github.com/analitika-tech/mylab/internal/master/pats"
	"github.com/analitika-tech/mylab/internal/master/platformplaybooks"
	"github.com/analitika-tech/mylab/internal/master/platformvariables"
	"github.com/analitika-tech/mylab/internal/master/playbookruns"
	"github.com/analitika-tech/mylab/internal/master/playbookruns/playbookrunsapi"
	"github.com/analitika-tech/mylab/internal/master/playbooks"
	"github.com/analitika-tech/mylab/internal/master/projects"
	"github.com/analitika-tech/mylab/internal/master/rbac"
	"github.com/analitika-tech/mylab/internal/master/registries"
	"github.com/analitika-tech/mylab/internal/master/resources"
	resplan "github.com/analitika-tech/mylab/internal/master/resources/plan"
	"github.com/analitika-tech/mylab/internal/master/resources/resourcesapi"
	"github.com/analitika-tech/mylab/internal/master/runner"
	"github.com/analitika-tech/mylab/internal/master/serverexecs"
	"github.com/analitika-tech/mylab/internal/master/servers"
	"github.com/analitika-tech/mylab/internal/master/servicelogs"
	"github.com/analitika-tech/mylab/internal/master/sshkeys"
	"github.com/analitika-tech/mylab/internal/master/stacks"
	"github.com/analitika-tech/mylab/internal/master/stacks/plan"
	"github.com/analitika-tech/mylab/internal/master/store"
	"github.com/analitika-tech/mylab/internal/master/streams"
	"github.com/analitika-tech/mylab/internal/master/token"
	"github.com/analitika-tech/mylab/internal/master/useradmin"
	"github.com/analitika-tech/mylab/internal/master/users"
	"github.com/analitika-tech/mylab/internal/master/variables"
	"github.com/analitika-tech/mylab/internal/master/webhooks"
	"github.com/analitika-tech/mylab/internal/master/workerbin"
	"github.com/analitika-tech/mylab/internal/master/workers"
	"github.com/analitika-tech/mylab/internal/master/workers/workersapi"
	"github.com/analitika-tech/mylab/internal/platform/buildinfo"
	sitedocs "github.com/analitika-tech/mylab/internal/platform/docs"
	"github.com/analitika-tech/mylab/internal/platform/logging"
	"github.com/analitika-tech/mylab/internal/web"
	"github.com/analitika-tech/mylab/protocol"
)

// The startup warning of a master without email: what's missing, and what
// doesn't work without it. docs/site/operations/install.md lists the same, in
// the same words.
const emailMissing = "the SMTP settings are missing, so email isn't set up: mylab works, except for what needs email"

var withoutEmail = []string{
	"inviting users: the first admin stays the only user",
	"sign-in links: users without a password can't sign in, except through single sign-on",
	"alerts by email: alerts still show in the web UI, and go to webhooks",
	"emails about your account, such as an expiring token or a locked MFA sign-in",
}

// shutdownTimeout bounds the graceful shutdown (DESIGN §4).
const shutdownTimeout = 30 * time.Second

func serveCommand() *command {
	return &command{
		name:    "serve",
		summary: "Run the master. It's the default command.",
		doc: `Run the master. It reads its configuration from the MYLAB_* environment
variables (DESIGN §4); every variable X can instead be given as X_FILE, the
path of a file that holds the value. It applies the pending database
migrations before it serves. On SIGINT or SIGTERM, it stops accepting
connections, ends the streams, and waits up to 30s for the requests in flight.

It exits with 2 when the configuration is invalid, and lists every problem.`,
		run: func(ctx context.Context, env environment, args []string) error {
			if err := noArgs(args); err != nil {
				return err
			}
			return serve(ctx, env)
		},
	}
}

// serve runs the master until a signal stops it.
func serve(ctx context.Context, env environment) error {
	cfg, warnings, err := config.Load(env.lookup)
	if err != nil {
		return err
	}
	log, err := logging.New(env.stderr, cfg.LogLevel, cfg.LogFormat)
	if err != nil {
		return err
	}
	build := buildinfo.Get()
	log.Info("starting mylab-master",
		"version", build.Version,
		"commit", build.Commit,
		"built_at", build.BuiltAt,
		"env", cfg.Env,
		"listen_addr", cfg.ListenAddr,
		"public_url", cfg.PublicURL.String(),
		"tls", tlsMode(cfg),
	)
	for _, w := range warnings {
		log.Warn("configuration warning", "warning", w)
	}

	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()
	// Once shutdown begins, signals get their default behavior back, so a
	// second one ends the master at once.
	context.AfterFunc(ctx, stop)

	checks := &health.Checks{}
	// The worker binaries of the master's image: in production, the
	// master isn't ready while it can't trust them.
	workerBins := workerbin.New(cfg.WorkerBinariesDir, build.Version, cfg.Development(), log)
	if !cfg.Development() {
		checks.Register("worker_binaries", workerBins.Check)
	}
	// The labctl binaries of the image. Nothing that runs depends on them, so
	// a problem with them never makes the master unready.
	cliBins := clibin.New(cfg.CLIBinariesDir, build.Version, cfg.Development(), log)
	// The docs of the image's version, and of the earlier releases that it
	// carries, rendered. Nothing that runs depends on them either: a
	// version that fails its checks is logged and left out, and the master
	// is ready all the same.
	siteDocs := loadDocs(log, cfg, build.Version)
	defer func() { _ = siteDocs.Close() }()
	// Where the master's users get its source (AGPL-3.0, REL-09).
	source := cmp.Or(cfg.SourceURL, build.Source())
	mux := http.NewServeMux()
	health.Register(mux, log, checks, health.Version{
		Info:             build,
		ProtocolVersions: []int{protocol.Version},
		WorkerVersion:    workerBins.Version(),
		MinWorkerVersion: gateway.MinWorkerVersion,
		CLIVersion:       cliBins.Version(),
		Source:           source,
	})

	// The components, in the startup order of DESIGN §4: the database
	// first, which closes after the others have stopped, with the default
	// roles and setup, and then the encryption keys. Later tickets add
	// theirs between them and the HTTP server: the recovery of interrupted
	// runs, deployments and sessions before the outbox sender, and the
	// gateway after it. Components register their readiness checks with
	// checks, and their operations in newAPI.
	db, err := openDatabase(ctx, log, cfg.DataDir)
	if err != nil {
		log.Error("can't open the database", "error", err.Error())
		return exitCode(exitError)
	}
	defer func() {
		if err := db.Close(); err != nil {
			log.Error("closing the database", "error", err.Error())
		}
	}()
	checks.Register("database", db.Ready)
	auditLog := audit.NewRecorder(db)
	roles := rbac.New(db, auditLog)
	if err := seedRoles(ctx, log, roles); err != nil {
		log.Error("can't seed the default roles", "error", err.Error())
		return exitCode(exitError)
	}
	userStore, hasher := users.NewService(), password.NewHasher()
	setup := auth.NewSetup(db, userStore, roles, auditLog, hasher)
	err = setup.Open(ctx, log, cfg.SetupToken)
	cfg.SetupToken.Wipe()
	if err != nil {
		log.Error("can't open setup", "error", err.Error())
		return exitCode(exitError)
	}

	keyring, err := openKeyring(ctx, log, db, cfg)
	if err != nil {
		log.Error("can't load the encryption keys", "error", err.Error())
		return exitCode(exitError)
	}
	checks.Register("kek", keyring.Ready)
	projectStore := projects.New(db, roles, keyring, auditLog)
	memberStore := members.New(db, roles, auditLog)
	sshKeyStore := sshkeys.New(db, roles, keyring, auditLog)
	serverStore := servers.New(db, roles, sshKeyStore, auditLog)
	registryStore := registries.New(db, roles, keyring, auditLog)
	// The variables service drops a project's mask set on every change to
	// its registries and SSH keys, and forgets a deleted project.
	variableStore := variables.New(db, roles, keyring, auditLog, projectStore, registryStore, sshKeyStore)
	platformVariableStore := platformvariables.New(db, roles, keyring, auditLog, variableStore)
	playbookStore := playbooks.New(db, roles, variableStore, auditLog)
	platformPlaybookStore := platformplaybooks.New(db, roles, auditLog)

	sessions := auth.New(db, userStore, auditLog, hasher, log, auth.Config{
		IdleTimeout: cfg.SessionIdleTimeout,
		MaxAge:      cfg.SessionMaxAge,
		MFARequired: cfg.MFARequired,
	})
	// Without mail settings, there's no sender: the master runs without
	// email, and refuses what needs it.
	var sender mail.Sender
	if cfg.EmailConfigured() {
		smtp, err := mail.NewSMTPSender(mail.SMTPConfig{
			Host:     cfg.SMTP.Host,
			Port:     cfg.SMTP.Port,
			Username: cfg.SMTP.Username,
			Password: cfg.SMTP.Password,
			TLS:      mail.TLSMode(cfg.SMTP.TLS),
			From:     cfg.MailFrom,
		})
		if err != nil {
			log.Error("can't set up the mail sender", "error", err.Error())
			return exitCode(exitError)
		}
		sender = smtp
	} else {
		log.Warn(emailMissing, "without_email", withoutEmail,
			"set_up", cfg.PublicURL.String()+"/docs/current/operations/install#email")
	}
	outbox := mail.NewOutbox(db, keyring, auditLog, sender, log, mail.Config{Development: cfg.Development()})
	renderer, err := mail.NewRenderer(cfg.FrontendURL.String())
	if err != nil {
		log.Error("can't load the email templates", "error", err.Error())
		return exitCode(exitError)
	}
	links := auth.NewSignInLinks(sessions, outbox, renderer)
	devices := auth.NewDeviceLogins(sessions, cfg.FrontendURL.String())
	// MFA with TOTP (LATER-05): the authenticators' secrets are sealed with
	// the platform DEK.
	mfa := auth.NewMFA(sessions, keyring, outbox, renderer)
	// The services publish their events to the broker, which the events
	// stream sends on. The streams of a deleted project end with it.
	broker := events.New()
	// The personal access tokens (LATER-01), which authenticate as their
	// users within their limits; a disabled or removed user loses theirs,
	// and the streams that a token opened end with it.
	tokens := pats.New(db, roles, auditLog, outbox, renderer, log)
	guards := streams.New(sessions, roles, cfg.Origins(), log)
	guards.SetTokens(tokens)
	projectStore.AddDeletionHook(guards.ProjectDeleted)
	inviteStore := invites.New(db, roles, sessions, auditLog, outbox, renderer, log)
	// The workers revoke a server's worker as the server is deleted.
	workerStore := workers.New(db, roles, serverStore, auditLog, log)
	userAdmin := useradmin.New(db, roles, sessions, tokens, auditLog)
	userAdmin.SetMFA(mfa)
	// Single sign-on with OpenID Connect (LATER-06): a removed user's links
	// to the providers go with their account.
	sso := oidc.New(oidc.Deps{
		DB: db, RBAC: roles, Keyring: keyring, Sessions: sessions, Audit: auditLog,
		FrontendURL: cfg.FrontendURL.String(), Log: log,
	})
	userAdmin.SetSSO(sso)

	app := lifecycle.New(log, shutdownTimeout)
	// The cleaner starts by freeing the keys that a crash left in flight,
	// before the API serves.
	keys := idempotency.NewStore(db)
	app.Add("idempotency key cleaner", idempotency.NewCleaner(keys, log))
	app.Add("audit retention", auditLog.RetentionJob(log, cfg.AuditRetention))
	app.Add("session cleanup", sessions.CleanupJob())
	app.Add("personal access tokens", tokens.Job())
	app.Add("sign-in link cleanup", links.CleanupJob())
	app.Add("device login cleanup", devices.CleanupJob())
	app.Add("MFA challenge cleanup", mfa.CleanupJob())
	app.Add("single sign-on cleanup", sso.CleanupJob())
	app.Add("invite expiry", inviteStore.ExpiryJob())
	playbookRunner := runner.New(runner.Config{
		RunsDir:     cfg.RunsDir,
		UIDs:        cfg.RunnerUIDs,
		MaxDuration: cfg.RunMaxDuration,
		Development: cfg.Development(),
	}, log)
	// The runs end those that a restart interrupted before the API serves
	// (DESIGN §4), and stop after the runner, once the runs that it
	// cancelled have recorded how they ended. They refuse to delete a
	// project with a run in flight.
	// The gateway closes a worker's connection when the worker is revoked
	// or its project deleted. It stops after the HTTP server, closing the
	// connections that remain with 1001.
	workerGateway := gateway.New(workerStore, workersapi.NewPublisher(broker), log, gateway.Options{
		Development:   cfg.Development(),
		MasterVersion: build.Version,
		ProjectType: func(ctx context.Context, projectID string) (string, error) {
			t, err := projectStore.ClusterType(ctx, projectID)
			return string(t), err
		},
	})
	projectStore.AddDeletionHook(workerGateway.CloseProject)
	// worker-install mints its runs' join tokens, and waits for their
	// workers to connect to the gateway (WRK-06); swarm-cluster waits for
	// them to reconnect with Docker (WRK-08).
	builtinPlaybooks := builtins.Master(builtins.WorkerInstallConfig{
		Tokens:        workerStore,
		Connections:   workerGateway,
		WorkerURL:     cfg.WorkerURL.String(),
		WorkerVersion: workerBins.Version(),
		AllowInsecure: cfg.Development() && cfg.WorkerURL.Scheme == "http",
		Log:           log,
	}, builtins.ClusterConfig{Worker: serverWorker(workerGateway)})
	// The alerts (ALR-01): their engine evaluates every project's attention
	// items through the inventory's Watch, the workers' vitals as the
	// gateway keeps them, the end of runs and deployments, which their
	// publishers hand it, and the notes' dates (NOTE-02). Its dependencies that come later are set below.
	// Each user's notification rules send the alerts by email, through
	// the outbox, and to their webhooks (ALR-03).
	alertService := alerts.New(alerts.Deps{
		DB: db, RBAC: roles, Projects: projectStore, Servers: serverStore, Playbooks: playbookStore,
		PlatformPlaybooks: platformPlaybookStore, Publisher: alertsapi.NewPublisher(broker),
		Keyring: keyring, Renderer: renderer, Outbox: outbox, APIAlert: alertsapi.APIAlert, Audit: auditLog, Log: log,
	}, alerts.Config{Interval: cfg.AlertsInterval, Retention: cfg.AlertsRetention, Scale: cfg.AlertsDurationScale})
	runs := playbookruns.New(playbookruns.Deps{
		DB:                db,
		RBAC:              roles,
		Projects:          projectStore,
		Playbooks:         playbookStore,
		PlatformPlaybooks: platformPlaybookStore,
		Servers:           serverStore,
		SSHKeys:           sshKeyStore,
		Variables:         variableStore,
		Audit:             auditLog,
		Builtins:          builtinPlaybooks,
		Executor:          playbookRunner,
		Publisher:         alertService.RunPublisher(playbookrunsapi.NewPublisher(broker)),
		Log:               log,
	}, playbookruns.Config{MaxDuration: cfg.RunMaxDuration, Retention: cfg.RunRetention})
	app.Add("playbook runs", runs)
	app.Add("playbook run retention", runs.RetentionJob())
	// The projects' jobs (RUN-10): their playbooks on a schedule, which the
	// loop starts as their owners, through the runs. A playbook that a job
	// runs can't be deleted. A due job that starts no run fires
	// job_not_started. The loop starts once the runner has.
	projectJobs := jobs.New(jobs.Deps{
		DB: db, RBAC: roles, Keyring: keyring, Runs: runs, Builtins: builtinPlaybooks, Audit: auditLog,
		Alerts: alertService, Log: log,
	})
	playbookStore.AddDeleteGuard(jobs.PlaybookGuard)
	platformPlaybookStore.AddDeleteGuard(jobs.PlatformPlaybookGuard)
	app.Add("join token cleanup", workerStore.CleanupJob())
	// The stacks refuse to delete a project while any of them may be
	// deployed, and keep their finished deployments as long as runs.
	stackStore := stacks.New(db, roles, projectStore, variableStore, auditLog, log, stacks.Config{Retention: cfg.RunRetention})
	app.Add("deployment retention", stackStore.RetentionJob())
	app.Add("worker gateway", workerGateway)
	// The deployments run on the managers' workers, which the orchestrator
	// routes to (DEP-05). They end those that a restart interrupted before
	// the API serves, and stop before the gateway: they cancel the deploys
	// in flight while the workers' connections are still open. They refuse
	// to delete a project with a deployment in flight.
	kubernetes := orchestrator.NewKubernetes(workerGateway, serverStore, log)
	orchestrators := orchestrator.New(orchestrator.NewSwarm(workerGateway, serverStore, log)).
		With(projects.Kubernetes, kubernetes)
	// The containers of a bare-metal project's servers (P45), each reached
	// through its own server's worker.
	dockerServers := orchestrator.NewDocker(workerGateway, serverStore, build.Version, log)
	// A Kubernetes project's namespaces (K8S-04), which a worker creates
	// and deletes in its cluster. They refuse to delete a project that has
	// any.
	projectNamespaces := namespaces.New(db, roles, projectStore, auditLog, namespaces.KubernetesCluster{Orchestrator: kubernetes},
		namespacesapi.NewPublisher(broker))
	// A Kubernetes project's resources (K8S-05), files of objects in its
	// namespaces, with revisions.
	projectResources := resources.New(db, roles, variableStore, auditLog, resourcesapi.NewPublisher(broker))
	deploys := deployments.New(deployments.Deps{
		DefaultTimeout: cfg.DeployDefaultTimeout,
		DB:             db,
		RBAC:           roles,
		Projects:       projectStore,
		Stacks:         stackStore,
		MaskSets:       variableStore,
		Planner:        plan.New(variableStore, registryStore, 0),
		Orchestrators:  orchestrators,
		// A Kubernetes project's resources deploy through the Kubernetes
		// orchestrator (K8S-06).
		Resources:       projectResources,
		ResourcePlanner: resplan.New(projectResources, variableStore, registryStore, 0),
		Kubernetes:      kubernetes,
		Audit:           auditLog,
		Publisher:       alertService.DeploymentPublisher(deploymentsapi.NewPublisher(broker)),
		Log:             log,
	})
	app.Add("deployments", deploys)
	// The live views of the clusters (MON-02), from the managers' answers,
	// which the orchestrator shares.
	clusterViews := monitoring.New(monitoring.Deps{
		RBAC: roles, Projects: projectStore, Orchestrators: orchestrators, Servers: serverStore, Workers: workerStore,
		Connections: workerGateway, StackNames: stackStore, MaskSets: variableStore,
		// A Kubernetes project's views, from its workers' caches (K8S-07).
		Kubernetes: kubernetes, Namespaces: projectNamespaces, Resources: projectResources,
		Log: log,
	})
	// The overview streams' pollers, one per project with a subscriber
	// (MON-03).
	overviews := clusterViews.NewOverviews(workerGateway)
	// The container sessions (SES-02), on the workers of the containers'
	// nodes, which the views verify, or, a Kubernetes pod's, through any
	// worker with credentials, in the namespaces that myLab manages
	// (K8S-08). They end those that a restart left active before the API
	// serves, and stop before the gateway.
	containerSessions := containersessions.New(containersessions.Deps{
		DB: db, RBAC: roles, Projects: projectStore, Orchestrators: orchestrators, NodeWorkers: clusterViews,
		Kubernetes: kubernetes, Namespaces: projectNamespaces, Docker: dockerServers,
		Streams: guards, Audit: auditLog, Publisher: containersessionsapi.NewPublisher(broker), Log: log,
	}, containersessions.Config{
		IdleTimeout: cfg.ContainerSessionIdleTimeout, MaxDuration: cfg.ContainerSessionMaxDuration,
		Retention: cfg.RunRetention,
	})
	app.Add("container sessions", containerSessions)
	app.Add("container session retention", containerSessions.RetentionJob())
	// The commands on the projects' servers (RUN-07), over SSH, as for the
	// runs, but with neither a runner nor a run slot. They end those that a
	// restart left running before the API serves, and stop after the HTTP
	// server, once the streams' end has ended the running ones.
	serverExecs := serverexecs.New(serverexecs.Deps{
		DB: db, RBAC: roles, Projects: projectStore, Servers: serverStore, Variables: variableStore, Streams: guards,
		Audit: auditLog, Log: log,
	}, serverexecs.Config{Timeout: cfg.ServerExecTimeout, Retention: cfg.RunRetention})
	app.Add("server commands", serverExecs)
	// The projects' command checks run over the same SSH path, with neither
	// a record nor a stream (ALR-04).
	alertService.Commands = serverExecs
	app.Add("server command retention", serverExecs.RetentionJob())
	// A service's logs (LOG-02), from a manager's worker: never stored.
	serviceLogs := servicelogs.New(servicelogs.Deps{
		RBAC: roles, Projects: projectStore, Orchestrators: orchestrators, MaskSets: variableStore, Streams: guards,
		DownloadMaxBytes: cfg.LogDownloadMaxBytes, Kubernetes: kubernetes, NodeWorkers: clusterViews, Docker: dockerServers, Log: log,
	})
	// The containers of a bare-metal project's servers: their list, and
	// their restart.
	serverContainers := containers.New(containers.Deps{
		DB: db, RBAC: roles, Projects: projectStore, Docker: dockerServers, Audit: auditLog, Log: log,
	})
	// The services' webhooks (DEP-07), whose refreshes are deployments.
	serviceWebhooks := webhooks.New(webhooks.Deps{
		DB: db, RBAC: roles, Projects: projectStore, Stacks: stackStore, Orchestrators: orchestrators,
		Deployments: deploys, Kubernetes: kubernetes, Resources: projectResources, Audit: auditLog,
		PublicURL: cfg.PublicURL, Log: log,
	})
	// The notes of the platform and of the projects (NOTE-01): a project's
	// go with it, through the database. Their dates raise reminder_due
	// (NOTE-02): each change of a note has the alerts evaluate them again
	// at once.
	projectNotes := notes.New(db, roles, auditLog)
	// The projects' inventories (INV-01), made of what the services above
	// answer the caller.
	inventories := inventory.New(inventory.Deps{
		RBAC: roles, Projects: projectStore, Servers: serverStore, SSHKeys: sshKeyStore, Workers: workerStore,
		Connections: workerGateway, Registries: registryStore, Variables: variableStore, PlatformVariables: platformVariableStore,
		Playbooks: playbookStore, PlatformPlaybooks: platformPlaybookStore, Builtins: builtinPlaybooks, Runs: runs,
		Stacks: stackStore, Deployments: deploys, Monitoring: clusterViews, Webhooks: serviceWebhooks,
		Resources: projectResources, Notes: projectNotes, MasterVersion: build.Version, Log: log,
	})
	alertService.Inventory, alertService.Stacks, alertService.Resources = inventories, stackStore, projectResources
	alertService.Notes = projectNotes
	projectNotes.AddChangeHook(alertService.NotesChanged)
	workerGateway.ObserveVitals(alertService.ObserveVitals)
	projectStore.AddDeletionHook(alertService.ProjectDeleted)
	// A user's silences, saved filters and notification rules go with
	// their account (ALR-02, ALR-03).
	userAdmin.AddRemovalHook(alertService.UserRemoved)
	// The engine continues the pending and firing alerts from the database,
	// and watches the projects from one interval after the start, once the
	// workers have reconnected.
	app.Add("alerts", alertService)
	app.Add("alert retention", alertService.RetentionJob())
	app.Add("alert silence expiry", alertService.SilenceExpiryJob())
	app.Add("alert notifications", alertService.NotificationJob())
	// GitOps (GIT-01): the git repositories that myLab follows, and the
	// bindings that map their folders into it. Their syncs start with the
	// master, and stop before the database closes; a binding pauses as soon
	// as its user loses a permission that it needs, which rbac's
	// invalidations tell it.
	gitOps := gitops.New(gitops.Deps{
		DB: db, RBAC: roles, Keyring: keyring, Audit: auditLog, PublicURL: cfg.PublicURL, Log: log,
	}, gitops.Config{})
	// The company docs (DOC-03), which the syncs of the bindings of the
	// company's docs and of the projects bring: rendered from the database
	// before the syncs start, and masked with the projects' mask sets.
	companyDocs := companydocs.New(companydocs.Deps{DB: db, RBAC: roles, MaskSets: variableStore, Log: log})
	companyDocs.Register(gitOps)
	projectStore.AddDeletionHook(companyDocs.ProjectDeleted)
	app.Add("company docs", companyDocs)
	// The projects' playbooks and the platform's follow their bindings'
	// folders (GIT-02): each sync writes them, and never runs one.
	playbookStore.FollowGit(gitOps)
	platformPlaybookStore.FollowGit(gitOps)
	// A Swarm project's stacks, and a Kubernetes project's resources,
	// follow its binding's folder, and deploy with its auto-deploy (GIT-03).
	gitdeploy.New(gitdeploy.Deps{
		DB: db, Git: gitOps, Projects: projectStore, Stacks: stackStore, Resources: projectResources,
		Deployments: deploys, Log: log,
	}).Follow()
	app.Add("git syncs", gitOps.Syncer())
	// The CI jobs of the bare-metal projects (P46), which the forges'
	// webhooks tell of.
	ciJobs := cijobs.New(cijobs.Deps{
		DB: db, RBAC: roles, Keyring: keyring, Audit: auditLog, Publisher: cijobsapi.NewPublisher(broker),
		PublicURL: cfg.PublicURL, Log: log,
	})
	app.Add("CI job retention", ciJobs.RetentionJob())
	app.Add("lost CI jobs", ciJobs.LostJob())
	app.Add("mail outbox", outbox.SendJob())
	// The runner cleans up the workspaces that a crash left before the API
	// serves, and stops after the HTTP server: it cancels the runs in
	// flight, and waits for their cleanup.
	app.Add("playbook runner", playbookRunner)
	app.Add("jobs", projectJobs)
	mux.Handle(api.BasePath+"/", newAPI(api.Config{
		Version:        build.Version,
		TrustedProxies: cfg.TrustedProxies,
		Development:    cfg.Development(),
		Idempotency:    keys,
		MFARequired:    cfg.MFARequired,
		Authenticators: map[string]api.Authenticator{
			string(token.Session): sessions,
			string(token.PAT):     tokens,
			string(token.Join):    api.AuthenticatorFunc(workerStore.AuthenticateJoinToken),
			string(token.Worker):  api.AuthenticatorFunc(workerStore.AuthenticateWorker),
		},
	}, log, services{
		setup:             setup,
		emailConfigured:   cfg.EmailConfigured(),
		auth:              sessions,
		tokens:            tokens,
		links:             links,
		devices:           devices,
		mfa:               mfa,
		oidc:              sso,
		rbac:              roles,
		projects:          projectStore,
		members:           memberStore,
		invites:           inviteStore,
		users:             userAdmin,
		audit:             auditlog.New(auditLog, roles),
		sshKeys:           sshKeyStore,
		servers:           serverStore,
		registries:        registryStore,
		variables:         variableStore,
		playbooks:         playbookStore,
		platformPlaybooks: platformPlaybookStore,
		platformVariables: platformVariableStore,
		runs:              runs,
		jobs:              projectJobs,
		ciJobs:            ciJobs,
		builtins:          builtinPlaybooks,
		workers:           workerStore,
		connect: workersapi.ConnectConfig{
			WorkerURL: cfg.WorkerURL.String(), WorkerImage: cfg.WorkerImage, WorkerVersion: workerBins.Version(),
			AllowInsecure: cfg.Development() && cfg.WorkerURL.Scheme == "http",
		},
		gateway:     workerGateway,
		workerBins:  workerBins,
		cliBins:     cliBins,
		docs:        siteDocs,
		stacks:      stackStore,
		deployments: deploys,
		monitoring:  clusterViews,
		overviews:   overviews,
		logs:        serviceLogs,
		containers:  serverContainers,
		sessions:    containerSessions,
		serverExecs: serverExecs,
		webhooks:    serviceWebhooks,
		namespaces:  projectNamespaces,
		resources:   projectResources,
		inventory:   inventories,
		alerts:      alertService,
		gitops:      gitOps,
		companyDocs: companyDocs,
		notes:       projectNotes,
		broker:      broker,
		streams:     guards,
	}))
	// The web UI (DESIGN §13) serves every other path.
	mux.Handle("/", web.Handler(web.Config{
		API:            mux,
		Development:    cfg.Development(),
		SecureCookies:  cfg.PublicURL.Scheme == "https",
		VitalsInterval: gateway.TelemetryInterval,
		WorkerURL:      cfg.WorkerURL.String(),
		PublicURL:      cfg.PublicURL.String(),
		SourceURL:      source,
	}, log))
	app.Add("http server", httpserver.New(httpserver.Config{
		Addr:     cfg.ListenAddr,
		CertFile: cfg.TLSCertFile,
		KeyFile:  cfg.TLSKeyFile,
	}, mux, log))

	if err := app.Run(ctx); err != nil {
		log.Error("mylab-master stopped with an error", "error", err.Error())
		return exitCode(exitError)
	}
	log.Info("mylab-master stopped")
	return nil
}

// loadDocs loads the docs that the master serves: its own version's, which
// it embeds, then those of the earlier releases that its image carries in
// MYLAB_DOCS_DIR (REL-04), newest first. With MYLAB_DOCS_FIXTURES, in
// development, it's the docs' test fixtures in their place, in two
// versions, so that the docs' pages can be built and checked before there
// are docs. A version that fails its checks is logged and left out.
func loadDocs(log *slog.Logger, cfg *config.Config, version string) *sitedocs.Library {
	values := sitedocs.Values{PublicURL: cfg.PublicURL.String(), Version: version}
	sources := []sitedocs.Source{{Slug: sitedocs.CurrentSlug, Version: version, FS: docssite.FS}}
	if cfg.DocsFixtures {
		log.Warn("serving the docs' test fixtures in place of the docs (MYLAB_DOCS_FIXTURES)")
		sources = sitedocs.FixtureSources(version)
	} else {
		sources = append(sources, sitedocs.DirSources(log, cfg.DocsDir)...)
	}
	return sitedocs.NewLibrary(log, values, sources...)
}

// openDatabase opens the database in dir, creating it if needed, and
// applies the pending migrations.
func openDatabase(ctx context.Context, log *slog.Logger, dir string) (*store.DB, error) {
	db, err := store.Open(ctx, dir)
	if err != nil {
		return nil, err
	}
	applied, err := db.Migrate(ctx)
	if err != nil {
		_ = db.Close()
		return nil, err
	}
	for _, m := range applied {
		log.Info("applied a migration", "version", m.Version, "name", m.Name)
	}
	id, err := db.InstanceID(ctx)
	if err != nil {
		_ = db.Close()
		return nil, err
	}
	log.Info("database ready", "path", db.Path(), "schema_version", db.SchemaVersion(), "instance_id", id)
	return db, nil
}

// seedRoles creates the default roles that are missing (DESIGN §7.2): the
// built-in ones whenever they're missing, and the seeded ones at the first
// startup only, so that an admin's edits and deletions stick.
func seedRoles(ctx context.Context, log *slog.Logger, roles *rbac.Service) error {
	created, err := roles.Seed(ctx)
	if err != nil {
		return err
	}
	if len(created) > 0 {
		log.Info("created the default roles", "roles", created)
	}
	return nil
}

// openKeyring loads the KEKs, wipes the configuration's copies of them, and
// makes sure that the platform DEK exists (DESIGN §6.2). DEKs that no
// loaded KEK wraps don't stop it: it logs the missing KEKs' IDs, and the
// kek readiness check fails.
func openKeyring(ctx context.Context, log *slog.Logger, db *store.DB, cfg *config.Config) (*encryption.Keyring, error) {
	keyring, err := encryption.New(db, log, cfg.KEK, cfg.PreviousKEKs)
	cfg.KEK.Wipe()
	for _, k := range cfg.PreviousKEKs {
		k.Wipe()
	}
	if err != nil {
		return nil, err
	}
	if err := keyring.Init(ctx); err != nil {
		return nil, err
	}
	return keyring, nil
}

// tlsMode describes who terminates TLS, for the startup log line.
func tlsMode(cfg *config.Config) string {
	switch {
	case cfg.ServesTLS():
		return "master"
	case cfg.TLSBehindProxy:
		return "proxy"
	}
	return "none"
}

// serverWorker returns the function with which swarm-cluster's verification
// sees a server's worker through the gateway.
func serverWorker(gw *gateway.Gateway) func(ctx context.Context, projectID, serverID string) (builtins.ServerWorker, error) {
	return func(ctx context.Context, projectID, serverID string) (builtins.ServerWorker, error) {
		registered, info, connected, err := gw.ServerConnection(ctx, projectID, serverID)
		if err != nil {
			return builtins.ServerWorker{}, err
		}
		return builtins.ServerWorker{
			Registered: registered, Connected: connected, Capabilities: info.Capabilities,
			Docker: info.Facts.Docker.State, EngineVersion: info.Facts.EngineVersion,
		}, nil
	}
}
