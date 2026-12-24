package main

import (
	"context"
	"flag"
	"log/slog"
	"os"

	"github.com/analitika-tech/myLab/internal/master/alerts"
	"github.com/analitika-tech/myLab/internal/master/alerts/alertsapi"
	"github.com/analitika-tech/myLab/internal/master/api"
	"github.com/analitika-tech/myLab/internal/master/auditlog"
	"github.com/analitika-tech/myLab/internal/master/auditlog/auditlogapi"
	"github.com/analitika-tech/myLab/internal/master/auth"
	"github.com/analitika-tech/myLab/internal/master/auth/authapi"
	"github.com/analitika-tech/myLab/internal/master/builtins"
	"github.com/analitika-tech/myLab/internal/master/builtins/builtinsapi"
	"github.com/analitika-tech/myLab/internal/master/clibin"
	"github.com/analitika-tech/myLab/internal/master/clibin/clibinapi"
	"github.com/analitika-tech/myLab/internal/master/companydocs"
	"github.com/analitika-tech/myLab/internal/master/companydocs/companydocsapi"
	"github.com/analitika-tech/myLab/internal/master/containersessions"
	"github.com/analitika-tech/myLab/internal/master/containersessions/containersessionsapi"
	"github.com/analitika-tech/myLab/internal/master/deployments"
	"github.com/analitika-tech/myLab/internal/master/deployments/deploymentsapi"
	"github.com/analitika-tech/myLab/internal/master/docs"
	"github.com/analitika-tech/myLab/internal/master/events"
	"github.com/analitika-tech/myLab/internal/master/events/eventsapi"
	"github.com/analitika-tech/myLab/internal/master/gateway"
	"github.com/analitika-tech/myLab/internal/master/gateway/gatewayapi"
	"github.com/analitika-tech/myLab/internal/master/gitops"
	"github.com/analitika-tech/myLab/internal/master/gitops/gitopsapi"
	"github.com/analitika-tech/myLab/internal/master/inventory"
	"github.com/analitika-tech/myLab/internal/master/inventory/inventoryapi"
	"github.com/analitika-tech/myLab/internal/master/invites"
	"github.com/analitika-tech/myLab/internal/master/invites/invitesapi"
	"github.com/analitika-tech/myLab/internal/master/jobs"
	"github.com/analitika-tech/myLab/internal/master/jobs/jobsapi"
	"github.com/analitika-tech/myLab/internal/master/members"
	"github.com/analitika-tech/myLab/internal/master/members/membersapi"
	"github.com/analitika-tech/myLab/internal/master/monitoring"
	"github.com/analitika-tech/myLab/internal/master/monitoring/monitoringapi"
	"github.com/analitika-tech/myLab/internal/master/namespaces"
	"github.com/analitika-tech/myLab/internal/master/namespaces/namespacesapi"
	"github.com/analitika-tech/myLab/internal/master/notes"
	"github.com/analitika-tech/myLab/internal/master/notes/notesapi"
	"github.com/analitika-tech/myLab/internal/master/pats"
	"github.com/analitika-tech/myLab/internal/master/pats/patsapi"
	"github.com/analitika-tech/myLab/internal/master/platformplaybooks"
	"github.com/analitika-tech/myLab/internal/master/platformplaybooks/platformplaybooksapi"
	"github.com/analitika-tech/myLab/internal/master/platformvariables"
	"github.com/analitika-tech/myLab/internal/master/platformvariables/platformvariablesapi"
	"github.com/analitika-tech/myLab/internal/master/playbookruns"
	"github.com/analitika-tech/myLab/internal/master/playbookruns/playbookrunsapi"
	"github.com/analitika-tech/myLab/internal/master/playbooks"
	"github.com/analitika-tech/myLab/internal/master/playbooks/playbooksapi"
	"github.com/analitika-tech/myLab/internal/master/projects"
	"github.com/analitika-tech/myLab/internal/master/projects/projectsapi"
	"github.com/analitika-tech/myLab/internal/master/rbac"
	"github.com/analitika-tech/myLab/internal/master/rbac/rbacapi"
	"github.com/analitika-tech/myLab/internal/master/registries"
	"github.com/analitika-tech/myLab/internal/master/registries/registriesapi"
	"github.com/analitika-tech/myLab/internal/master/resources"
	"github.com/analitika-tech/myLab/internal/master/resources/resourcesapi"
	"github.com/analitika-tech/myLab/internal/master/serverexecs"
	"github.com/analitika-tech/myLab/internal/master/serverexecs/serverexecsapi"
	"github.com/analitika-tech/myLab/internal/master/servers"
	"github.com/analitika-tech/myLab/internal/master/servers/serversapi"
	"github.com/analitika-tech/myLab/internal/master/servicelogs"
	"github.com/analitika-tech/myLab/internal/master/servicelogs/servicelogsapi"
	"github.com/analitika-tech/myLab/internal/master/sshkeys"
	"github.com/analitika-tech/myLab/internal/master/sshkeys/sshkeysapi"
	"github.com/analitika-tech/myLab/internal/master/stacks"
	"github.com/analitika-tech/myLab/internal/master/stacks/stacksapi"
	"github.com/analitika-tech/myLab/internal/master/streams"
	"github.com/analitika-tech/myLab/internal/master/useradmin"
	"github.com/analitika-tech/myLab/internal/master/useradmin/useradminapi"
	"github.com/analitika-tech/myLab/internal/master/variables"
	"github.com/analitika-tech/myLab/internal/master/variables/variablesapi"
	"github.com/analitika-tech/myLab/internal/master/webhooks"
	"github.com/analitika-tech/myLab/internal/master/webhooks/webhooksapi"
	"github.com/analitika-tech/myLab/internal/master/workerbin"
	"github.com/analitika-tech/myLab/internal/master/workerbin/workerbinapi"
	"github.com/analitika-tech/myLab/internal/master/workers"
	"github.com/analitika-tech/myLab/internal/master/workers/workersapi"
	"github.com/analitika-tech/myLab/internal/platform/buildinfo"
	sitedocs "github.com/analitika-tech/myLab/internal/platform/docs"
)

// services are the services that serve the API's operations. openapi, which
// serves no requests, passes the zero services: the operations are
// registered, and never called.
type services struct {
	// connect is what labctl cluster connect needs of the master (K8S-11).
	connect           workersapi.ConnectConfig
	setup             *auth.Setup
	auth              *auth.Service
	tokens            *pats.Service
	links             *auth.SignInLinks
	devices           *auth.DeviceLogins
	mfa               *auth.MFA
	rbac              *rbac.Service
	projects          *projects.Service
	members           *members.Service
	invites           *invites.Service
	users             *useradmin.Service
	audit             *auditlog.Service
	sshKeys           *sshkeys.Service
	servers           *servers.Service
	registries        *registries.Service
	variables         *variables.Service
	playbooks         *playbooks.Service
	platformPlaybooks *platformplaybooks.Service
	platformVariables *platformvariables.Service
	runs              *playbookruns.Service
	jobs              *jobs.Service
	builtins          *builtins.Registry
	workers           *workers.Service
	gateway           *gateway.Gateway
	workerBins        *workerbin.Service
	cliBins           *clibin.Service
	docs              *sitedocs.Library
	stacks            *stacks.Service
	deployments       *deployments.Service
	monitoring        *monitoring.Service
	overviews         *monitoring.Overviews
	logs              *servicelogs.Service
	sessions          *containersessions.Service
	serverExecs       *serverexecs.Service
	webhooks          *webhooks.Service
	namespaces        *namespaces.Service
	resources         *resources.Service
	inventory         *inventory.Service
	alerts            *alerts.Service
	gitops            *gitops.Service
	companyDocs       *companydocs.Service
	notes             *notes.Service
	broker            *events.Broker
	streams           *streams.Service
}

// newAPI returns the master's API, with the operations of every package.
// serve serves it, and openapi writes its document, so the two can't differ:
// an operation registered here is in both.
func newAPI(cfg api.Config, log *slog.Logger, svc services) *api.API {
	// The operations of one cluster type are refused in a project of the
	// other (K8S-01).
	if cfg.ClusterTypes == nil && svc.projects != nil {
		cfg.ClusterTypes = svc.projects
	}
	// Each resource's get shows the notes that reference it (NOTE-03).
	if cfg.Notes == nil && svc.notes != nil {
		cfg.Notes = notesapi.Links(svc.notes)
	}
	a := api.New(cfg, log)
	// The tickets that add operations register them here.
	authapi.RegisterSetup(a, svc.setup)
	authapi.RegisterAccount(a, svc.auth)
	patsapi.RegisterTokens(a, svc.tokens)
	authapi.RegisterSignInLinks(a, svc.links)
	authapi.RegisterDeviceLogins(a, svc.devices)
	authapi.RegisterMFA(a, svc.mfa)
	rbacapi.RegisterRBAC(a, svc.rbac)
	projectsapi.RegisterProjects(a, svc.projects)
	membersapi.RegisterMembers(a, svc.members)
	invitesapi.RegisterInvites(a, svc.invites)
	useradminapi.RegisterUsers(a, svc.users)
	auditlogapi.RegisterAuditLog(a, svc.audit)
	sshkeysapi.RegisterSSHKeys(a, svc.sshKeys)
	serversapi.RegisterServers(a, svc.servers)
	registriesapi.RegisterRegistries(a, svc.registries)
	variablesapi.RegisterVariables(a, svc.variables)
	platformvariablesapi.RegisterPlatformVariables(a, svc.platformVariables)
	playbooksapi.RegisterPlaybooks(a, svc.playbooks)
	platformplaybooksapi.RegisterPlatformPlaybooks(a, svc.platformPlaybooks)
	playbookrunsapi.RegisterPlaybookRuns(a, svc.runs, svc.streams)
	jobsapi.RegisterJobs(a, svc.jobs)
	builtinsapi.RegisterBuiltins(a, svc.builtins)
	// A nil gateway mustn't become a non-nil Connections.
	var conns workersapi.Connections
	if svc.gateway != nil {
		conns = svc.gateway
	}
	workersapi.RegisterWorkers(a, svc.workers, conns)
	workersapi.RegisterClusterConnection(a, svc.workers, svc.connect)
	gatewayapi.RegisterGateway(a, svc.gateway)
	workerbinapi.RegisterDownloads(a, svc.workerBins)
	clibinapi.RegisterDownloads(a, svc.cliBins)
	docs.RegisterDocs(a, svc.docs)
	stacksapi.RegisterStacks(a, svc.stacks, svc.deployments)
	deploymentsapi.RegisterDeployments(a, svc.deployments, svc.streams)
	monitoringapi.RegisterMonitoring(a, svc.monitoring)
	monitoringapi.RegisterOverview(a, svc.overviews, svc.streams, svc.rbac)
	servicelogsapi.RegisterLogs(a, svc.logs)
	servicelogsapi.RegisterKubernetesLogs(a, svc.logs)
	containersessionsapi.RegisterSessions(a, svc.sessions)
	serverexecsapi.RegisterServerExecs(a, svc.serverExecs)
	webhooksapi.RegisterWebhooks(a, svc.webhooks)
	webhooksapi.RegisterWorkloadWebhooks(a, svc.webhooks)
	webhooksapi.RegisterRestarts(a, svc.webhooks)
	namespacesapi.RegisterNamespaces(a, svc.namespaces)
	resourcesapi.RegisterResources(a, svc.resources, svc.deployments)
	inventoryapi.RegisterInventory(a, svc.inventory)
	eventsapi.RegisterEvents(a, svc.broker, svc.streams, svc.rbac)
	alertsapi.RegisterAlerts(a, svc.alerts, svc.broker, svc.streams)
	alertsapi.RegisterSilences(a, svc.alerts)
	alertsapi.RegisterThresholds(a, svc.alerts)
	alertsapi.RegisterNotifications(a, svc.alerts)
	alertsapi.RegisterChecks(a, svc.alerts)
	gitopsapi.RegisterGitOps(a, svc.gitops)
	companydocsapi.RegisterCompanyDocs(a, svc.companyDocs)
	notesapi.RegisterNotes(a, svc.notes)
	return a
}

func openapiCommand() *command {
	var out string
	return &command{
		name:    "openapi",
		args:    "[--out FILE]",
		summary: "Write the OpenAPI document of the API.",
		doc: `Write the OpenAPI 3.1 document of the API (DESIGN §5), which GET
/api/v1/openapi.json also serves, to standard output or to a file. It reads
no configuration. make generate writes it to api/openapi.json.`,
		flags: func(fs *flag.FlagSet) {
			fs.StringVar(&out, "out", "", "write the document to `FILE`, replacing it, rather than to standard output")
		},
		run: func(_ context.Context, env environment, args []string) error {
			if err := noArgs(args); err != nil {
				return err
			}
			doc, err := newAPI(api.Config{Version: buildinfo.Get().Version}, slog.New(slog.DiscardHandler), services{}).Document()
			if err != nil {
				return err
			}
			if out == "" {
				_, err := env.stdout.Write(doc)
				return err
			}
			return os.WriteFile(out, doc, 0o644) //nolint:gosec // G306: the OpenAPI document is public.
		},
	}
}
