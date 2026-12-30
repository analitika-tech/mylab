package web

import (
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/a-h/templ"
)

// A bare-metal project's CI jobs (P46): the workflow runs that the webhooks
// of its connections told of, each with its jobs, and their steps where the
// forge sends them; and the connections. They aren't the project's jobs, its
// playbooks on a schedule (UI-52).

// ciNotAllowed is the 403 page's message of the pages that change the
// connections.
const ciNotAllowed = "Connecting forges to the project's CI jobs requires the permission git_bindings.manage."

// ciRunsPageSize is how many runs a page of the list shows.
const ciRunsPageSize = 25

// The live regions of the CI jobs' pages, and the event that makes them load
// again.
const (
	ciRunsID   = "ci-runs"
	ciRunID    = "ci-run"
	ciChanged  = "changed"
	ciEventsOf = "ci_run."
)

// The states and the results of runs, jobs and steps.
const (
	ciBlocked   = "blocked"
	ciWaiting   = "waiting"
	ciRunning   = "running"
	ciCompleted = "completed"
	ciUnknown   = "unknown"
	ciSuccess   = "success"
	ciFailure   = "failure"
	ciCancelled = "cancelled"
	ciSkipped   = "skipped"
	ciTimedOut  = "timed_out"
)

// The forges that connect.
const (
	forgeGitHub  = "github"
	forgeForgejo = "forgejo"
)

// apiCIRun is a run of a workflow, one for all of its attempts.
type apiCIRun struct {
	ID         string `json:"id"`
	Connection struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	} `json:"connection"`
	Forge      string  `json:"forge"`
	Repository string  `json:"repository"`
	Workflow   *string `json:"workflow"`
	Branch     *string `json:"branch"`
	Event      *string `json:"event"`
	// URL is the run on the forge, http:// or https://, or nil.
	URL             *string    `json:"url"`
	Attempt         int        `json:"attempt"`
	Status          string     `json:"status"`
	Result          *string    `json:"result"`
	JobsTotal       int        `json:"jobs_total"`
	JobsDone        int        `json:"jobs_done"`
	StartedAt       *time.Time `json:"started_at"`
	EndedAt         *time.Time `json:"ended_at"`
	DurationSeconds *int64     `json:"duration_seconds"`
	// TimesApproximate says that the times are when the deliveries came.
	TimesApproximate bool      `json:"times_approximate"`
	CreatedAt        time.Time `json:"created_at"`
	UpdatedAt        time.Time `json:"updated_at"`
}

// apiCIStep is a step of a job.
type apiCIStep struct {
	Number          int     `json:"number"`
	Name            string  `json:"name"`
	Status          string  `json:"status"`
	Result          *string `json:"result"`
	DurationSeconds *int64  `json:"duration_seconds"`
}

// apiCIJob is an attempt of a run's job.
type apiCIJob struct {
	ID               string      `json:"id"`
	Name             string      `json:"name"`
	Attempt          int         `json:"attempt"`
	Superseded       bool        `json:"superseded"`
	Labels           []string    `json:"labels"`
	Runner           *string     `json:"runner"`
	URL              *string     `json:"url"`
	Status           string      `json:"status"`
	Result           *string     `json:"result"`
	QueuedAt         *time.Time  `json:"queued_at"`
	StartedAt        *time.Time  `json:"started_at"`
	EndedAt          *time.Time  `json:"ended_at"`
	DurationSeconds  *int64      `json:"duration_seconds"`
	TimesApproximate bool        `json:"times_approximate"`
	Steps            []apiCIStep `json:"steps"`
}

// apiCIConnection is a webhook of a forge: never its secret.
type apiCIConnection struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Forge      string `json:"forge"`
	ForgeURL   string `json:"forge_url"`
	WebhookURL string `json:"webhook_url"`
	// Status is waiting, connected or no_jobs.
	Status          string     `json:"status"`
	LastDeliveryAt  *time.Time `json:"last_delivery_at"`
	LastEvent       *string    `json:"last_event"`
	LastJobAt       *time.Time `json:"last_job_at"`
	LastProblem     *string    `json:"last_problem"`
	LastProblemAt   *time.Time `json:"last_problem_at"`
	SecretChangedAt time.Time  `json:"secret_changed_at"`
	CreatedAt       time.Time  `json:"created_at"`
}

// apiCIConnectionWithSecret is a connection with its webhook's secret, which
// only its creation and a replacement show.
type apiCIConnectionWithSecret struct {
	apiCIConnection
	WebhookSecret string `json:"webhook_secret"`
}

// ciConnectionRequest is the body of a connection's creation, and of its
// change, which has no forge.
type ciConnectionRequest struct {
	Forge    string `json:"forge,omitempty"`
	ForgeURL string `json:"forge_url,omitempty"`
	Name     string `json:"name,omitempty"`
}

// ciStatus returns how the state of a run, a job or a step shows: its icon
// and its label.
func ciStatus(state string, result *string) (status, string) {
	switch state {
	case ciBlocked:
		return statusInactive, "Blocked"
	case ciWaiting:
		return statusPending, "Waiting"
	case ciRunning:
		return statusPending, "Running"
	case ciUnknown:
		return statusWarning, "Unknown"
	}
	switch str(result) {
	case ciSuccess:
		return statusSuccess, "Succeeded"
	case ciFailure:
		return statusFailed, "Failed"
	case ciTimedOut:
		return statusFailed, "Timed out"
	case ciCancelled:
		return statusInactive, "Cancelled"
	case ciSkipped:
		return statusInactive, "Skipped"
	}
	return statusInactive, "Ended"
}

// ciTook says how long something took: "2m 5s", "about 2m 5s" when the times
// are the deliveries', or "—" when that's unknown.
func ciTook(seconds *int64, approximate bool) string {
	if seconds == nil {
		return "—"
	}
	d := formatDuration(time.Duration(*seconds) * time.Second)
	if approximate {
		return "about " + d
	}
	return d
}

// workflow names the run's workflow.
func (r apiCIRun) workflow() string {
	if w := str(r.Workflow); w != "" {
		return w
	}
	return "Unnamed workflow"
}

// source says what the run is of: its branch, and what started it.
func (r apiCIRun) source() string {
	parts := []string{}
	for _, p := range []*string{r.Branch, r.Event} {
		if str(p) != "" {
			parts = append(parts, *p)
		}
	}
	return strings.Join(parts, " · ")
}

// jobs says how many of the run's jobs have ended.
func (r apiCIRun) jobs() string {
	if r.JobsTotal == 0 {
		return "—"
	}
	return strconv.Itoa(r.JobsDone) + " of " + strconv.Itoa(r.JobsTotal)
}

// took says how long the run took.
func (r apiCIRun) took() string { return ciTook(r.DurationSeconds, r.TimesApproximate) }

// runner says where the job runs, or on which labels it waits.
func (j apiCIJob) runner() string { return orDash(str(j.Runner)) }

// stepsDone says how many of the job's steps have ended.
func (j apiCIJob) stepsDone() string {
	n := 0
	for _, s := range j.Steps {
		if s.Status == ciCompleted {
			n++
		}
	}
	return strconv.Itoa(n) + " of " + strconv.Itoa(len(j.Steps)) + " steps"
}

// statusOf returns how the connection shows: its icon and its label.
func (c apiCIConnection) statusOf() (status, string) {
	switch {
	case c.failing():
		return statusFailed, "Refusing deliveries"
	case c.Status == "waiting":
		return statusPending, "Waiting for the first delivery"
	case c.Status == "no_jobs":
		return statusWarning, "No jobs in the deliveries"
	}
	return statusSuccess, "Connected"
}

// failing reports whether the last delivery that came was refused.
func (c apiCIConnection) failing() bool {
	return c.LastProblem != nil && (c.LastDeliveryAt == nil || c.LastProblemAt != nil && c.LastProblemAt.After(*c.LastDeliveryAt))
}

// problem says why a delivery was refused, and what to do, as sentences.
func (c apiCIConnection) problem() string {
	switch str(c.LastProblem) {
	case "missing_signature":
		return "A delivery had no signature: the forge's webhook has no secret. Give it this connection's, or replace the secret when nobody has it anymore."
	case "bad_signature":
		return "A delivery's signature didn't match: the forge's webhook has another secret. Give it this connection's, or replace the secret when nobody has it anymore."
	case "wrong_forge":
		return "A delivery came from another forge than " + forgeLabel(c.Forge) + ". Connect that forge on its own, with its own URL and secret."
	case "invalid_payload":
		return "A delivery couldn't be read. Check that the forge's webhook sends JSON, and that a Forgejo is version 17 or newer."
	case "rate_limited":
		return "More than 3,000 deliveries came in a minute, and the rest were refused. Connect fewer repositories, or send some of them to another project."
	}
	return "A delivery was refused."
}

// The paths of the CI jobs, in the API.
func ciAPIPath(projectID, rest string) string {
	return "/projects/" + url.PathEscape(projectID) + "/ci-jobs/" + rest
}

func ciConnectionAPIPath(projectID, id string) string {
	return ciAPIPath(projectID, "connections/"+url.PathEscape(id))
}

// The paths of the CI jobs' pages.
func (p apiProject) ciJobsPath() string { return projectPath(p.ID) + "/ci-jobs" }
func (p apiProject) ciRunPath(id string) string {
	return p.ciJobsPath() + "/runs/" + url.PathEscape(id)
}
func (p apiProject) ciConnectionsPath() string { return p.ciJobsPath() + "/connections" }
func (p apiProject) ciConnectionPath(id string) string {
	return p.ciConnectionsPath() + "/" + url.PathEscape(id)
}

// newCIConnectionPath returns the path of the form that connects the forge.
func (p apiProject) newCIConnectionPath(forge string) string {
	return p.ciConnectionsPath() + "/new?" + url.Values{"forge": {forge}}.Encode()
}

// managesCI is inBareMetalProject for the pages that change the connections:
// the others get the 403 page, without a call to the API.
func (s *server) managesCI(h projectHandler) http.HandlerFunc {
	return s.inBareMetalProject(func(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
		if !v.perms.canInProject("git_bindings.manage") {
			s.notAllowed(w, r, v, ciNotAllowed)
			return
		}
		h(w, r, v, proj)
	})
}

// ciConnections returns the project's connections.
func (c *apiClient) ciConnections(projectID string) ([]apiCIConnection, error) {
	return listAll[apiCIConnection](c, ciAPIPath(projectID, "connections"))
}

// ciConnection returns the project's connection with id.
func (c *apiClient) ciConnection(projectID, id string) (apiCIConnection, error) {
	var out apiCIConnection
	err := c.call(http.MethodGet, ciConnectionAPIPath(projectID, id), nil, &out)
	return out, err
}

// ciFilter is the list's filters, from its query: the forge, a part of the
// repository's name, the state, which is a status, or a completed run's
// result, and how long ago the run was first heard of; and the API's
// next_cursor of the page before, or "".
type ciFilter struct{ forge, repository, state, age, cursor string }

// The choices of the filters.
var (
	ciForgeOptions = []selectOption{{"", "Any"}, {forgeGitHub, "GitHub"}, {forgeForgejo, "Forgejo"}}
	ciStateOptions = []selectOption{
		{"", "Any"}, {ciWaiting, "Waiting"}, {ciRunning, "Running"}, {ciSuccess, "Succeeded"}, {ciFailure, "Failed"},
		{ciTimedOut, "Timed out"}, {ciCancelled, "Cancelled"}, {ciSkipped, "Skipped"}, {"other", "Ended otherwise"}, {ciUnknown, "Unknown"},
	}
	ciAgeOptions = []selectOption{{"", "Last 30 days"}, {"1h", "Last hour"}, {"24h", "Last 24 hours"}, {"168h", "Last 7 days"}}
)

// oneOf returns value if it's one of the options, or "".
func oneOf(value string, options []selectOption) string {
	if slices.ContainsFunc(options, func(o selectOption) bool { return o.value == value }) {
		return value
	}
	return ""
}

func ciFilterOf(r *http.Request) ciFilter {
	q := r.URL.Query()
	return ciFilter{
		forge: oneOf(q.Get("forge"), ciForgeOptions), repository: strings.TrimSpace(q.Get("repository")),
		state: oneOf(q.Get("state"), ciStateOptions), age: oneOf(q.Get("age"), ciAgeOptions), cursor: q.Get("cursor"),
	}
}

// filtered reports whether a filter is set, whatever the cursor.
func (f ciFilter) filtered() bool {
	f.cursor = ""
	return f != ciFilter{}
}

// path returns path with the filters as its query.
func (f ciFilter) path(path string) string {
	q := url.Values{}
	for name, value := range map[string]string{
		"forge": f.forge, "repository": f.repository, "state": f.state, "age": f.age, "cursor": f.cursor,
	} {
		if value != "" {
			q.Set(name, value)
		}
	}
	if len(q) == 0 {
		return path
	}
	return path + "?" + q.Encode()
}

// ciRuns returns a page of the project's runs that the filters select.
func (c *apiClient) ciRuns(projectID string, f ciFilter, now time.Time) (apiPage[apiCIRun], error) {
	q := url.Values{"limit": {strconv.Itoa(ciRunsPageSize)}}
	set := func(name, value string) {
		if value != "" {
			q.Set(name, value)
		}
	}
	set("forge", f.forge)
	set("repository", f.repository)
	set("cursor", f.cursor)
	switch f.state {
	case ciWaiting, ciRunning, ciUnknown:
		set("status", f.state)
	default:
		set("result", f.state)
	}
	if d, err := time.ParseDuration(f.age); err == nil {
		set("since", now.Add(-d).UTC().Format(time.RFC3339))
	}
	var page apiPage[apiCIRun]
	err := c.call(http.MethodGet, ciAPIPath(projectID, "runs?"+q.Encode()), nil, &page)
	return page, err
}

// ciRunsView is the list of the project's CI runs: a page of them, with the
// filters, and the connections.
type ciRunsView struct {
	project     apiProject
	filter      ciFilter
	runs        []apiCIRun
	next        string
	connections []apiCIConnection
	canManage   bool
}

// tablePath returns the path of the list's region, and eventsPath that of
// the stream that makes it load again.
func (v ciRunsView) tablePath() string  { return v.filter.path(v.project.ciJobsPath() + "/table") }
func (v ciRunsView) eventsPath() string { return v.project.ciJobsPath() + "/events" }

// olderPath and newestPath return the paths of the next page, and of the
// first, with the same filters.
func (v ciRunsView) olderPath() string {
	f := v.filter
	f.cursor = v.next
	return f.path(v.project.ciJobsPath())
}

func (v ciRunsView) newestPath() string {
	f := v.filter
	f.cursor = ""
	return f.path(v.project.ciJobsPath())
}

// failing returns the connections whose last delivery was refused.
func (v ciRunsView) failing() []apiCIConnection {
	var out []apiCIConnection
	for _, c := range v.connections {
		if c.failing() {
			out = append(out, c)
		}
	}
	return out
}

// empty says why the list has no runs.
func (v ciRunsView) empty() string {
	switch {
	case v.filter.filtered():
		return "No run matches the filters."
	case v.filter.cursor != "":
		return "There are no older runs."
	case !slices.ContainsFunc(v.connections, func(c apiCIConnection) bool { return c.LastDeliveryAt != nil }):
		return "No delivery has come yet. Add the connection's webhook on the forge, then start a workflow."
	}
	return "No run yet. The next workflow that runs shows here: nothing from before the connection does."
}

func (v ciRunsView) forgeField() selectField {
	return selectField{id: "forge", name: "forge", label: "Forge", value: v.filter.forge, options: ciForgeOptions}
}

func (v ciRunsView) repositoryField() formField {
	return formField{id: "repository", name: "repository", label: "Repository", kind: "text", value: v.filter.repository, verbatim: true}
}

func (v ciRunsView) stateField() selectField {
	return selectField{id: "state", name: "state", label: "State", value: v.filter.state, options: ciStateOptions}
}

func (v ciRunsView) ageField() selectField {
	return selectField{id: "age", name: "age", label: "Time", value: v.filter.age, options: ciAgeOptions}
}

// loadCIRuns returns the list that r asks for.
func (s *server) loadCIRuns(r *http.Request, v *viewer, proj apiProject) (ciRunsView, error) {
	cv := ciRunsView{project: proj, filter: ciFilterOf(r), canManage: v.perms.canInProject("git_bindings.manage")}
	var err error
	if cv.connections, err = v.api.ciConnections(proj.ID); err != nil || len(cv.connections) == 0 {
		return cv, err
	}
	page, err := v.api.ciRuns(proj.ID, cv.filter, time.Now())
	cv.runs, cv.next = page.Items, str(page.NextCursor)
	return cv, err
}

// ciRunList serves GET /projects/{id}/ci-jobs: the runs, live.
func (s *server) ciRunList(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	cv, err := s.loadCIRuns(r, v, proj)
	if err != nil {
		s.failPage(w, r, v, err)
		return
	}
	p := s.newPage(r, v, "CI jobs")
	p.live = len(cv.connections) > 0
	s.render(w, r, http.StatusOK, ciRunsPage(p, cv))
}

// ciRunTable serves GET /projects/{id}/ci-jobs/table: the list's region,
// which a change gets again.
func (s *server) ciRunTable(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	cv, err := s.loadCIRuns(r, v, proj)
	if err != nil {
		a, status := s.failure(r, err)
		s.render(w, r, status, ciRegionFailed(ciRunsID, a))
		return
	}
	s.render(w, r, http.StatusOK, ciRunsTable(cv))
}

// ciEvents serves GET /projects/{id}/ci-jobs/events: the stream of the
// changes of the project's runs, or, with ?run=, of that run alone, each of
// which makes the page's region load again.
func (s *server) ciEvents(w http.ResponseWriter, r *http.Request, v *viewer) {
	run := r.URL.Query().Get("run")
	q := url.Values{"project_id": {r.PathValue("id")}, "type": {ciEventsOf}}
	s.serveLive(w, r, v, liveFeed{path: "/events?" + q.Encode(), fresh: true, render: func(e apiEvent) (string, templ.Component, bool) {
		var d struct {
			Resource struct {
				ID string `json:"id"`
			} `json:"resource"`
		}
		if json.Unmarshal(e.data, &d) != nil || run != "" && d.Resource.ID != run {
			return "", nil, false
		}
		// The region loads itself again; an event needs some data.
		return ciChanged, templ.Raw("1"), true
	}})
}

// ciRunView is a run's page: the run, and its jobs, those of the latest
// attempts, then the earlier ones, which a rerun replaced.
type ciRunView struct {
	project       apiProject
	run           apiCIRun
	jobs, earlier []apiCIJob
}

func (v ciRunView) panelPath() string { return v.project.ciRunPath(v.run.ID) + "/panel" }
func (v ciRunView) eventsPath() string {
	return v.project.ciJobsPath() + "/events?" + url.Values{"run": {v.run.ID}}.Encode()
}

// withoutSteps reports whether the run has jobs, and the forge sends no
// steps.
func (v ciRunView) withoutSteps() bool { return v.run.Forge == forgeForgejo }

func (s *server) loadCIRun(r *http.Request, v *viewer, proj apiProject) (ciRunView, error) {
	rv, id := ciRunView{project: proj}, url.PathEscape(r.PathValue("run_id"))
	if err := v.api.call(http.MethodGet, ciAPIPath(proj.ID, "runs/"+id), nil, &rv.run); err != nil {
		return rv, err
	}
	jobs, err := listAll[apiCIJob](v.api, ciAPIPath(proj.ID, "runs/"+id+"/jobs"))
	for _, j := range jobs {
		if j.Superseded {
			rv.earlier = append(rv.earlier, j)
		} else {
			rv.jobs = append(rv.jobs, j)
		}
	}
	return rv, err
}

// showCIRun serves GET /projects/{id}/ci-jobs/runs/{run_id}: the run, live.
func (s *server) showCIRun(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	rv, err := s.loadCIRun(r, v, proj)
	if err != nil {
		s.failPage(w, r, v, err)
		return
	}
	p := s.newPage(r, v, rv.run.workflow())
	p.live = true
	s.render(w, r, http.StatusOK, ciRunPage(p, rv))
}

// ciRunPanel serves GET …/ci-jobs/runs/{run_id}/panel: the run's region.
func (s *server) ciRunPanel(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	rv, err := s.loadCIRun(r, v, proj)
	if err != nil {
		a, status := s.failure(r, err)
		s.render(w, r, status, ciRegionFailed(ciRunID, a))
		return
	}
	s.render(w, r, http.StatusOK, ciRunRegion(rv))
}
