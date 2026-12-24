package web

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/a-h/templ"
)

// The messages of the 403 pages of the runs' pages, which say what each
// takes.
const (
	runsNotAllowed      = "Seeing the project's playbook runs requires the permission playbook_runs.read."
	startRunNotAllowed  = "Starting a playbook run requires the permission playbook_runs.execute."
	cancelRunNotAllowed = "Cancelling a playbook run requires the permission playbook_runs.cancel."
)

// runsPageSize is how many runs a page of the list shows.
const runsPageSize = 50

// The statuses of a run.
const (
	runQueued    = "queued"
	runRunning   = "running"
	runSucceeded = "succeeded"
	runFailed    = "failed"
	runCancelled = "cancelled"
)

// runStatuses are the statuses of a run, in the order that the filter
// lists them.
var runStatuses = []string{runQueued, runRunning, runSucceeded, runFailed, runCancelled}

// The modes of a run.
const (
	modeCheck = "check"
	modeRun   = "run"
)

// The events of a run's page's streams: the run, as it changes; the run
// once it has finished, after which the page stops following it; a chunk
// of its output; and the output's end, after which the page stops
// following that.
const (
	runEventName      = "run"
	runFinishedEvent  = "finished"
	outputEventName   = "output"
	outputEndedEvent  = "done"
	runStatusID       = "run-status"
	runOutputID       = "run-output"
	runContentFieldID = "run-content"
)

// apiRunPlaybook is the playbook that a run copied when it was created.
type apiRunPlaybook struct {
	// ID is the project's playbook's, and PlatformPlaybookID the platform
	// playbook's: one of them, or neither for a built-in, and once the
	// playbook is deleted.
	ID                 *string `json:"id"`
	PlatformPlaybookID *string `json:"platform_playbook_id"`
	// BuiltinKey is the built-in's key, or nil for a saved playbook.
	BuiltinKey *string `json:"builtin_key"`
	Name       string  `json:"name"`
	// Version is the saved playbook's, or nil for a built-in.
	Version     *int64 `json:"version"`
	ContentHash string `json:"content_hash"`
}

// apiVariableUsed is a variable that a run or a deployment used: never its
// value.
type apiVariableUsed struct {
	Name    string `json:"name"`
	Version int64  `json:"version"`
	Secret  bool   `json:"secret"`
	// Scope is project, or platform for a variable of the platform's.
	Scope string `json:"scope"`
}

// apiRunError is why a run failed.
type apiRunError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// apiRunJob is the job that started a run (RUN-10): at its time, as its
// owner, or by Run now, as whoever asked.
type apiRunJob struct {
	ID string `json:"id"`
	// Name is the job's name now.
	Name string `json:"name"`
}

// apiRun is a playbook run, as the API lists it, and as its
// playbook_run.updated events carry it.
type apiRun struct {
	ID       string         `json:"id"`
	Playbook apiRunPlaybook `json:"playbook"`
	// Mode is run or check, a dry run.
	Mode   string `json:"mode"`
	Status string `json:"status"`
	// ServerIDs are the servers that the run targets, in the order of
	// their names when it was created.
	ServerIDs []string `json:"server_ids"`
	// ExtraVarKeys are the top-level keys of its extra vars, whose values
	// aren't stored.
	ExtraVarKeys   []string          `json:"extra_var_keys"`
	VariablesUsed  []apiVariableUsed `json:"variables_used"`
	TimeoutSeconds int64             `json:"timeout_seconds"`
	// ExitCode is ansible-playbook's, or nil until it exits.
	ExitCode *int `json:"exit_code"`
	// Error is why the run failed, or nil.
	Error           *apiRunError `json:"error"`
	OutputBytes     int64        `json:"output_bytes"`
	OutputTruncated bool         `json:"output_truncated"`
	CreatedAt       time.Time    `json:"created_at"`
	StartedAt       *time.Time   `json:"started_at"`
	FinishedAt      *time.Time   `json:"finished_at"`
	// CancelledBy is the ID of the user who cancelled it, or nil.
	CancelledBy *string `json:"cancelled_by"`
	// Job is the job that started it, or nil for a run that someone
	// started, and once the job is deleted.
	Job *apiRunJob `json:"job"`
}

// apiRunDetail is a run, with the content of the playbook that it
// executes, as it was when the run was created.
type apiRunDetail struct {
	apiRun
	PlaybookContent string `json:"playbook_content"`
}

// startRunRequest is the body of POST /projects/{id}/playbook-runs.
type startRunRequest struct {
	PlaybookID         string          `json:"playbook_id,omitempty"`
	PlatformPlaybookID string          `json:"platform_playbook_id,omitempty"`
	Builtin            string          `json:"builtin,omitempty"`
	Mode               string          `json:"mode"`
	ServerIDs          []string        `json:"server_ids,omitempty"`
	ExtraVars          json.RawMessage `json:"extra_vars,omitempty"`
	TimeoutSeconds     int             `json:"timeout_seconds,omitempty"`
}

// active reports whether the run is queued or running.
func (r apiRun) active() bool { return r.Status == runQueued || r.Status == runRunning }

// statusOf returns how the run's status shows: its icon and its label.
func (r apiRun) statusOf() (status, string) { return lifecycleStatus(r.Status) }

// lifecycleStatus returns how a run's or a deployment's status shows: its
// icon and its label.
func lifecycleStatus(s string) (status, string) {
	switch s {
	case runQueued:
		return statusPending, "Queued"
	case runRunning:
		return statusPending, "Running"
	case runSucceeded:
		return statusSuccess, "Succeeded"
	case runFailed:
		return statusFailed, "Failed"
	case runCancelled:
		return statusInactive, "Cancelled"
	}
	return statusInactive, s
}

// modeLabel says what the run's mode is: Dry run, or Apply.
func (r apiRun) modeLabel() string { return modeLabel(r.Mode) }

func modeLabel(mode string) string {
	if mode == modeCheck {
		return "Dry run"
	}
	return "Apply"
}

// duration says how long the run executed, "2m 5s", or "" while it hasn't
// both started and finished.
func (r apiRun) duration() string {
	if r.StartedAt == nil || r.FinishedAt == nil {
		return ""
	}
	return formatDuration(r.FinishedAt.Sub(*r.StartedAt))
}

// formatDuration returns d to the second: "45s", "2m 5s", "1h 3m 0s".
func formatDuration(d time.Duration) string {
	d = d.Round(time.Second)
	h, m, s := int(d.Hours()), int(d.Minutes())%60, int(d.Seconds())%60
	switch {
	case h > 0:
		return fmt.Sprintf("%dh %dm %ds", h, m, s)
	case m > 0:
		return fmt.Sprintf("%dm %ds", m, s)
	}
	return fmt.Sprintf("%ds", s)
}

// exitCode returns ansible-playbook's exit status, or "—".
func (r apiRun) exitCode() string {
	if r.ExitCode == nil {
		return "—"
	}
	return strconv.Itoa(*r.ExitCode)
}

// playbookLabel names the run's playbook, with its version: "Greet,
// version 3", "Create a VM, version 3 (platform playbook)", or the built-in's
// key: "Swarm cluster (built-in swarm-cluster)".
func (r apiRun) playbookLabel() string {
	switch {
	case r.Playbook.BuiltinKey != nil:
		return r.Playbook.Name + " (built-in " + *r.Playbook.BuiltinKey + ")"
	case r.Playbook.PlatformPlaybookID != nil && r.Playbook.Version != nil:
		return r.Playbook.Name + ", version " + strconv.FormatInt(*r.Playbook.Version, 10) + " (platform playbook)"
	case r.Playbook.Version != nil:
		return r.Playbook.Name + ", version " + strconv.FormatInt(*r.Playbook.Version, 10)
	}
	return r.Playbook.Name
}

// runsAPIPath returns the path, in the API, of the runs of the project
// with id, and runAPIPath that of its run with runID.
func runsAPIPath(projectID string) string {
	return "/projects/" + url.PathEscape(projectID) + "/playbook-runs"
}

func runAPIPath(projectID, runID string) string {
	return runsAPIPath(projectID) + "/" + url.PathEscape(runID)
}

// runsPath returns the path of the project's runs, below which are their
// pages, and runPath that of the page of its run with id.
func (p apiProject) runsPath() string { return projectPath(p.ID) + "/runs" }
func (p apiProject) runPath(id string) string {
	return p.runsPath() + "/" + url.PathEscape(id)
}

// runPlaybookPath returns the path of the form that starts a run of the
// project's playbook with id.
func (p apiProject) runPlaybookPath(id string) string { return p.playbookPath(id) + "/run" }

// runsOf returns the path of the project's runs filtered by the playbook
// with id.
func (p apiProject) runsOf(playbookID string) string {
	return p.runsPath() + "?" + url.Values{"playbook_id": {playbookID}}.Encode()
}

// runs returns a page of the runs of the project with projectID, newest
// first, filtered by f, from its cursor on.
func (c *apiClient) runs(projectID string, f runFilter) (apiPage[apiRun], error) {
	q := f.query()
	q.Set("limit", strconv.Itoa(runsPageSize))
	var page apiPage[apiRun]
	err := c.call(http.MethodGet, runsAPIPath(projectID)+"?"+q.Encode(), nil, &page)
	return page, err
}

// run returns the run of the project with projectID with runID, with its
// playbook's content. One that doesn't exist is a 404 run_not_found.
func (c *apiClient) run(projectID, runID string) (apiRunDetail, error) {
	var r apiRunDetail
	err := c.call(http.MethodGet, runAPIPath(projectID, runID), nil, &r)
	return r, err
}

// startRun starts a run in the project with projectID, with the
// idempotency key key, so that a post that's sent again starts no other
// run: the API answers it as it did the first.
func (c *apiClient) startRun(projectID, key string, in startRunRequest) (apiRun, error) {
	var r apiRun
	err := c.callWith(http.MethodPost, runsAPIPath(projectID), http.Header{"Idempotency-Key": {key}}, in, &r)
	return r, err
}

// cancelRun cancels the run of the project with projectID with runID.
func (c *apiClient) cancelRun(projectID, runID string) error {
	return c.call(http.MethodPost, runAPIPath(projectID, runID)+"/cancel", nil, nil)
}

// runOutput returns the stored output of the run of the project with
// projectID with runID, as plain text.
func (c *apiClient) runOutput(projectID, runID string) ([]byte, error) {
	return c.text(runAPIPath(projectID, runID) + "/output?format=text")
}

// newIdempotencyKey returns a random key for a form that starts a run:
// the form posts it, so that a post that's sent again starts no other
// run.
func newIdempotencyKey() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b) // never fails (crypto/rand)
	return hex.EncodeToString(b)
}

// runFilter is the list of runs' filters, from its query: the project's
// playbook, the platform playbook, the built-in, the job (UI-52) and the
// status, and the API's next_cursor of the page before, or "" for the first
// page.
type runFilter struct {
	playbookID, platformPlaybookID, builtinKey, jobID, status, cursor string
}

// runFilterOf returns the filter of r's query. A status that isn't one is
// left out.
func runFilterOf(r *http.Request) runFilter {
	q := r.URL.Query()
	f := runFilter{
		playbookID: q.Get("playbook_id"), platformPlaybookID: q.Get("platform_playbook_id"), builtinKey: q.Get("builtin_key"),
		jobID: q.Get("job_id"), status: q.Get("status"), cursor: q.Get("cursor"),
	}
	if !slices.Contains(runStatuses, f.status) {
		f.status = ""
	}
	return f
}

// query returns f as a query, with only what's set.
func (f runFilter) query() url.Values {
	q := url.Values{}
	for name, value := range map[string]string{
		"playbook_id": f.playbookID, "platform_playbook_id": f.platformPlaybookID, "builtin_key": f.builtinKey,
		"job_id": f.jobID, "status": f.status, "cursor": f.cursor,
	} {
		if value != "" {
			q.Set(name, value)
		}
	}
	return q
}

// filtered reports whether f has a filter set, whatever its cursor.
func (f runFilter) filtered() bool {
	return f.playbookID != "" || f.platformPlaybookID != "" || f.builtinKey != "" || f.jobID != "" || f.status != ""
}

// runListView is the list of a project's runs: a page of them, newest
// first, with the filters, and the links to the next page and back to the
// first.
type runListView struct {
	project apiProject
	filter  runFilter
	runs    []apiRun
	// next is the API's next_cursor, or "" on the last page.
	next string
	// playbooks are the project's playbooks, which the filter lists, if
	// the viewer may read them, platform the platform's, and builtins the
	// built-in playbooks.
	playbooks, platform []apiPlaybookSummary
	builtins            []apiBuiltin
	// jobs are the project's jobs, which the filter lists and the Job
	// column links, if the viewer may read them (UI-52), or nil.
	jobs []apiJob
}

// jobPath returns the page of the job of run, or "" when the viewer may
// not read jobs.
func (v runListView) jobPath(run apiRun) string {
	if run.Job == nil || v.jobs == nil {
		return ""
	}
	return v.project.jobPath(run.Job.ID)
}

// jobField is the filter's select of the project's jobs.
func (v runListView) jobField() selectField {
	f := selectField{id: "job_id", name: "job_id", label: "Job", value: v.filter.jobID, options: []selectOption{{value: "", label: "Any"}}}
	for _, j := range v.jobs {
		f.options = append(f.options, selectOption{value: j.ID, label: j.Name})
	}
	if v.filter.jobID != "" && !slices.ContainsFunc(v.jobs, func(j apiJob) bool { return j.ID == v.filter.jobID }) {
		f.options = append(f.options, selectOption{value: v.filter.jobID, label: "A deleted job"})
	}
	return f
}

// path returns the path of the list with f.
func (v runListView) path(f runFilter) string {
	if q := f.query(); len(q) > 0 {
		return v.project.runsPath() + "?" + q.Encode()
	}
	return v.project.runsPath()
}

// olderPath and newestPath return the paths of the next page, and of the
// first, with the same filters.
func (v runListView) olderPath() string {
	f := v.filter
	f.cursor = v.next
	return v.path(f)
}

func (v runListView) newestPath() string {
	f := v.filter
	f.cursor = ""
	return v.path(f)
}

// statusField, playbookField, platformField and builtinField are the
// filter's selects.
func (v runListView) statusField() selectField {
	f := selectField{id: "status", name: "status", label: "Status", value: v.filter.status,
		options: []selectOption{{value: "", label: "Any"}}}
	for _, s := range runStatuses {
		f.options = append(f.options, selectOption{value: s, label: strings.ToUpper(s[:1]) + s[1:]})
	}
	return f
}

func (v runListView) playbookField() selectField {
	return playbookSelect("playbook_id", "Playbook", v.filter.playbookID, v.playbooks)
}

func (v runListView) platformField() selectField {
	return playbookSelect("platform_playbook_id", "Platform playbook", v.filter.platformPlaybookID, v.platform)
}

// playbookSelect returns the select named name of one of playbooks, or any,
// with the one whose ID is value selected, which may be deleted.
func playbookSelect(name, label, value string, playbooks []apiPlaybookSummary) selectField {
	f := selectField{id: name, name: name, label: label, value: value, options: []selectOption{{value: "", label: "Any"}}}
	for _, p := range playbooks {
		f.options = append(f.options, selectOption{value: p.ID, label: p.Name})
	}
	if value != "" && !slices.ContainsFunc(playbooks, func(p apiPlaybookSummary) bool { return p.ID == value }) {
		f.options = append(f.options, selectOption{value: value, label: "A deleted playbook"})
	}
	return f
}

func (v runListView) builtinField() selectField {
	f := selectField{id: "builtin_key", name: "builtin_key", label: "Built-in playbook", value: v.filter.builtinKey,
		options: []selectOption{{value: "", label: "Any"}}}
	for _, b := range v.builtins {
		f.options = append(f.options, selectOption{value: b.Key, label: b.Name})
	}
	return f
}

// empty is what the list says when it has no runs.
func (v runListView) empty() string {
	if v.filter.filtered() {
		return "No runs match the filters."
	}
	return "The project has no playbook runs yet. Start one from a playbook's page."
}

// runList serves GET /projects/{id}/runs: a page of the project's runs,
// newest first, filtered by its query, which a GET form sets, so that a
// filtered view is a link, with the link to the next page.
func (s *server) runList(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if !v.perms.canInProject("playbook_runs.read") {
		s.notAllowed(w, r, v, runsNotAllowed)
		return
	}
	lv := runListView{project: proj, filter: runFilterOf(r)}
	page, err := v.api.runs(proj.ID, lv.filter)
	if err != nil {
		s.failPage(w, r, v, err)
		return
	}
	lv.runs = page.Items
	if page.NextCursor != nil {
		lv.next = *page.NextCursor
	}
	// The filter's choices: should they fail, the filter offers what it
	// has, and the list still shows.
	if v.perms.canInProject("playbooks.read") {
		if lv.playbooks, err = v.api.playbookSummaries(proj.ID); err != nil {
			s.log.Warn("can't list the playbooks for the runs' filter", "error", err.Error())
		}
	}
	if lv.platform, err = v.api.platformPlaybooks(); err != nil {
		s.log.Warn("can't list the platform playbooks for the runs' filter", "error", err.Error())
	}
	if lv.builtins, err = v.api.builtins(); err != nil {
		s.log.Warn("can't list the built-in playbooks for the runs' filter", "error", err.Error())
	}
	if v.perms.canInProject("jobs.read") {
		if lv.jobs, err = v.api.jobs(proj.ID, nil); err != nil {
			s.log.Warn("can't list the jobs for the runs' filter", "error", err.Error())
		}
		if lv.jobs == nil {
			lv.jobs = []apiJob{}
		}
	}
	s.render(w, r, http.StatusOK, runListPage(s.newPage(r, v, "Runs"), lv))
}

// runView is a run's page: the run, with what the viewer may do with it,
// the names of its servers, by ID, if the viewer may read them, and its
// output, if the run has finished, since the page then follows no stream.
type runView struct {
	project apiProject
	run     apiRunDetail
	// alerts are its run_failed alert, while it's pending or firing
	// (UI-44), for holders of alerts.read, or nil.
	alerts *targetAlertsView
	// servers are the project's servers' names, by ID, or nil.
	servers map[string]string
	// output is the run's stored output, once it has finished.
	output    string
	canCancel bool
	// canReadPlaybooks links the run's playbook to its page, and
	// canReadJobs its job to its page (UI-52).
	canReadPlaybooks, canReadJobs bool
}

// path, and the paths below it: the output as text, Cancel, the run's
// status, which a reset gets, and the streams of its status and its
// output.
func (v runView) path() string         { return v.project.runPath(v.run.ID) }
func (v runView) outputText() string   { return v.path() + "/output.txt" }
func (v runView) cancelPath() string   { return v.path() + "/cancel" }
func (v runView) statusPath() string   { return v.path() + "/status" }
func (v runView) eventsStream() string { return v.path() + "/events" }
func (v runView) outputStream() string { return v.path() + "/output" }

// serverNames returns the names of the run's servers, in its order, or
// their IDs, for those whom the page doesn't know.
func (v runView) serverNames() []string {
	names := make([]string, len(v.run.ServerIDs))
	for i, id := range v.run.ServerIDs {
		names[i] = id
		if name, ok := v.servers[id]; ok {
			names[i] = name
		}
	}
	return names
}

// playbookPath returns the path of the page of the run's playbook, the
// project's or the platform's, or "" when there's none, or the viewer may not
// read it.
func (v runView) playbookPath() string {
	if id := v.run.Playbook.PlatformPlaybookID; id != nil {
		return v.project.platformPlaybookPath(*id)
	}
	if v.run.Playbook.ID == nil || !v.canReadPlaybooks {
		return ""
	}
	return v.project.playbookPath(*v.run.Playbook.ID)
}

// contentField is the read-only field of the content that the run
// executes, which a code editor shows.
func (v runView) contentField() formField {
	return formField{
		id: runContentFieldID, name: "content", label: "Content as it ran", value: v.run.PlaybookContent,
		code: true, readonly: true, rows: 12,
		hint: "The playbook as it was when the run was created, which may differ from the playbook now.",
	}
}

// newRunView returns the page of run, of proj, for v: with the names of
// its servers, if v may read them.
func (s *server) newRunView(v *viewer, proj apiProject, run apiRunDetail) runView {
	rv := runView{
		project: proj, run: run, canCancel: v.perms.canInProject("playbook_runs.cancel"),
		canReadPlaybooks: v.perms.canInProject("playbooks.read"), canReadJobs: v.perms.canInProject("jobs.read"),
	}
	if v.perms.canInProject("servers.read") {
		list, err := v.api.servers(proj.ID)
		if err != nil {
			s.log.Warn("can't list the servers for a run's page", "error", err.Error())
		}
		rv.servers = map[string]string{}
		for _, srv := range list {
			rv.servers[srv.ID] = srv.Name
		}
	}
	return rv
}

// loadRun returns the run of proj whose ID the path has. Should the API
// fail, as for a run that doesn't exist, it answers with failPage, and ok
// is false.
func (s *server) loadRun(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) (apiRunDetail, bool) {
	run, err := v.api.run(proj.ID, r.PathValue("run_id"))
	if err != nil {
		s.failPage(w, r, v, err)
		return apiRunDetail{}, false
	}
	return run, true
}

// showRun serves GET /projects/{id}/runs/{run_id}: the run, with its
// status and its output, which follow it live while it's active, and
// the content that it executes.
func (s *server) showRun(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if !v.perms.canInProject("playbook_runs.read") {
		s.notAllowed(w, r, v, runsNotAllowed)
		return
	}
	run, ok := s.loadRun(w, r, v, proj)
	if !ok {
		return
	}
	rv := s.newRunView(v, proj, run)
	if !run.active() {
		out, err := v.api.runOutput(proj.ID, run.ID)
		if err != nil {
			s.failPage(w, r, v, err)
			return
		}
		rv.output = string(out)
	}
	rv.alerts = s.targetAlerts(r, v, proj, alertTarget{"playbook_run", run.ID})
	p := s.newPage(r, v, "Run of "+run.Playbook.Name)
	p.live = run.active()
	s.render(w, r, http.StatusOK, runPage(p, rv))
}

// runStatus serves GET /projects/{id}/runs/{run_id}/status, which the run's
// page gets after a reset of its status's stream: the status, fresh.
func (s *server) runStatus(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if !v.perms.canInProject("playbook_runs.read") {
		s.notAllowed(w, r, v, runsNotAllowed)
		return
	}
	run, ok := s.loadRun(w, r, v, proj)
	if !ok {
		return
	}
	s.render(w, r, http.StatusOK, runStatusRegion(s.newRunView(v, proj, run)))
}

// runOutputText serves GET /projects/{id}/runs/{run_id}/output.txt: the
// run's stored output, as a plain-text download.
func (s *server) runOutputText(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if !v.perms.canInProject("playbook_runs.read") {
		s.notAllowed(w, r, v, runsNotAllowed)
		return
	}
	id := r.PathValue("run_id")
	out, err := v.api.runOutput(proj.ID, id)
	if err != nil {
		s.failPage(w, r, v, err)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "text/plain; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("Content-Disposition", `attachment; filename="run-`+safeFileName(id)+`.txt"`)
	_, _ = w.Write(out)
}

// safeFileName returns name with only letters, digits and dashes, for a
// download's file name.
func safeFileName(name string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' {
			return r
		}
		return -1
	}, name)
}

// cancelRun serves POST /projects/{id}/runs/{run_id}/cancel: it cancels the
// run, and sends the browser back to its page, which says how it went: a
// run that has finished has nothing to cancel.
func (s *server) cancelRun(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if _, ok := readForm(w, r); !ok {
		return
	}
	if !v.perms.canInProject("playbook_runs.cancel") {
		s.notAllowed(w, r, v, cancelRunNotAllowed)
		return
	}
	id := r.PathValue("run_id")
	err := v.api.cancelRun(proj.ID, id)
	switch {
	case err == nil:
		s.setFlash(w, alert{kind: noticeSuccess, title: "Run cancelled.",
			message: "A queued run stops at once; a running one once its processes are gone, unless it finishes first."})
	case hasCode(err, "run_finished"):
		s.setFlash(w, alert{kind: noticeInfo, title: "The run has finished.", message: "There's nothing to cancel."})
	case isUnauthenticated(err):
		s.toSignIn(w, r, true)
		return
	case refused(err):
		s.failPage(w, r, v, err)
		return
	default:
		a, _ := s.failure(r, err)
		a.title = "Run not cancelled."
		s.setFlash(w, a)
	}
	http.Redirect(w, r, proj.runPath(id), http.StatusSeeOther) //nolint:gosec // G710: projectPath and runPath escape the IDs, so the path stays below /projects/ on this site.
}

// runEvents serves GET /projects/{id}/runs/{run_id}/events: the stream of
// the run's status, from the events of the project's runs, of which it
// sends only the run's, each as its status, until it finishes.
func (s *server) runEvents(w http.ResponseWriter, r *http.Request, v *viewer) {
	projectID, runID := r.PathValue("id"), r.PathValue("run_id")
	if v != nil && !v.perms.canInProject("playbook_runs.read") {
		s.endLive(w, r, notAllowed)
		return
	}
	proj := apiProject{ID: projectID}
	canCancel := v != nil && v.perms.canInProject("playbook_runs.cancel")
	q := url.Values{"project_id": {projectID}, "type": {"playbook_run."}}
	s.serveLive(w, r, v, liveFeed{
		path:  "/events?" + q.Encode(),
		fresh: true,
		render: func(e apiEvent) (string, templ.Component, bool) {
			var d struct {
				Resource apiRun `json:"resource"`
			}
			if json.Unmarshal(e.data, &d) != nil || d.Resource.ID != runID {
				return "", nil, false
			}
			rv := runView{project: proj, run: apiRunDetail{apiRun: d.Resource}, canCancel: canCancel}
			name := runEventName
			if !d.Resource.active() {
				name = runFinishedEvent
			}
			return name, runStatusBody(rv), true
		},
	})
}

// runOutputStream serves GET /projects/{id}/runs/{run_id}/output: the
// stream of the run's output, which replays what's stored, then follows,
// each chunk as text that templ escapes, until the run ends.
func (s *server) runOutputStream(w http.ResponseWriter, r *http.Request, v *viewer) {
	if v != nil && !v.perms.canInProject("playbook_runs.read") {
		s.endLive(w, r, notAllowed)
		return
	}
	s.serveLive(w, r, v, liveFeed{
		path:   runAPIPath(r.PathValue("id"), r.PathValue("run_id")) + "/output",
		render: renderOutput,
	})
}

// renderOutput renders the events of the API's stream of a run's or a
// deployment's output: each chunk, output, as text that templ escapes, and
// end, as done.
func renderOutput(e apiEvent) (string, templ.Component, bool) {
	switch e.name {
	case "output":
		var d struct {
			Text string `json:"text"`
		}
		if json.Unmarshal(e.data, &d) != nil || d.Text == "" {
			return "", nil, false
		}
		return outputEventName, outputChunk(d.Text), true
	case "end":
		return outputEndedEvent, templ.Raw("end"), true
	}
	return "", nil, false
}

// startRunForm is the form that starts a run of a playbook: the mode, the
// servers that it targets, its extra vars, which a built-in's parameters
// are instead, and its timeout, and the key that makes its post start one
// run, however often it's sent.
type startRunForm struct {
	action string
	key    string
	mode   selectField
	// platform is whether the playbook is a platform playbook, and onMaster
	// whether it runs on the master alone, so that the form has no servers.
	// clusterOnly is whether it's a built-in that forms the cluster, whose
	// form lists the cluster's servers alone (RES-09).
	platform, onMaster, clusterOnly bool
	// servers are the project's servers, each a checkbox, or nil when the
	// viewer may not read them: the run then targets every server.
	servers   []serverChoice
	serverErr string
	// extraVars is a saved playbook's, or nil for a built-in's, whose
	// params are its extra vars.
	extraVars *formField
	params    []paramField
	timeout   formField
	notice    *alert
	// missing are the variables that the playbook references and the
	// project and the platform lack, which a 422 variables_missing names, each
	// with the
	// path of Create variable, if the viewer may create one.
	missing []missingVar
	// active is the path of the run that's in progress, which a 409
	// run_in_progress names, or "".
	active string
	// pending are the servers that keep the run from starting: those whose
	// new host keys wait to be accepted, which a 409 host_key_pending names,
	// or the one called localhost, which a 409 server_named_localhost does.
	pending []pendingServer
}

// serverChoice is a server that a run may target.
type serverChoice struct {
	check checkField
	name  string
}

// missingVar is a variable that a run needs, and that neither the project
// nor the platform has.
type missingVar struct {
	name, create string
}

// pendingServer is a server that keeps a run from starting.
type pendingServer struct {
	name, path string
}

// extraVarsHint is the hint of a run's extra vars, which are plain text
// (RUN-12).
const extraVarsHint = `Optional. A JSON object, such as {"app_version": "1.2"}, up to 256 KiB. Only its keys are stored. ` +
	"Its values are plain text, never templates: no {{, {% or {#, nor a key of Ansible's own, ansible_*. A secret " +
	"belongs in a variable, which the playbook references."

// newStartRunForm returns the form that posts to action, which starts a
// run, with the project's servers srvs, or nil if the viewer may not read
// them, and the parameters of a built-in, or nil for a saved playbook,
// whose form has extra vars instead, with secrets, the secret variables
// that the viewer may choose from, or nil: with what form has, if posted.
func newStartRunForm(action string, srvs []apiServer, params []apiBuiltinParameter, secrets []string, form url.Values, posted bool) startRunForm {
	f := startRunForm{
		action: action,
		key:    form.Get("idempotency_key"),
		mode: selectField{
			id: "mode", name: "mode", label: "Mode", value: form.Get("mode"),
			options: []selectOption{
				{value: modeCheck, label: "Dry run: check, and show what would change"},
				{value: modeRun, label: "Apply: make the changes"},
			},
			hint: "A dry run runs ansible-playbook with --check --diff. It still runs code on the servers, " +
				"and the tasks that set check_mode: false.",
		},
		timeout: formField{
			id: "timeout", name: "timeout", label: "Timeout (minutes)", kind: "text", value: form.Get("timeout"),
			inputMode: "numeric", autocomplete: "off",
			hint: "Optional. How long ansible-playbook may execute, 1 minute at least; empty for the master's longest.",
		},
	}
	if params == nil {
		f.extraVars = &formField{
			id: "extra_vars", name: "extra_vars", label: "Extra vars", value: form.Get("extra_vars"), code: true,
			autocomplete: "off",
			hint:         extraVarsHint,
		}
	} else {
		f.params = newParamFields(params, form, posted, secrets)
	}
	if f.key == "" {
		f.key = newIdempotencyKey()
	}
	if f.mode.value != modeRun {
		f.mode.value = modeCheck
	}
	if srvs != nil {
		f.servers = []serverChoice{}
		checked := form["server_id"]
		for _, srv := range srvs {
			f.servers = append(f.servers, serverChoice{name: srv.Name, check: checkField{
				id: "server-" + srv.ID, name: "server_id", value: srv.ID, checked: slices.Contains(checked, srv.ID),
				hint: srv.SSHUser + "@" + srv.Address + ":" + strconv.Itoa(srv.Port),
			}})
		}
	}
	return f
}

// runOnMaster makes f the form of a run of a playbook that runs on the master
// alone: it asks for no servers.
func (f *startRunForm) runOnMaster() {
	f.onMaster, f.servers = true, nil
	f.mode.hint = "A dry run runs ansible-playbook with --check --diff. It still runs code on the master, " +
		"and the tasks that set check_mode: false."
}

// startRunView is the form that starts a run of a playbook, on its page:
// the playbook's name; what the run executes; where Cancel leads; and, for
// a built-in, the permissions that a run needs, its extra ones included.
type startRunView struct {
	project  apiProject
	name     string
	executes string
	back     string
	needs    []string
	// variables are those that a platform playbook references, in the
	// project.
	variables []referencedVariable
	form      startRunForm
	// title and page are the page's title and template, which postRun
	// renders again when the post fails: "Run <name>" and startRunPage,
	// unless they're set, as for Install workers.
	title string
	page  func(page, startRunView) templ.Component
}

// render returns the page of the form, as p.
func (v startRunView) render(p page) templ.Component {
	if v.page != nil {
		return v.page(p, v)
	}
	return startRunPage(p, v)
}

// where says where the run executes what executes names.
func (v startRunView) where() string {
	if v.form.onMaster {
		return "on the master, as a uid of its own, and on none of the project's servers."
	}
	if v.form.platform {
		return "with the project's servers, as a uid of its own on the master, against their pinned host keys only."
	}
	return "on the project's servers, as a uid of its own on the master, against their pinned host keys only."
}

// pageTitle returns the title of the form's page.
func (v startRunView) pageTitle() string {
	if v.title != "" {
		return v.title
	}
	return "Run " + v.name
}

// request returns the API's body of the form's post, which in starts, or
// false, with the fields' errors set, when what was posted can't be sent:
// extra vars that aren't a JSON object, a parameter that isn't of its
// type, or a required one that's empty, or a timeout that isn't a number
// of minutes.
func (f *startRunForm) request(in startRunRequest, form url.Values) (startRunRequest, bool) {
	in.Mode = f.mode.value
	if !f.onMaster {
		in.ServerIDs = form["server_id"]
	}
	ok := true
	if f.extraVars != nil {
		if text := strings.TrimSpace(form.Get("extra_vars")); text != "" {
			var obj map[string]any
			if json.Unmarshal([]byte(text), &obj) != nil || obj == nil {
				f.extraVars.err = `Extra vars must be a JSON object, such as {"app_version": "1.2"}.`
				ok = false
			} else {
				in.ExtraVars = json.RawMessage(text)
			}
		}
	} else {
		args, good := argsJSON(f.params)
		ok = ok && good
		in.ExtraVars = args
	}
	if text := strings.TrimSpace(form.Get("timeout")); text != "" {
		minutes, err := strconv.Atoi(text)
		if err != nil || minutes < 1 || minutes > 7*24*60 {
			f.timeout.err = "Timeout must be a whole number of minutes, 1 at least."
			ok = false
		} else {
			in.TimeoutSeconds = minutes * 60
		}
	}
	return in, ok
}

// fieldErrors counts the fields of f that have an error.
func (f *startRunForm) fieldErrors() int {
	n := 0
	errs := []string{f.timeout.err, f.mode.err, f.serverErr}
	if f.extraVars != nil {
		errs = append(errs, f.extraVars.err)
	}
	for _, e := range errs {
		if e != "" {
			n++
		}
	}
	for _, pf := range f.params {
		n += pf.errorCount()
	}
	return n
}

// paramErrors puts the API's errors of the extra vars of a built-in's run,
// at body.extra_vars and below, under their parameters' fields, and reports
// whether each has one: one of a parameter that's a checkbox, or that the
// form hasn't, can't go under a field.
func (f *startRunForm) paramErrors(fields []fieldProblem) bool {
	if len(fields) == 0 || f.extraVars != nil {
		return false
	}
	for _, p := range fields {
		if !placeError(f.params, p.Location, p.Message) {
			return false
		}
	}
	return true
}

// startFailed sets what f says when the API refused its post with err, for
// v in proj, and returns the status to answer with.
func (s *server) startFailed(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject, err error, f *startRunForm) int {
	e, _ := asAPIError(err)
	title := "Run not started."
	switch {
	case hasCode(err, "variables_missing"):
		for _, p := range e.fields {
			mv := missingVar{name: p.Message}
			if v.perms.canInProject("variables.create") {
				mv.create = proj.newVariableNamed(p.Message)
			}
			f.missing = append(f.missing, mv)
		}
		f.notice = &alert{kind: noticeError, title: title,
			message: "The playbook or the extra vars reference variables that neither the project nor the platform has: " +
				"create them, then start the run again."}
		return e.status
	case hasCode(err, "run_in_progress"):
		for _, p := range e.fields {
			if p.Location == "run_id" {
				f.active = proj.runPath(p.Message)
			}
		}
		f.notice = &alert{kind: noticeWarning, title: title,
			message: "This playbook has a run queued or running in the project: wait for it to finish, or cancel it."}
		return e.status
	case hasCode(err, "host_key_pending"):
		for i := 0; i+1 < len(e.fields); i += 2 {
			f.pending = append(f.pending, pendingServer{name: e.fields[i+1].Message, path: proj.serverPath(e.fields[i].Message)})
		}
		f.notice = &alert{kind: noticeError, title: title,
			message: "Servers that the run targets have new host keys, which wait to be accepted: accept them on their pages, or leave the servers out."}
		return e.status
	case hasCode(err, "server_named_localhost"):
		for i := 0; i+1 < len(e.fields); i += 2 {
			f.pending = append(f.pending, pendingServer{name: e.fields[i+1].Message, path: proj.serverPath(e.fields[i].Message)})
		}
		f.notice = &alert{kind: noticeError, title: title,
			message: "The project has a server called localhost, which Ansible would take for the master: rename it before running a platform playbook."}
		return e.status
	case hasCode(err, "no_servers"):
		f.notice = &alert{kind: noticeError, title: title, message: "The project has no servers: add one before running a playbook."}
		return e.status
	case hasCode(err, "unknown_servers"):
		f.serverErr = "A server that the form listed is no longer the project's: choose the servers again."
		f.notice = &alert{kind: noticeError, title: title, message: fixBelow(1)}
		return e.status
	case hasCode(err, "playbook_invalid"):
		f.notice = &alert{kind: noticeError, title: title,
			message: "The playbook doesn't pass the master's validation: validate it on its page, and fix its errors."}
		if f.platform {
			f.notice.message = "The playbook doesn't pass the master's validation: one of the platform's admins must fix its errors."
		}
		return e.status
	case hasCode(err, "database_server"):
		f.notice = &alert{kind: noticeError, title: title, message: sentence(e.detail)}
		if len(e.fields) > 0 && strings.HasPrefix(e.fields[0].Location, "body.server_ids") && f.servers != nil {
			f.serverErr = "A server that the form listed is a database server now, in no cluster: choose the servers again."
		}
		return e.status
	case hasCode(err, "builtin_cluster_type_mismatch"), hasCode(err, "builtin_cluster_source_mismatch"):
		f.notice = &alert{kind: noticeError, title: title, message: sentence(e.detail)}
		return e.status
	case (hasCode(err, "unknown_parameter") || hasCode(err, "secret_reference_invalid")) && f.paramErrors(e.fields):
		f.notice = &alert{kind: noticeError, title: title, message: fixBelow(f.fieldErrors())}
		return e.status
	case hasCode(err, "unknown_parameter"), hasCode(err, "secret_reference_invalid"), hasCode(err, "one_server_required"),
		hasCode(err, "database_server_required"), hasCode(err, "server_has_docker"):
		f.notice = &alert{kind: noticeError, title: title, message: sentence(e.detail), requestID: e.requestID}
		return e.status
	case (hasCode(err, "extra_var_reserved") || hasCode(err, "unsupported_variable_reference") ||
		hasCode(err, "extra_vars_templated")) && f.extraVars != nil:
		if len(e.fields) > 0 {
			key := strings.TrimPrefix(strings.TrimPrefix(e.fields[0].Location, "body.extra_vars"), ".")
			f.extraVars.err = sentence("Extra vars: " + key + " " + e.fields[0].Message)
		}
		f.notice = &alert{kind: noticeError, title: title, message: fixBelow(1)}
		return e.status
	case hasCode(err, "validation_failed") && f.paramErrors(e.fields):
		f.notice = &alert{kind: noticeError, title: title, message: fixBelow(f.fieldErrors())}
		return e.status
	}
	if errs, others, ok := validationErrors(err); ok && len(others) == 0 && len(errs) > 0 {
		n := 0
		for name, msg := range errs {
			switch {
			case name == "timeout_seconds":
				f.timeout.err = sentence("Timeout " + msg)
				n++
			case name == "mode":
				f.mode.err = sentence("Mode " + msg)
				n++
			case name == "extra_vars" && f.extraVars != nil:
				f.extraVars.err = sentence("Extra vars " + msg)
				n++
			}
		}
		if n == len(errs) {
			f.notice = &alert{kind: noticeError, title: title, message: fixBelow(n)}
			return http.StatusUnprocessableEntity
		}
	}
	var status int
	f.notice, status = s.formFailed(w, r, err, title)
	return status
}

// projectServers returns the project's servers, for a run's form, if v may
// read them, or nil.
func (s *server) projectServers(v *viewer, proj apiProject) ([]apiServer, error) {
	if !v.perms.canInProject("servers.read") {
		return nil, nil
	}
	srvs, err := v.api.servers(proj.ID)
	if srvs == nil && err == nil {
		srvs = []apiServer{}
	}
	return srvs, err
}

// loadStartRun returns the form that starts a run of the playbook whose ID
// the path has, filled with form, if posted. Should the API fail, it
// answers with failPage, and ok is false.
func (s *server) loadStartRun(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject, form url.Values, posted bool) (startRunView, startRunRequest, bool) {
	p, err := v.api.playbook(proj.ID, r.PathValue("playbook_id"))
	if err != nil {
		s.failPage(w, r, v, err)
		return startRunView{}, startRunRequest{}, false
	}
	srvs, err := s.projectServers(v, proj)
	if err != nil {
		s.failPage(w, r, v, err)
		return startRunView{}, startRunRequest{}, false
	}
	sv := startRunView{
		project: proj, name: p.Name, back: proj.playbookPath(p.ID),
		executes: "The run executes version " + strconv.FormatInt(p.Version, 10) + " of the playbook",
		form:     newStartRunForm(proj.runPlaybookPath(p.ID), srvs, nil, nil, form, posted),
	}
	return sv, startRunRequest{PlaybookID: p.ID}, true
}

// newRun serves GET /projects/{id}/playbooks/{playbook_id}/run: the form
// that starts a run of the playbook.
func (s *server) newRun(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if !v.perms.canInProject("playbook_runs.execute") {
		s.notAllowed(w, r, v, startRunNotAllowed)
		return
	}
	sv, _, ok := s.loadStartRun(w, r, v, proj, url.Values{}, false)
	if !ok {
		return
	}
	s.render(w, r, http.StatusOK, startRunPage(s.newPage(r, v, "Run "+sv.name), sv))
}

// startRun serves POST /projects/{id}/playbooks/{playbook_id}/run: it
// starts the run, as postRun does.
func (s *server) startRun(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	form, ok := readForm(w, r)
	if !ok {
		return
	}
	if !v.perms.canInProject("playbook_runs.execute") {
		s.notAllowed(w, r, v, startRunNotAllowed)
		return
	}
	sv, in, ok := s.loadStartRun(w, r, v, proj, form, true)
	if !ok {
		return
	}
	s.postRun(w, r, v, sv, in, form)
}

// postRun starts the run that sv's form posted, form, as in, once, with
// the form's idempotency key, and sends the browser to its page. Should the
// post fail, the form answers again, with what was posted, and what the
// API refused.
func (s *server) postRun(w http.ResponseWriter, r *http.Request, v *viewer, sv startRunView, in startRunRequest, form url.Values) {
	f := &sv.form
	status := http.StatusUnprocessableEntity
	in, valid := f.request(in, form)
	if valid {
		run, err := v.api.startRun(sv.project.ID, f.key, in)
		switch {
		case err == nil:
			s.setFlash(w, alert{kind: noticeSuccess, title: "Run started.", message: modeLabel(run.Mode) + " of " + run.Playbook.Name + "."})
			http.Redirect(w, r, sv.project.runPath(run.ID), http.StatusSeeOther) //nolint:gosec // G710: projectPath and runPath escape the IDs, so the path stays below /projects/ on this site.
			return
		case isUnauthenticated(err):
			s.toSignIn(w, r, true)
			return
		case refused(err) && !hasCode(err, "playbook_not_found") && !hasCode(err, "builtin_playbook_not_found"):
			s.failPage(w, r, v, err)
			return
		}
		status = s.startFailed(w, r, v, sv.project, err, f)
	} else {
		f.notice = &alert{kind: noticeError, title: "Run not started.", message: fixBelow(f.fieldErrors())}
	}
	s.render(w, r, status, sv.render(s.newPage(r, v, sv.pageTitle())))
}

// playbookAction serves GET /projects/{id}/playbooks/{playbook_id}/{action}:
// the form that deletes the playbook, and the form that starts a run of it.
// Their routes are one, since each would otherwise overlap the built-ins'
// pages, GET .../playbooks/builtin/{key}, which Go's router refuses: a
// playbook's ID is a UUID, so none is builtin. Any other action is the 404
// page.
func (s *server) playbookAction(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	switch r.PathValue("action") {
	case "delete":
		s.deletePlaybookForm(w, r, v, proj)
	case "run":
		s.newRun(w, r, v, proj)
	default:
		s.notFound(w, r, v)
	}
}

// streamInProject returns the handler of a live stream of a project's
// page, as streamViewer does, with the viewer's permissions in the project
// whose ID the path has. A project that the viewer doesn't see ends the
// stream for good, and the page that loads again says why.
func (s *server) streamInProject(h viewerHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		v, err := s.loadViewer(r, r.PathValue("id"))
		switch {
		case isUnauthenticated(err):
			v = nil
		case refused(err), v != nil && v.mustEnroll:
			s.endLive(w, r, notAllowed)
			return
		case err != nil:
			_, status := s.failure(r, err)
			passRetryAfter(w, err)
			http.Error(w, http.StatusText(status), status)
			return
		}
		h(w, r, v)
	}
}

// timeSeconds returns n seconds as a duration.
func timeSeconds(n int64) time.Duration { return time.Duration(n) * time.Second }
