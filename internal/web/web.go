// Package web serves the web UI (DESIGN §13): pages rendered on the server
// with templ, and styled by the design system in app.css (docs/GUIDE.md),
// which the Tailwind browser build compiles in the browser. The UI is a
// client of the JSON API like any other, so it imports neither
// internal/master nor internal/worker.
package web

import (
	"bytes"
	"crypto/rand"
	_ "embed"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/a-h/templ"
)

// Config is what the UI takes from the master's configuration.
type Config struct {
	// API is the master's handler, which serves the JSON API under
	// /api/v1/. The UI calls it in process, as a client of the API
	// (apiClient).
	API http.Handler
	// Now is the clock of what expires in the UI itself, such as a sealed
	// cookie's recovery codes: time.Now when it's nil. Tests set it.
	Now func() time.Time
	// Development serves the pages that only development has: the
	// styleguide.
	Development bool
	// SecureCookies gives the UI's cookies the Secure attribute, and the
	// __Host- prefix to the session's and the flash's. It's set when the
	// master's URL, MYLAB_PUBLIC_URL, is https, as production requires.
	SecureCookies bool
	// VitalsInterval is how often the workers report their vitals, which
	// the master's gateway tells them: the vitals panels poll at it, and
	// mark a report older than two of it stale. 10 seconds when it's 0.
	VitalsInterval time.Duration
	// WorkerURL is the URL that the workers reach the master at,
	// MYLAB_WORKER_URL, which the manual way of installing them gives
	// them.
	WorkerURL string
	// PublicURL is the URL that people reach the master at,
	// MYLAB_PUBLIC_URL, which the commands of the Command line page name.
	PublicURL string
	// SourceURL is where the master's users get its source, which
	// AGPL-3.0 asks it to offer them (REL-09): every page's footer links
	// it. No footer when it's "".
	SourceURL string
}

// csp is the Content-Security-Policy of the UI's responses. Scripts, fonts
// and requests go to the master only. Styles may be inline too, since the
// Tailwind browser build adds the CSS that it compiles as a style element.
// No plugins, no base element, no framing, and forms post to the master
// only.
const csp = "default-src 'self'; style-src 'self' 'unsafe-inline'; object-src 'none'; " +
	"base-uri 'none'; frame-ancestors 'none'; form-action 'self'"

// referrerPolicy is the UI's Referrer-Policy, in place of the master's
// no-referrer (DESIGN §5). Both keep the master's URLs from other sites, but
// under no-referrer, browsers send a form post with Origin: null. Over plain
// HTTP to a host other than localhost, they don't send Sec-Fetch-Site
// either, so http.CrossOriginProtection would refuse the UI's own forms.
const referrerPolicy = "same-origin"

// appCSS is the design system's source, with its tokens and components.
//
//go:embed app.css
var appCSS string

// tailwindImport is app.css's first line, which imports Tailwind. It's there
// for editors, whose Tailwind tooling looks for it.
const tailwindImport = "@import \"tailwindcss\";\n"

// tailwindStyle holds appCSS for the Tailwind browser build, which compiles
// only inline styles of type text/tailwindcss. It leaves out tailwindImport:
// browsers' preload scanners fetch the @imports of every style element,
// whatever its type, which would make each page request /tailwindcss, and
// the build imports Tailwind itself into styles that have no @import.
// app.css mustn't contain "</style", which would end the element early; a
// test checks both.
//
// The element goes before the build's script. The build compiles a style as
// soon as the parser adds it, so after the script, it would compile as much
// of app.css as the network had delivered, and half a style fails. A failure
// ends all of the page's builds, which leaves the page without styles until
// the browser loads it again. Before the script, which blocks the parser, the
// style is always whole.
var tailwindStyle = "<style type=\"text/tailwindcss\">\n" + strings.TrimPrefix(appCSS, tailwindImport) + "</style>"

type server struct {
	cfg Config
	log *slog.Logger
	// flashKey signs the flash's cookie, so that only this process can
	// make a page show a notice (flash.go). It's random, so a restart
	// drops the flashes that are on their way, which lose nothing but a
	// notice.
	flashKey []byte
	// tokenKey encrypts the cookie that carries a new join token to the
	// page that shows it once (jointokens.go). It's random too, so a
	// restart drops a token on its way, which the user creates again.
	tokenKey []byte
}

// Handler returns the UI's handler. serve mounts it at "/", so it serves
// every path that the API and the health checks don't, with a 404 page for
// the paths that it doesn't know. It refuses cross-origin form posts
// (http.CrossOriginProtection), and sets the Content-Security-Policy and the
// Referrer-Policy of every response.
func Handler(cfg Config, log *slog.Logger) http.Handler {
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	s := &server{cfg: cfg, log: log, flashKey: make([]byte, 32), tokenKey: make([]byte, 32)}
	_, _ = rand.Read(s.flashKey) // never fails (crypto/rand)
	_, _ = rand.Read(s.tokenKey)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /static/{hash}/{path...}", serveStatic)
	mux.HandleFunc("POST /theme", s.setTheme)
	// The home page: the projects, under the bar of the viewer's alerts
	// (UI-45). /projects, their page before, goes there.
	mux.HandleFunc("GET /{$}", s.signedIn(s.projectList))
	mux.HandleFunc("GET /projects", s.signedIn(s.toProjectList))
	// The alerts (UI-40): their table, at /alerts since UI-45, an alert's
	// page, the silence menu, and Settings → Alerts.
	mux.HandleFunc("GET /alerts", s.signedIn(s.alertsHome))
	mux.HandleFunc("GET /alerts/table", s.signedIn(s.alertsTable))
	mux.HandleFunc("GET /alerts/events", s.streamViewer(s.alertsEvents))
	mux.HandleFunc("POST /alerts/view", s.signedIn(s.saveAlertView))
	mux.HandleFunc("GET /alerts/{alert_id}", s.signedIn(s.alertPage))
	mux.HandleFunc("POST /alerts/{alert_id}/silence", s.signedIn(s.silenceAlert))
	mux.HandleFunc("POST /alerts/{alert_id}/threshold", s.signedIn(s.setAlertThreshold))
	mux.HandleFunc("GET /settings/alerts", s.signedIn(s.settingsAlertsPage))
	mux.HandleFunc("POST /settings/alerts/silences/{silence_id}", s.signedIn(s.extendSilence))
	mux.HandleFunc("POST /settings/alerts/silences/{silence_id}/end", s.signedIn(s.endSilence))
	mux.HandleFunc("POST /settings/alerts/thresholds", s.signedIn(s.addThreshold))
	mux.HandleFunc("POST /settings/alerts/thresholds/{threshold_id}/delete", s.signedIn(s.deleteThreshold))
	mux.HandleFunc("POST /settings/alerts/rules", s.signedIn(s.addNotification))
	mux.HandleFunc("POST /settings/alerts/rules/{rule_id}/test", s.signedIn(s.testNotification))
	mux.HandleFunc("POST /settings/alerts/rules/{rule_id}/delete", s.signedIn(s.deleteNotification))
	mux.HandleFunc("GET /projects/new", s.signedIn(s.newProject))
	mux.HandleFunc("POST /projects/new", s.signedIn(s.createProject))
	mux.HandleFunc("GET /projects/{id}", s.inProject(s.projectOverview))
	mux.HandleFunc("GET /projects/{id}/overview/events", s.streamInProject(s.serverMetricsEvents))
	// A project's alerts (UI-44): the alerts page's table, of the project
	// alone.
	mux.HandleFunc("GET /projects/{id}/alerts", s.inProject(s.projectAlerts))
	mux.HandleFunc("GET /projects/{id}/alerts/table", s.inProject(s.projectAlertsTable))
	mux.HandleFunc("GET /projects/{id}/alerts/events", s.streamInProject(s.projectAlertsEvents))
	// A project's custom checks (UI-43): the Alerts page's Checks tab.
	mux.HandleFunc("GET /projects/{id}/alerts/checks", s.inProject(s.checksPage))
	mux.HandleFunc("GET /projects/{id}/alerts/checks/new", s.inProject(s.newCheck))
	mux.HandleFunc("POST /projects/{id}/alerts/checks/new", s.inProject(s.createCheck))
	mux.HandleFunc("GET /projects/{id}/alerts/checks/{check_id}/edit", s.inProject(s.editCheck))
	mux.HandleFunc("POST /projects/{id}/alerts/checks/{check_id}/edit", s.inProject(s.updateCheck))
	mux.HandleFunc("POST /projects/{id}/alerts/checks/{check_id}/run", s.inProject(s.runCheckNow))
	mux.HandleFunc("GET /projects/{id}/alerts/checks/{check_id}/delete", s.inProject(s.deleteCheckForm))
	mux.HandleFunc("POST /projects/{id}/alerts/checks/{check_id}/delete", s.inProject(s.deleteCheck))
	// A project's notes (UI-41).
	mux.HandleFunc("GET /projects/{id}/notes", s.projectNotes(s.noteList))
	mux.HandleFunc("GET /projects/{id}/notes/new", s.projectNotes(s.noteEditor))
	mux.HandleFunc("POST /projects/{id}/notes/new", s.projectNotes(s.noteEditorPost))
	mux.HandleFunc("GET /projects/{id}/notes/{note_id}", s.projectNotes(s.showNote))
	mux.HandleFunc("GET /projects/{id}/notes/{note_id}/edit", s.projectNotes(s.noteEditor))
	mux.HandleFunc("POST /projects/{id}/notes/{note_id}/edit", s.projectNotes(s.noteEditorPost))
	mux.HandleFunc("GET /projects/{id}/notes/{note_id}/delete", s.projectNotes(s.deleteNoteForm))
	mux.HandleFunc("POST /projects/{id}/notes/{note_id}/delete", s.projectNotes(s.deleteNote))
	mux.HandleFunc("POST /projects/{id}/notes/{note_id}/{action}", s.projectNotes(s.noteActionPost))
	mux.HandleFunc("GET /projects/{id}/inventory", s.inProject(s.showInventory))
	mux.HandleFunc("GET /projects/{id}/inventory.md", s.inProject(s.downloadInventory))
	mux.HandleFunc("GET /projects/{id}/settings", s.inProject(s.projectSettings))
	mux.HandleFunc("POST /projects/{id}/settings", s.inProject(s.updateProject))
	mux.HandleFunc("GET /projects/{id}/settings/delete", s.inProject(s.deleteProjectForm))
	mux.HandleFunc("POST /projects/{id}/settings/delete", s.inProject(s.deleteProject))
	// A Kubernetes project's cluster-scoped kinds (K8S-14, UI-42), an
	// admin's.
	mux.HandleFunc("POST /projects/{id}/settings/cluster-kinds", s.inProject(s.updateClusterKinds))
	// A project's git binding (UI-42), its settings' Git tab, and its docs,
	// the company docs of the binding's docs/, whose pages link to them.
	mux.HandleFunc("GET /projects/{id}/settings/git", s.inProject(s.projectGitSettings))
	mux.HandleFunc("POST /projects/{id}/settings/git", s.inProject(s.createProjectBinding))
	mux.HandleFunc("GET /projects/{id}/settings/git/delete", s.inProject(s.deleteProjectBindingForm))
	mux.HandleFunc("POST /projects/{id}/settings/git/delete", s.inProject(s.deleteProjectBinding))
	mux.HandleFunc("POST /projects/{id}/settings/git/{action}", s.inProject(s.projectBindingAction))
	mux.HandleFunc("GET /projects/{id}/docs", s.inProject(s.projectDocsIndex))
	mux.HandleFunc("GET /projects/{id}/docs/{path...}", s.inProject(s.projectDocsPage))
	mux.HandleFunc("GET /projects/{id}/members", s.inProject(s.memberList))
	mux.HandleFunc("GET /projects/{id}/members/{user_id}", s.inProject(s.showMember))
	mux.HandleFunc("POST /projects/{id}/members/{user_id}", s.inProject(s.updateMember))
	mux.HandleFunc("GET /projects/{id}/members/{user_id}/remove", s.inProject(s.removeMemberForm))
	mux.HandleFunc("POST /projects/{id}/members/{user_id}/remove", s.inProject(s.removeMember))
	mux.HandleFunc("GET /projects/{id}/ssh-keys", s.inProject(s.sshKeyList))
	mux.HandleFunc("GET /projects/{id}/ssh-keys/new", s.inProject(s.newSSHKey))
	mux.HandleFunc("POST /projects/{id}/ssh-keys/new", s.inProject(s.createSSHKey))
	mux.HandleFunc("GET /projects/{id}/ssh-keys/{key_id}", s.inProject(s.showSSHKey))
	mux.HandleFunc("POST /projects/{id}/ssh-keys/{key_id}", s.inProject(s.updateSSHKey))
	mux.HandleFunc("GET /projects/{id}/ssh-keys/{key_id}/delete", s.inProject(s.deleteSSHKeyForm))
	mux.HandleFunc("POST /projects/{id}/ssh-keys/{key_id}/delete", s.inProject(s.deleteSSHKey))
	mux.HandleFunc("GET /projects/{id}/servers", s.inProject(s.serverList))
	mux.HandleFunc("GET /projects/{id}/servers/new", s.inProject(s.newServer))
	mux.HandleFunc("POST /projects/{id}/servers/probe", s.inProject(s.probeServer))
	mux.HandleFunc("POST /projects/{id}/servers", s.inProject(s.createServer))
	mux.HandleFunc("GET /projects/{id}/servers/{server_id}", s.inProject(s.showServer))
	mux.HandleFunc("POST /projects/{id}/servers/{server_id}", s.inProject(s.updateServer))
	mux.HandleFunc("POST /projects/{id}/servers/{server_id}/ping", s.inProject(s.pingServer))
	mux.HandleFunc("POST /projects/{id}/servers/{server_id}/host-key/accept", s.inProject(s.acceptHostKey))
	mux.HandleFunc("GET /projects/{id}/servers/{server_id}/delete", s.inProject(s.deleteServerForm))
	mux.HandleFunc("POST /projects/{id}/servers/{server_id}/delete", s.inProject(s.deleteServer))
	mux.HandleFunc("GET /projects/{id}/server-commands", s.inProject(s.serverCommandForm))
	mux.HandleFunc("POST /projects/{id}/server-commands", s.inProject(s.runServerCommand))
	mux.HandleFunc("GET /projects/{id}/server-commands/history", s.inProject(s.serverCommandHistory))
	mux.HandleFunc("GET /projects/{id}/server-commands/{exec_id}", s.inProject(s.showServerCommand))
	mux.HandleFunc("GET /projects/{id}/server-commands/{exec_id}/results", s.inProject(s.serverCommandResults))
	mux.HandleFunc("GET /projects/{id}/registries", s.inProject(s.registryList))
	mux.HandleFunc("GET /projects/{id}/registries/new", s.inProject(s.newRegistry))
	mux.HandleFunc("POST /projects/{id}/registries", s.inProject(s.createRegistry))
	mux.HandleFunc("GET /projects/{id}/registries/{registry_id}", s.inProject(s.showRegistry))
	mux.HandleFunc("POST /projects/{id}/registries/{registry_id}", s.inProject(s.updateRegistry))
	mux.HandleFunc("POST /projects/{id}/registries/{registry_id}/test", s.inProject(s.testRegistry))
	mux.HandleFunc("GET /projects/{id}/registries/{registry_id}/delete", s.inProject(s.deleteRegistryForm))
	mux.HandleFunc("POST /projects/{id}/registries/{registry_id}/delete", s.inProject(s.deleteRegistry))
	mux.HandleFunc("GET /projects/{id}/variables", s.inProject(s.variableList))
	mux.HandleFunc("GET /projects/{id}/variables/new", s.inProject(s.newVariable))
	mux.HandleFunc("POST /projects/{id}/variables", s.inProject(s.createVariable))
	mux.HandleFunc("GET /projects/{id}/variables/{name}", s.inProject(s.showVariable))
	mux.HandleFunc("POST /projects/{id}/variables/{name}", s.inProject(s.updateVariable))
	mux.HandleFunc("GET /projects/{id}/variables/{name}/delete", s.inProject(s.deleteVariableForm))
	mux.HandleFunc("POST /projects/{id}/variables/{name}/delete", s.inProject(s.deleteVariable))
	mux.HandleFunc("GET /projects/{id}/playbooks", s.inProject(s.playbookList))
	mux.HandleFunc("GET /projects/{id}/playbooks/new", s.inProject(s.newPlaybook))
	mux.HandleFunc("POST /projects/{id}/playbooks", s.inProject(s.createPlaybook))
	mux.HandleFunc("POST /projects/{id}/playbooks/validate", s.inProject(s.validatePlaybook))
	mux.HandleFunc("GET /projects/{id}/playbooks/{playbook_id}", s.inProject(s.showPlaybook))
	mux.HandleFunc("POST /projects/{id}/playbooks/{playbook_id}", s.inProject(s.updatePlaybook))
	mux.HandleFunc("POST /projects/{id}/playbooks/{playbook_id}/delete", s.inProject(s.deletePlaybook))
	// A playbook from git (GIT-02, UI-42): Detach, and Attach again.
	mux.HandleFunc("POST /projects/{id}/playbooks/{playbook_id}/detach", s.inProject(s.playbookGitAction))
	mux.HandleFunc("POST /projects/{id}/playbooks/{playbook_id}/attach", s.inProject(s.playbookGitAction))
	mux.HandleFunc("GET /projects/{id}/playbooks/{playbook_id}/{action}", s.inProject(s.playbookAction))
	mux.HandleFunc("GET /projects/{id}/playbooks/builtin", s.inProject(s.builtinList))
	mux.HandleFunc("GET /projects/{id}/playbooks/builtin/{key}", s.inProject(s.showBuiltin))
	mux.HandleFunc("GET /projects/{id}/playbooks/builtin/{key}/run", s.inProject(s.newBuiltinRun))
	mux.HandleFunc("POST /projects/{id}/playbooks/builtin/{key}/run", s.inProject(s.startBuiltinRun))
	mux.HandleFunc("GET /projects/{id}/playbooks/platform", s.inProject(s.platformCatalog))
	mux.HandleFunc("GET /projects/{id}/playbooks/platform/{platform_playbook_id}", s.inProject(s.showProjectPlatformPlaybook))
	mux.HandleFunc("GET /projects/{id}/playbooks/platform/{platform_playbook_id}/run", s.inProject(s.newPlatformRun))
	mux.HandleFunc("POST /projects/{id}/playbooks/platform/{platform_playbook_id}/run", s.inProject(s.startPlatformRun))
	mux.HandleFunc("POST /projects/{id}/playbooks/{playbook_id}/run", s.inProject(s.startRun))
	mux.HandleFunc("GET /projects/{id}/runs", s.inProject(s.runList))
	mux.HandleFunc("GET /projects/{id}/runs/{run_id}", s.inProject(s.showRun))
	mux.HandleFunc("GET /projects/{id}/runs/{run_id}/status", s.inProject(s.runStatus))
	mux.HandleFunc("GET /projects/{id}/runs/{run_id}/output.txt", s.inProject(s.runOutputText))
	mux.HandleFunc("GET /projects/{id}/runs/{run_id}/events", s.streamInProject(s.runEvents))
	mux.HandleFunc("GET /projects/{id}/runs/{run_id}/output", s.streamInProject(s.runOutputStream))
	mux.HandleFunc("POST /projects/{id}/runs/{run_id}/cancel", s.inProject(s.cancelRun))
	// A project's jobs (UI-52): "new" and "schedule-preview" are more
	// specific than a job's ID, which is a UUID.
	mux.HandleFunc("GET /projects/{id}/jobs", s.inProject(s.jobList))
	mux.HandleFunc("GET /projects/{id}/jobs/new", s.inProject(s.newJob))
	mux.HandleFunc("POST /projects/{id}/jobs/new", s.inProject(s.createJob))
	mux.HandleFunc("GET /projects/{id}/jobs/schedule-preview", s.inProject(s.schedulePreviewRegion))
	mux.HandleFunc("GET /projects/{id}/jobs/{job_id}", s.inProject(s.showJob))
	mux.HandleFunc("GET /projects/{id}/jobs/{job_id}/edit", s.inProject(s.editJob))
	mux.HandleFunc("POST /projects/{id}/jobs/{job_id}/edit", s.inProject(s.updateJob))
	mux.HandleFunc("POST /projects/{id}/jobs/{job_id}/pause", s.inProject(s.pauseJob))
	mux.HandleFunc("POST /projects/{id}/jobs/{job_id}/resume", s.inProject(s.resumeJob))
	mux.HandleFunc("POST /projects/{id}/jobs/{job_id}/run", s.inProject(s.runJobNow))
	mux.HandleFunc("GET /projects/{id}/jobs/{job_id}/delete", s.inProject(s.deleteJobForm))
	mux.HandleFunc("POST /projects/{id}/jobs/{job_id}/delete", s.inProject(s.deleteJob))
	mux.HandleFunc("GET /projects/{id}/workers", s.inProject(s.workerList))
	mux.HandleFunc("GET /projects/{id}/workers/install", s.inProject(s.newWorkerInstall))
	mux.HandleFunc("POST /projects/{id}/workers/install", s.inProject(s.startWorkerInstall))
	mux.HandleFunc("GET /projects/{id}/workers/downloads/{os}/{arch}", s.inProject(s.workerDownload))
	mux.HandleFunc("GET /projects/{id}/workers/{worker_id}", s.inProject(s.showWorker))
	mux.HandleFunc("GET /projects/{id}/workers/{worker_id}/vitals", s.inProject(s.workerVitals))
	mux.HandleFunc("GET /projects/{id}/workers/{worker_id}/revoke", s.inProject(s.revokeWorkerForm))
	mux.HandleFunc("POST /projects/{id}/workers/{worker_id}/revoke", s.inProject(s.revokeWorker))
	mux.HandleFunc("GET /projects/{id}/join-tokens", s.inProject(s.joinTokenList))
	mux.HandleFunc("POST /projects/{id}/join-tokens", s.inProject(s.createJoinToken))
	mux.HandleFunc("GET /projects/{id}/join-tokens/{join_token_id}/revoke", s.inProject(s.revokeJoinTokenForm))
	mux.HandleFunc("POST /projects/{id}/join-tokens/{join_token_id}/revoke", s.inProject(s.revokeJoinToken))
	mux.HandleFunc("GET /projects/{id}/stacks", s.inSwarmProject(s.stackList))
	mux.HandleFunc("GET /projects/{id}/stacks/new", s.inSwarmProject(s.newStack))
	mux.HandleFunc("POST /projects/{id}/stacks", s.inSwarmProject(s.createStack))
	mux.HandleFunc("POST /projects/{id}/stacks/validate", s.inSwarmProject(s.validateStack))
	mux.HandleFunc("GET /projects/{id}/stacks/{stack_id}", s.inSwarmProject(s.showStack))
	mux.HandleFunc("POST /projects/{id}/stacks/{stack_id}", s.inSwarmProject(s.updateStack))
	// A stack from git (GIT-03, UI-42): Detach, and Attach again.
	mux.HandleFunc("POST /projects/{id}/stacks/{stack_id}/detach", s.inSwarmProject(s.stackGitAction))
	mux.HandleFunc("POST /projects/{id}/stacks/{stack_id}/attach", s.inSwarmProject(s.stackGitAction))
	mux.HandleFunc("GET /projects/{id}/stacks/{stack_id}/delete", s.inSwarmProject(s.deleteStackForm))
	mux.HandleFunc("POST /projects/{id}/stacks/{stack_id}/delete", s.inSwarmProject(s.deleteStack))
	mux.HandleFunc("GET /projects/{id}/stacks/{stack_id}/revisions", s.inSwarmProject(s.revisionList))
	mux.HandleFunc("GET /projects/{id}/stacks/{stack_id}/revisions/{number}", s.inSwarmProject(s.showRevision))
	mux.HandleFunc("POST /projects/{id}/stacks/{stack_id}/revisions/{number}/restore", s.inSwarmProject(s.restoreRevision))
	mux.HandleFunc("GET /projects/{id}/stacks/{stack_id}/deployments", s.inSwarmProject(s.deploymentList))
	mux.HandleFunc("POST /projects/{id}/stacks/{stack_id}/deploy", s.inSwarmProject(s.deployStack))
	mux.HandleFunc("GET /projects/{id}/stacks/{stack_id}/preview", s.inSwarmProject(s.previewStack))
	mux.HandleFunc("GET /projects/{id}/stacks/{stack_id}/remove", s.inSwarmProject(s.removeStackForm))
	mux.HandleFunc("POST /projects/{id}/stacks/{stack_id}/remove", s.inSwarmProject(s.removeStack))
	// A Kubernetes project's namespaces and resources (UI-37), the 404 page
	// in a Swarm project.
	mux.HandleFunc("GET /projects/{id}/namespaces", s.inKubernetesProject(s.namespaceList))
	mux.HandleFunc("GET /projects/{id}/namespaces/new", s.inKubernetesProject(s.newNamespace))
	mux.HandleFunc("POST /projects/{id}/namespaces", s.inKubernetesProject(s.createNamespace))
	mux.HandleFunc("GET /projects/{id}/namespaces/{namespace_id}", s.inKubernetesProject(s.showNamespace))
	mux.HandleFunc("POST /projects/{id}/namespaces/{namespace_id}", s.inKubernetesProject(s.updateNamespace))
	mux.HandleFunc("GET /projects/{id}/namespaces/{namespace_id}/delete", s.inKubernetesProject(s.deleteNamespaceForm))
	mux.HandleFunc("POST /projects/{id}/namespaces/{namespace_id}/delete", s.inKubernetesProject(s.deleteNamespace))
	mux.HandleFunc("GET /projects/{id}/resources", s.inKubernetesProject(s.resourceList))
	mux.HandleFunc("GET /projects/{id}/resources/new", s.inKubernetesProject(s.newResource))
	mux.HandleFunc("POST /projects/{id}/resources", s.inKubernetesProject(s.createResource))
	mux.HandleFunc("POST /projects/{id}/resources/validate", s.inKubernetesProject(s.validateResource))
	mux.HandleFunc("GET /projects/{id}/resources/{resource_id}", s.inKubernetesProject(s.showResource))
	mux.HandleFunc("POST /projects/{id}/resources/{resource_id}", s.inKubernetesProject(s.updateResource))
	// A resource from git (GIT-03, UI-42): Detach, and Attach again.
	mux.HandleFunc("POST /projects/{id}/resources/{resource_id}/detach", s.inKubernetesProject(s.resourceGitAction))
	mux.HandleFunc("POST /projects/{id}/resources/{resource_id}/attach", s.inKubernetesProject(s.resourceGitAction))
	mux.HandleFunc("GET /projects/{id}/resources/{resource_id}/delete", s.inKubernetesProject(s.deleteResourceForm))
	mux.HandleFunc("POST /projects/{id}/resources/{resource_id}/delete", s.inKubernetesProject(s.deleteResource))
	mux.HandleFunc("GET /projects/{id}/resources/{resource_id}/revisions", s.inKubernetesProject(s.resourceRevisionList))
	mux.HandleFunc("GET /projects/{id}/resources/{resource_id}/revisions/{number}", s.inKubernetesProject(s.showResourceRevision))
	mux.HandleFunc("POST /projects/{id}/resources/{resource_id}/revisions/{number}/restore", s.inKubernetesProject(s.restoreResourceRevision))
	mux.HandleFunc("GET /projects/{id}/resources/{resource_id}/deployments", s.inKubernetesProject(s.resourceDeploymentList))
	mux.HandleFunc("POST /projects/{id}/resources/{resource_id}/deploy", s.inKubernetesProject(s.deployResource))
	mux.HandleFunc("GET /projects/{id}/resources/{resource_id}/preview", s.inKubernetesProject(s.previewResource))
	mux.HandleFunc("GET /projects/{id}/resources/{resource_id}/undeploy", s.inKubernetesProject(s.undeployResourceForm))
	mux.HandleFunc("POST /projects/{id}/resources/{resource_id}/undeploy", s.inKubernetesProject(s.undeployResource))
	mux.HandleFunc("GET /projects/{id}/deployments/{deployment_id}", s.inProject(s.showDeployment))
	mux.HandleFunc("GET /projects/{id}/deployments/{deployment_id}/status", s.inProject(s.deploymentStatus))
	mux.HandleFunc("GET /projects/{id}/deployments/{deployment_id}/output.txt", s.inProject(s.deploymentOutputText))
	mux.HandleFunc("GET /projects/{id}/deployments/{deployment_id}/events", s.streamInProject(s.deploymentEvents))
	mux.HandleFunc("GET /projects/{id}/deployments/{deployment_id}/output", s.streamInProject(s.deploymentOutputStream))
	mux.HandleFunc("POST /projects/{id}/deployments/{deployment_id}/cancel", s.inProject(s.cancelDeployment))
	// The Cluster page (UI-28) replaced the live overview, and the
	// cluster's nodes, stacks and services pages, which go to it.
	mux.HandleFunc("GET /projects/{id}/monitoring", s.inClusterProject(s.toCluster))
	mux.HandleFunc("GET /projects/{id}/monitoring/events", s.streamInProject(s.clusterEvents))
	mux.HandleFunc("GET /projects/{id}/cluster", s.inClusterProject(s.clusterPage))
	mux.HandleFunc("GET /projects/{id}/cluster/stacks", s.inSwarmProject(s.toCluster))
	// A Kubernetes project's Cluster page's drawers, logs, terminals and
	// objects (UI-38), the 404 page in a Swarm project.
	kube := "GET /projects/{id}/cluster/namespaces/{namespace}"
	mux.HandleFunc(kube+"/pods/{pod}", s.inKubernetesProject(s.showPod))
	mux.HandleFunc(kube+"/pods/{pod}/panel", s.inKubernetesProject(s.podPanel))
	mux.HandleFunc(kube+"/pods/{pod}/logs", s.inKubernetesProject(s.podLogs))
	mux.HandleFunc(kube+"/pods/{pod}/logs/events", s.streamInProject(s.podLogsEvents))
	mux.HandleFunc(kube+"/pods/{pod}/logs/download", s.inKubernetesProject(s.podLogsDownload))
	mux.HandleFunc(kube+"/pods/{pod}/terminal", s.inKubernetesProject(s.podTerminal))
	mux.HandleFunc(kube+"/pods/{pod}/terminal/session", s.podSession)
	mux.HandleFunc(kube+"/objects/{kind}/{name}", s.inKubernetesProject(s.showObject))
	mux.HandleFunc(kube+"/workloads/{kind}/{name}", s.inKubernetesProject(s.showWorkload))
	mux.HandleFunc(kube+"/workloads/{kind}/{name}/panel", s.inKubernetesProject(s.workloadPanel))
	mux.HandleFunc(kube+"/workloads/{kind}/{name}/logs", s.inKubernetesProject(s.workloadLogs))
	mux.HandleFunc(kube+"/workloads/{kind}/{name}/logs/events", s.streamInProject(s.workloadLogsEvents))
	mux.HandleFunc(kube+"/workloads/{kind}/{name}/refresh", s.inKubernetesProject(s.refreshWorkloadForm))
	mux.HandleFunc(kube+"/workloads/{kind}/{name}/restart", s.inKubernetesProject(s.restartWorkloadForm))
	mux.HandleFunc(kube+"/workloads/{kind}/{name}/webhook/rotate", s.inKubernetesProject(s.rotateWorkloadWebhookForm))
	mux.HandleFunc(kube+"/workloads/{kind}/{name}/webhook/revoke", s.inKubernetesProject(s.revokeWorkloadWebhookForm))
	kubePost := "POST /projects/{id}/cluster/namespaces/{namespace}"
	mux.HandleFunc(kubePost+"/workloads/{kind}/{name}/refresh", s.inKubernetesProject(s.refreshWorkload))
	mux.HandleFunc(kubePost+"/workloads/{kind}/{name}/restart", s.inKubernetesProject(s.restartWorkload))
	mux.HandleFunc(kubePost+"/workloads/{kind}/{name}/webhook", s.inKubernetesProject(s.createWorkloadWebhook))
	mux.HandleFunc(kubePost+"/workloads/{kind}/{name}/webhook/revoke", s.inKubernetesProject(s.revokeWorkloadWebhook))
	mux.HandleFunc("GET /projects/{id}/services", s.inSwarmProject(s.toCluster))
	mux.HandleFunc("GET /projects/{id}/services/{service_id}", s.inSwarmProject(s.showService))
	mux.HandleFunc("GET /projects/{id}/services/{service_id}/panel", s.inSwarmProject(s.servicePanel))
	mux.HandleFunc("GET /projects/{id}/services/{service_id}/logs", s.inSwarmProject(s.serviceLogs))
	mux.HandleFunc("GET /projects/{id}/services/{service_id}/logs/events", s.streamInProject(s.logsEvents))
	mux.HandleFunc("GET /projects/{id}/services/{service_id}/logs/download", s.inSwarmProject(s.logsDownload))
	mux.HandleFunc("GET /projects/{id}/services/{service_id}/terminal", s.inSwarmProject(s.serviceTerminal))
	mux.HandleFunc("GET /projects/{id}/services/{service_id}/terminal/session", s.serviceSession)
	// A service's webhook and Pull latest image (UI-29), from its drawer;
	// the project's webhooks, by service name, since one outlives its
	// service.
	mux.HandleFunc("POST /projects/{id}/services/{service_id}/webhook", s.inSwarmProject(s.createWebhook))
	mux.HandleFunc("GET /projects/{id}/services/{service_id}/webhook/rotate", s.inSwarmProject(s.rotateWebhookForm))
	mux.HandleFunc("GET /projects/{id}/services/{service_id}/refresh", s.inSwarmProject(s.refreshForm))
	mux.HandleFunc("POST /projects/{id}/services/{service_id}/refresh", s.inSwarmProject(s.refreshService))
	// A service's Restart (DEP-12), from its drawer.
	mux.HandleFunc("GET /projects/{id}/services/{service_id}/restart", s.inSwarmProject(s.restartForm))
	mux.HandleFunc("POST /projects/{id}/services/{service_id}/restart", s.inSwarmProject(s.restartService))
	mux.HandleFunc("GET /projects/{id}/webhooks", s.inClusterProject(s.webhookList))
	mux.HandleFunc("GET /projects/{id}/webhooks/{service_name}/revoke", s.inClusterProject(s.revokeWebhookForm))
	mux.HandleFunc("POST /projects/{id}/webhooks/{service_name}/revoke", s.inClusterProject(s.revokeWebhook))
	mux.HandleFunc("GET /projects/{id}/tasks/{task_id}/terminal", s.inSwarmProject(s.taskTerminal))
	mux.HandleFunc("GET /projects/{id}/tasks/{task_id}/terminal/session", s.taskSession)
	// The containers of a bare-metal project's servers (P45), the 404 page
	// in a project of another type.
	mux.HandleFunc("GET /projects/{id}/containers", s.inBareMetalProject(s.containerList))
	container := " /projects/{id}/containers/{server_id}/{container_id}"
	mux.HandleFunc("GET"+container+"/logs", s.inBareMetalProject(s.containerLogs))
	mux.HandleFunc("GET"+container+"/logs/events", s.streamInProject(s.containerLogsEvents))
	mux.HandleFunc("GET"+container+"/logs/download", s.inBareMetalProject(s.containerLogsDownload))
	mux.HandleFunc("GET"+container+"/restart", s.inBareMetalProject(s.restartContainerForm))
	mux.HandleFunc("POST"+container+"/restart", s.inBareMetalProject(s.restartContainer))
	mux.HandleFunc("GET"+container+"/terminal", s.inBareMetalProject(s.containerTerminal))
	mux.HandleFunc("GET"+container+"/terminal/session", s.containerSession)
	mux.HandleFunc("GET /projects/{id}/container-sessions", s.inContainerProject(s.containerSessionList))
	mux.HandleFunc("POST /projects/{id}/container-sessions/{session_id}/end", s.inProject(s.endContainerSession))
	// A bare-metal project's CI jobs (P46), the 404 page in a project of
	// another type.
	mux.HandleFunc("GET /projects/{id}/ci-jobs", s.inBareMetalProject(s.ciRunList))
	mux.HandleFunc("GET /projects/{id}/ci-jobs/table", s.inBareMetalProject(s.ciRunTable))
	mux.HandleFunc("GET /projects/{id}/ci-jobs/events", s.streamInProject(s.ciEvents))
	mux.HandleFunc("GET /projects/{id}/ci-jobs/runs/{run_id}", s.inBareMetalProject(s.showCIRun))
	mux.HandleFunc("GET /projects/{id}/ci-jobs/runs/{run_id}/panel", s.inBareMetalProject(s.ciRunPanel))
	mux.HandleFunc("GET /projects/{id}/ci-jobs/connections", s.inBareMetalProject(s.ciConnectionList))
	mux.HandleFunc("GET /projects/{id}/ci-jobs/connections/new", s.managesCI(s.newCIConnection))
	mux.HandleFunc("POST /projects/{id}/ci-jobs/connections/new", s.managesCI(s.createCIConnection))
	mux.HandleFunc("GET /projects/{id}/ci-jobs/connections/{connection_id}", s.inBareMetalProject(s.showCIConnection))
	mux.HandleFunc("POST /projects/{id}/ci-jobs/connections/{connection_id}", s.managesCI(s.updateCIConnection))
	mux.HandleFunc("GET /projects/{id}/ci-jobs/connections/{connection_id}/secret", s.managesCI(s.ciConfirmForm(replaceCISecret)))
	mux.HandleFunc("POST /projects/{id}/ci-jobs/connections/{connection_id}/secret", s.managesCI(s.replaceCIConnectionSecret))
	mux.HandleFunc("GET /projects/{id}/ci-jobs/connections/{connection_id}/delete", s.managesCI(s.ciConfirmForm(deleteCIConnection)))
	mux.HandleFunc("POST /projects/{id}/ci-jobs/connections/{connection_id}/delete", s.managesCI(s.removeCIConnection))
	mux.HandleFunc("GET /projects/{id}/audit-log", s.inProject(s.projectAuditLog))
	mux.HandleFunc("GET /admin/users", s.signedIn(s.userList))
	mux.HandleFunc("GET /admin/users/{id}", s.signedIn(s.showUser))
	mux.HandleFunc("POST /admin/users/{id}", s.signedIn(s.updateUser))
	mux.HandleFunc("POST /admin/users/{id}/platform-roles", s.signedIn(s.setUserRoles))
	mux.HandleFunc("POST /admin/users/{id}/sessions/revoke", s.signedIn(s.signOutUser))
	mux.HandleFunc("GET /admin/users/{id}/tokens/{token_id}/revoke", s.signedIn(s.revokeUserTokenForm))
	mux.HandleFunc("POST /admin/users/{id}/tokens/{token_id}/revoke", s.signedIn(s.revokeUserToken))
	mux.HandleFunc("POST /admin/users/{id}/mfa/reset", s.signedIn(s.resetUserMFA))
	mux.HandleFunc("POST /admin/users/{id}/sso-links/{link_id}/delete", s.signedIn(s.unlinkUser))
	mux.HandleFunc("GET /admin/users/{id}/remove", s.signedIn(s.removeUserForm))
	mux.HandleFunc("POST /admin/users/{id}/remove", s.signedIn(s.removeUser))
	mux.HandleFunc("GET /admin/invites", s.signedIn(s.inviteList))
	mux.HandleFunc("GET /admin/invites/new", s.signedIn(s.newInvite))
	mux.HandleFunc("POST /admin/invites/new", s.signedIn(s.createInvite))
	mux.HandleFunc("POST /admin/invites/{id}/resend", s.signedIn(s.resendInvite))
	mux.HandleFunc("POST /admin/invites/{id}/revoke", s.signedIn(s.revokeInvite))
	mux.HandleFunc("GET /admin/roles", s.signedIn(s.roleList))
	mux.HandleFunc("GET /admin/roles/new", s.signedIn(s.newRole))
	mux.HandleFunc("POST /admin/roles/new", s.signedIn(s.createRole))
	mux.HandleFunc("GET /admin/roles/{id}", s.signedIn(s.showRole))
	mux.HandleFunc("POST /admin/roles/{id}", s.signedIn(s.updateRole))
	mux.HandleFunc("GET /admin/roles/{id}/delete", s.signedIn(s.deleteRoleForm))
	mux.HandleFunc("POST /admin/roles/{id}/delete", s.signedIn(s.deleteRole))
	// The OpenID Connect providers (UI-53).
	mux.HandleFunc("GET /admin/sso", s.seesSSO(s.ssoProviderList))
	mux.HandleFunc("GET /admin/sso/new", s.managesSSO(s.newSSOProvider))
	mux.HandleFunc("POST /admin/sso/new", s.managesSSO(s.createSSOProvider))
	mux.HandleFunc("GET /admin/sso/{provider_id}", s.seesSSO(s.showSSOProvider))
	mux.HandleFunc("POST /admin/sso/{provider_id}", s.managesSSO(s.updateSSOProvider))
	mux.HandleFunc("GET /admin/sso/{provider_id}/delete", s.managesSSO(s.deleteSSOProviderForm))
	mux.HandleFunc("POST /admin/sso/{provider_id}/delete", s.managesSSO(s.deleteSSOProvider))
	mux.HandleFunc("GET /admin/variables", s.managesVariables(s.platformVariableList))
	mux.HandleFunc("GET /admin/variables/new", s.managesVariables(s.newPlatformVariable))
	mux.HandleFunc("POST /admin/variables", s.managesVariables(s.createPlatformVariable))
	mux.HandleFunc("GET /admin/variables/{name}", s.managesVariables(s.showPlatformVariable))
	mux.HandleFunc("POST /admin/variables/{name}", s.managesVariables(s.updatePlatformVariable))
	mux.HandleFunc("GET /admin/variables/{name}/delete", s.managesVariables(s.deletePlatformVariableForm))
	mux.HandleFunc("POST /admin/variables/{name}/delete", s.managesVariables(s.deletePlatformVariable))
	mux.HandleFunc("GET /admin/playbooks", s.managesPlaybooks(s.platformPlaybookList))
	mux.HandleFunc("GET /admin/playbooks/new", s.managesPlaybooks(s.newPlatformPlaybook))
	mux.HandleFunc("POST /admin/playbooks/new", s.managesPlaybooks(s.createPlatformPlaybook))
	mux.HandleFunc("GET /admin/playbooks/{id}", s.managesPlaybooks(s.showPlatformPlaybook))
	mux.HandleFunc("POST /admin/playbooks/{id}", s.managesPlaybooks(s.updatePlatformPlaybook))
	mux.HandleFunc("GET /admin/playbooks/{id}/delete", s.managesPlaybooks(s.deletePlatformPlaybookForm))
	mux.HandleFunc("POST /admin/playbooks/{id}/delete", s.managesPlaybooks(s.deletePlatformPlaybook))
	mux.HandleFunc("POST /admin/playbooks/{id}/detach", s.managesPlaybooks(s.platformPlaybookGitAction))
	mux.HandleFunc("POST /admin/playbooks/{id}/attach", s.managesPlaybooks(s.platformPlaybookGitAction))
	// The notes' board, and the platform's notes (UI-41).
	mux.HandleFunc("GET /notes", s.signedIn(s.notesBoard))
	mux.HandleFunc("GET /admin/notes", s.platformNotes(s.noteList))
	mux.HandleFunc("GET /admin/notes/new", s.platformNotes(s.noteEditor))
	mux.HandleFunc("POST /admin/notes/new", s.platformNotes(s.noteEditorPost))
	mux.HandleFunc("GET /admin/notes/{note_id}", s.platformNotes(s.showNote))
	mux.HandleFunc("GET /admin/notes/{note_id}/edit", s.platformNotes(s.noteEditor))
	mux.HandleFunc("POST /admin/notes/{note_id}/edit", s.platformNotes(s.noteEditorPost))
	mux.HandleFunc("GET /admin/notes/{note_id}/delete", s.platformNotes(s.deleteNoteForm))
	mux.HandleFunc("POST /admin/notes/{note_id}/delete", s.platformNotes(s.deleteNote))
	mux.HandleFunc("POST /admin/notes/{note_id}/{action}", s.platformNotes(s.noteActionPost))
	mux.HandleFunc("GET /admin/audit-log", s.signedIn(s.auditLog))
	// The git repositories (UI-42), and the platform's bindings of them.
	mux.HandleFunc("GET /admin/git", s.managesGit(s.gitRepoList))
	mux.HandleFunc("GET /admin/git/new", s.managesGit(s.newGitRepo))
	mux.HandleFunc("POST /admin/git/new", s.managesGit(s.createGitRepo))
	mux.HandleFunc("GET /admin/git/{repository_id}", s.managesGit(s.showGitRepo))
	mux.HandleFunc("POST /admin/git/{repository_id}", s.managesGit(s.updateGitRepo))
	mux.HandleFunc("POST /admin/git/{repository_id}/sync", s.managesGit(s.syncGitRepo))
	mux.HandleFunc("POST /admin/git/{repository_id}/host-key/accept", s.managesGit(s.acceptGitHostKey))
	mux.HandleFunc("GET /admin/git/{repository_id}/webhook-secret", s.managesGit(s.rotateGitSecretForm))
	mux.HandleFunc("POST /admin/git/{repository_id}/webhook-secret", s.managesGit(s.rotateGitSecret))
	mux.HandleFunc("GET /admin/git/{repository_id}/delete", s.managesGit(s.deleteGitRepoForm))
	mux.HandleFunc("POST /admin/git/{repository_id}/delete", s.managesGit(s.deleteGitRepo))
	mux.HandleFunc("POST /admin/git/{repository_id}/bindings/{kind}", s.managesGit(s.createPlatformBinding))
	mux.HandleFunc("GET /admin/git/{repository_id}/bindings/{kind}/delete", s.managesGit(s.deletePlatformBindingForm))
	mux.HandleFunc("POST /admin/git/{repository_id}/bindings/{kind}/delete", s.managesGit(s.deletePlatformBinding))
	mux.HandleFunc("POST /admin/git/{repository_id}/bindings/{kind}/{action}", s.managesGit(s.platformBindingAction))
	mux.HandleFunc("GET /setup", s.setupPage)
	mux.HandleFunc("POST /setup", s.setup)
	mux.HandleFunc("GET /sign-in", s.signInPage)
	mux.HandleFunc("POST /sign-in", s.signIn)
	mux.HandleFunc("POST /sign-in/link", s.requestLink)
	mux.HandleFunc("POST /sign-in/redeem", s.redeemLink)
	mux.HandleFunc("POST /sign-in/mfa", s.completeSignIn)
	// Single sign-on (UI-53): its start, and the providers' redirect URI.
	mux.HandleFunc("POST "+ssoPath+"{provider_id}", s.startSSO)
	mux.HandleFunc("GET "+ssoCallbackPath, s.finishSSO)
	mux.HandleFunc("POST /sign-out", s.signOut)
	mux.HandleFunc("GET /accept-invite", s.anyone(s.acceptPage))
	mux.HandleFunc("POST /accept-invite", s.anyone(s.previewInvite))
	mux.HandleFunc("POST /accept-invite/accept", s.anyone(s.acceptInvite))
	mux.HandleFunc("GET /cli", s.signedIn(s.cli))
	mux.HandleFunc("GET /docs", s.docsIndex)
	// The company docs (UI-42) are below /docs/company/, which these hand
	// over (docsRoute).
	mux.HandleFunc("GET /docs/{version}/search", s.docsRoute(s.anyone(s.docsSearch)))
	mux.HandleFunc("GET /docs/{version}/files/{path...}", s.docsRoute(s.docsFile))
	mux.HandleFunc("GET /docs/{version}/{path...}", s.docsRoute(s.anyone(s.docsPage)))
	mux.HandleFunc("GET /device", s.aboutDevice(s.devicePage))
	mux.HandleFunc("POST /device/approve", s.aboutDevice(s.approveDevice))
	mux.HandleFunc("POST /device/deny", s.aboutDevice(s.denyDevice))
	mux.HandleFunc("GET /account", s.signedIn(s.account))
	mux.HandleFunc("POST /account/profile", s.signedIn(s.updateProfile))
	mux.HandleFunc("POST /account/password", s.signedIn(s.changePassword))
	mux.HandleFunc("POST /account/sessions/{id}/revoke", s.signedIn(s.revokeSession))
	mux.HandleFunc("GET /account/tokens/new", s.signedIn(s.newToken))
	mux.HandleFunc("POST /account/tokens/new", s.signedIn(s.createToken))
	mux.HandleFunc("GET /account/tokens/{id}/revoke", s.signedIn(s.revokeMyTokenForm))
	mux.HandleFunc("POST /account/tokens/{id}/revoke", s.signedIn(s.revokeMyToken))
	mux.HandleFunc("GET /account/mfa", s.signedIn(s.mfaPage))
	mux.HandleFunc("POST /account/mfa/setup", s.signedIn(s.startMFA))
	mux.HandleFunc("POST /account/mfa/confirm", s.signedIn(s.confirmMFA))
	mux.HandleFunc("GET /account/mfa/recovery-codes", s.signedIn(s.recoveryCodesPage))
	mux.HandleFunc("POST /account/mfa/recovery-codes", s.signedIn(s.regenerateRecoveryCodes))
	mux.HandleFunc("POST /account/mfa/disable", s.signedIn(s.disableMFA))
	mux.HandleFunc("GET /live/reload", s.liveReload)
	if cfg.Development {
		mux.HandleFunc("GET /styleguide", s.anyone(s.styleguide))
		mux.HandleFunc("GET /styleguide/live", s.signedIn(s.liveDemo))
		mux.HandleFunc("GET /styleguide/live/events", s.streamViewer(s.liveDemoEvents))
		mux.HandleFunc("GET /styleguide/live/state", s.signedIn(s.liveDemoState))
	}
	// Browsers ask for /favicon.ico after every page. There's none, and a
	// plain 404 spares the API the calls of a page for a signed-in user.
	mux.HandleFunc("GET /favicon.ico", http.NotFound)
	mux.HandleFunc("/", s.anyone(s.notFound))
	return withHeaders(http.NewCrossOriginProtection().Handler(mux))
}

// withHeaders sets the Content-Security-Policy and the Referrer-Policy of
// every response of h.
func withHeaders(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		header := w.Header()
		header.Set("Content-Security-Policy", csp)
		header.Set("Referrer-Policy", referrerPolicy)
		h.ServeHTTP(w, r)
	})
}

// page is what the layout shows around a page's content.
type page struct {
	// title is the page's own title, which the layout follows with the
	// product's name.
	title string
	theme theme
	// path is the page's path and query, where the theme switch sends the
	// browser back.
	path string
	// user is the signed-in user, whom the header shows with Sign out, or
	// nil on a page for a browser that isn't signed in.
	user *apiUser
	// nav are the side navigation's sections: none for a browser that
	// isn't signed in, which gets no side navigation.
	nav []navSection
	// switcher is the project switcher, above the side navigation of a
	// project's pages, or nil on a page that isn't in a project.
	switcher *switcher
	// flash is the notice that the redirect to this page left, or nil.
	flash *alert
	// live makes the page a live page, whose head loads htmx and its SSE
	// extension, for its live regions (liveRegion).
	live bool
	// docs makes the page one of the docs' (UI-36), whose header has Sign
	// in for a browser that isn't signed in. Other pages for such a
	// browser have Docs there instead.
	docs bool
	// source is where the master's source is, which the page's footer
	// links (Config.SourceURL), or "" for no footer.
	source string
	// wide lets the content take the window's full width, without the
	// 896px cap, for a page of wide tables, the Cluster page (UI-57); and
	// drawer says that a drawer is open over it, so that from drawerRoom
	// up the content makes room for it rather than sit under it.
	wide, drawer bool
}

// mainClass is the classes of the page's content, main: 896px at most,
// unless it's wide; with a drawer open, from 2xl, 1536px, a right margin
// of the drawer's width, sm:w-xl's 36rem, so that the content keeps 640px
// beside the side navigation's 256px and the drawer (UI-57). Below it, the
// drawer covers the content, as there's no room for both.
func (p page) mainClass() string {
	c := "w-full max-w-4xl min-w-0 p-8"
	if p.wide {
		c = "w-full min-w-0 p-8"
	}
	if p.drawer {
		c += " 2xl:mr-144"
	}
	return c
}

// tabTitle returns the title of the browser's tab: the page's title, then
// its project's name, on a project's page, then the product's name.
func (p page) tabTitle() string {
	title := p.title
	if p.switcher != nil {
		title += " · " + p.switcher.current.Name
	}
	return title + " · myLab"
}

// navSection is a section of the side navigation: its links, under its
// title, if it has one.
type navSection struct {
	title string
	items []navItem
}

// id is the id of the section's title, which names its list of links.
func (sec navSection) id() string {
	return "nav-" + strings.ToLower(strings.ReplaceAll(sec.title, " ", "-"))
}

// navItem is a link of the side navigation.
type navItem struct {
	label, href string
	icon        iconName
	// count, if it's set, is the Alerts link's count of the viewer's
	// firing alerts (UI-40).
	count *navCount
	// below is the path of the pages that the link leads to as well, if
	// they aren't below href: /projects/new, for the list of projects at
	// "/".
	below string
	// current marks the link of the page that the browser is on, or of a
	// page below it.
	current bool
}

// newPage returns the frame of the page that answers r, for v, the
// signed-in user, or for a browser that isn't signed in when v is nil. On a
// project's page, whose viewer inProject loaded with the project, the side
// navigation is the project's, under the project switcher.
func (s *server) newPage(r *http.Request, v *viewer, title string) page {
	p := page{title: title, theme: themeOf(r), path: r.URL.RequestURI(), flash: s.flash(r), source: s.cfg.SourceURL}
	switch {
	case v == nil:
	case v.project != nil:
		p.user = &v.user
		p.switcher = s.newSwitcher(r, v)
		nav := projectNav(*v.project, v.perms)
		if v.perms.canInProject("alerts.read") {
			// The project's Alerts link, after Overview (UI-44), counts the
			// project's alone.
			count := s.navCount(v, v.project.ID)
			nav[0].items[1].count = &count
		}
		p.nav = s.nav(r.URL.Path, nav)
	default:
		p.user = &v.user
		count := s.navCount(v, "")
		p.nav = s.nav(r.URL.Path, platformNav(v.perms, &count))
	}
	return p
}

// nav returns the side navigation of a signed-in user's page at path: the
// sections, then, in development, the Development section. The link of
// the page, or of the nearest page above it, is current: the link whose
// path is the longest that path is, or is below.
func (s *server) nav(path string, sections []navSection) []navSection {
	if s.cfg.Development {
		sections = append(sections, navSection{title: "Development", items: []navItem{
			{label: "Styleguide", href: "/styleguide", icon: iconColorPalette},
		}})
	}
	var current *navItem
	longest := 0
	for _, sec := range sections {
		for i := range sec.items {
			item := &sec.items[i]
			for _, scope := range []string{item.href, item.below} {
				if covers(scope, path) && len(scope) > longest {
					current, longest = item, len(scope)
				}
			}
		}
	}
	if current != nil {
		current.current = true
	}
	return sections
}

// covers reports whether path is scope's page, or a page below it. Every
// page is below "/", so "/" covers only itself.
func covers(scope, path string) bool {
	return scope != "" && (path == scope || scope != "/" && strings.HasPrefix(path, scope+"/"))
}

// render writes the page c with status. Pages are never cached, since they
// show the caller's own data. Rendering a page shows the flash, if the
// request has one, so its cookie goes.
func (s *server) render(w http.ResponseWriter, r *http.Request, status int, c templ.Component) {
	var buf bytes.Buffer
	if err := c.Render(r.Context(), &buf); err != nil {
		s.log.Error("can't render a page", "path", r.URL.Path, "error", err.Error())
		http.Error(w, "Internal server error", http.StatusInternalServerError)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	if _, err := r.Cookie(s.cookieName(flashCookie)); err == nil {
		s.deleteFlash(w)
	}
	w.WriteHeader(status)
	_, _ = buf.WriteTo(w)
}

// notFound serves the paths that no page has.
func (s *server) notFound(w http.ResponseWriter, r *http.Request, v *viewer) {
	s.render(w, r, http.StatusNotFound, notFoundPage(s.newPage(r, v, "Page not found")))
}
