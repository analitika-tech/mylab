package web

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

// A project's jobs (UI-52, RUN-10): its playbooks on a schedule, each a
// saved run whose runs start as its owner, at the times of its cron
// expression, in its time zone.

// The messages of the 403 pages of the jobs' pages, which say what each
// takes.
const (
	jobsNotAllowed      = "Seeing the project's jobs requires the permission jobs.read."
	manageJobNotAllowed = "Creating, changing or resuming a job requires the permissions jobs.manage and playbook_runs.execute: its runs start as you from then on."
	pauseJobNotAllowed  = "Pausing a job requires the permission jobs.manage."
	deleteJobNotAllowed = "Deleting a job requires the permission jobs.manage."
	runJobNotAllowed    = "Running a job now requires the permission playbook_runs.execute."
)

// The outcomes of a job's fire: it started a run, it waits for the run of
// its playbook that's in flight, or the master refused it.
const (
	fireStarted = "started"
	fireWaiting = "waiting"
	fireRefused = "refused"
)

// Why a job is paused: a user paused it, its owner may no longer run it,
// or the access token that it was set up with ended.
const (
	pausedByUser         = "user"
	pausedPermissionLost = "permission_lost"
	pausedTokenEnded     = "token_ended"
)

// The kinds of a job's playbook: the project's, a platform playbook, or a
// built-in one.
const (
	jobKindProject  = "project"
	jobKindPlatform = "platform"
	jobKindBuiltin  = "builtin"
)

// jobRunsShown is how many of a job's runs its page shows, newest first,
// before its link to the Runs list of them all.
const jobRunsShown = 10

// The ids of the parts of a job's form: the region of the schedule's next
// times, which follows the schedule and the time zone as they're typed,
// the part that the presets fill in, and the time zones' list.
const (
	schedulePreviewID = "schedule-preview"
	jobScheduleID     = "job-schedule"
	timeZonesListID   = "time-zones"
)

// apiJobPlaybook is a job's playbook, as the API shows it: its kind, its
// ID or key, its name now, and the version and the content's hash that the
// job's owner approved.
type apiJobPlaybook struct {
	Kind               string  `json:"kind"`
	ID                 *string `json:"id"`
	PlatformPlaybookID *string `json:"platform_playbook_id"`
	BuiltinKey         *string `json:"builtin_key"`
	Name               string  `json:"name"`
	// Version is nil for a built-in, which has none.
	Version     *int64 `json:"version"`
	ContentHash string `json:"content_hash"`
}

// apiJobOwner is whom a job's runs start as.
type apiJobOwner struct {
	ID    string `json:"id"`
	Email string `json:"email"`
}

// apiJobFire is how a job last fired: when, its outcome, the run that it
// started or waits for, and why it started none, if it was refused.
type apiJobFire struct {
	At      time.Time    `json:"at"`
	Outcome string       `json:"outcome"`
	RunID   *string      `json:"run_id"`
	Error   *apiRunError `json:"error"`
}

// apiJob is a job, as the API lists it: its extra vars' keys, never their
// values.
type apiJob struct {
	ID          string         `json:"id"`
	Name        string         `json:"name"`
	Description string         `json:"description"`
	Playbook    apiJobPlaybook `json:"playbook"`
	// ServerIDs are the servers that each run targets, or none for every
	// server of the project at each run.
	ServerIDs    []string `json:"server_ids"`
	Mode         string   `json:"mode"`
	ExtraVarKeys []string `json:"extra_var_keys"`
	// TimeoutSeconds is each run's timeout, or nil for the master's
	// longest.
	TimeoutSeconds *int64 `json:"timeout_seconds"`
	Schedule       string `json:"schedule"`
	TimeZone       string `json:"time_zone"`
	Paused         bool   `json:"paused"`
	// PausedAt, PausedBy and PausedReason are nil while it runs;
	// PausedBy is nil too when the master paused it.
	PausedAt     *time.Time `json:"paused_at"`
	PausedBy     *string    `json:"paused_by"`
	PausedReason *string    `json:"paused_reason"`
	// NextRunAt is when it fires next, or nil while it's paused.
	NextRunAt *time.Time `json:"next_run_at"`
	// LastFire is nil before its first fire.
	LastFire  *apiJobFire `json:"last_fire"`
	Owner     apiJobOwner `json:"owner"`
	CreatedAt time.Time   `json:"created_at"`
	UpdatedAt time.Time   `json:"updated_at"`
}

// apiJobDetail is a job, as the API returns it alone: with its extra vars'
// values, for holders of jobs.manage alone, and its schedule's next times.
type apiJobDetail struct {
	apiJob
	// ExtraVars is the extra vars' JSON object, or nil for a reader
	// without jobs.manage, whom the API doesn't give it.
	ExtraVars json.RawMessage `json:"extra_vars"`
	NextRuns  []time.Time     `json:"next_runs"`
}

// apiSchedulePreview is a schedule's next times, in UTC.
type apiSchedulePreview struct {
	Schedule string      `json:"schedule"`
	TimeZone string      `json:"time_zone"`
	Times    []time.Time `json:"times"`
}

// jobRequest is the body of POST /projects/{id}/jobs.
type jobRequest struct {
	Name               string          `json:"name"`
	Description        string          `json:"description,omitempty"`
	PlaybookID         string          `json:"playbook_id,omitempty"`
	PlatformPlaybookID string          `json:"platform_playbook_id,omitempty"`
	BuiltinKey         string          `json:"builtin_key,omitempty"`
	ServerIDs          []string        `json:"server_ids,omitempty"`
	Mode               string          `json:"mode"`
	ExtraVars          json.RawMessage `json:"extra_vars,omitempty"`
	TimeoutSeconds     int             `json:"timeout_seconds,omitempty"`
	Schedule           string          `json:"schedule"`
	TimeZone           string          `json:"time_zone"`
}

// jobPatch is the body of PATCH /projects/{id}/jobs/{job_id}: each field
// that isn't nil replaces the job's.
type jobPatch struct {
	Name               *string         `json:"name,omitempty"`
	Description        *string         `json:"description,omitempty"`
	PlaybookID         *string         `json:"playbook_id,omitempty"`
	PlatformPlaybookID *string         `json:"platform_playbook_id,omitempty"`
	BuiltinKey         *string         `json:"builtin_key,omitempty"`
	ServerIDs          *[]string       `json:"server_ids,omitempty"`
	Mode               *string         `json:"mode,omitempty"`
	ExtraVars          json.RawMessage `json:"extra_vars,omitempty"`
	TimeoutSeconds     *int            `json:"timeout_seconds,omitempty"`
	Schedule           *string         `json:"schedule,omitempty"`
	TimeZone           *string         `json:"time_zone,omitempty"`
	// ApproveContentHash approves the content of the job's playbook as it
	// is now, by its hash, which the form showed (#231).
	ApproveContentHash string `json:"approve_content_hash,omitempty"`
}

// playbookRef names a playbook of any kind, as the jobs' forms and filters
// post it: project:<id>, platform:<id> or builtin:<key>.
type playbookRef struct{ kind, id string }

// parsePlaybookRef returns the playbook that s names, or the zero ref for
// one that isn't one.
func parsePlaybookRef(s string) playbookRef {
	kind, id, ok := strings.Cut(s, ":")
	if !ok || id == "" || kind != jobKindProject && kind != jobKindPlatform && kind != jobKindBuiltin {
		return playbookRef{}
	}
	return playbookRef{kind: kind, id: id}
}

// String returns the ref as the forms post it, or "" for none.
func (p playbookRef) String() string {
	if p.kind == "" {
		return ""
	}
	return p.kind + ":" + p.id
}

// apiParam returns the name of the API's field, or its query's, that
// names a playbook of p's kind, such as playbook_id.
func (p playbookRef) apiParam() string {
	switch p.kind {
	case jobKindPlatform:
		return "platform_playbook_id"
	case jobKindBuiltin:
		return "builtin_key"
	}
	return "playbook_id"
}

// refOf returns the ref of a job's playbook.
func refOf(pb apiJobPlaybook) playbookRef {
	switch {
	case pb.BuiltinKey != nil:
		return playbookRef{kind: jobKindBuiltin, id: *pb.BuiltinKey}
	case pb.PlatformPlaybookID != nil:
		return playbookRef{kind: jobKindPlatform, id: *pb.PlatformPlaybookID}
	case pb.ID != nil:
		return playbookRef{kind: jobKindProject, id: *pb.ID}
	}
	return playbookRef{}
}

// jobsAPIPath returns the path, in the API, of the jobs of the project with
// projectID, and jobAPIPath that of its job with id.
func jobsAPIPath(projectID string) string {
	return "/projects/" + url.PathEscape(projectID) + "/jobs"
}

func jobAPIPath(projectID, id string) string {
	return jobsAPIPath(projectID) + "/" + url.PathEscape(id)
}

// jobs returns the project's jobs, in the order of their names, filtered
// by q, the API's query.
func (c *apiClient) jobs(projectID string, q url.Values) ([]apiJob, error) {
	path := jobsAPIPath(projectID)
	if len(q) > 0 {
		path += "?" + q.Encode()
	}
	return listAll[apiJob](c, path)
}

// job returns the project's job with id. One that doesn't exist is a 404
// job_not_found.
func (c *apiClient) job(projectID, id string) (apiJobDetail, error) {
	var j apiJobDetail
	err := c.call(http.MethodGet, jobAPIPath(projectID, id), nil, &j)
	return j, err
}

// createJob creates a job in the project, and updateJob changes one.
func (c *apiClient) createJob(projectID string, in jobRequest) (apiJobDetail, error) {
	var j apiJobDetail
	err := c.call(http.MethodPost, jobsAPIPath(projectID), in, &j)
	return j, err
}

func (c *apiClient) updateJob(projectID, id string, in jobPatch) (apiJobDetail, error) {
	var j apiJobDetail
	err := c.call(http.MethodPatch, jobAPIPath(projectID, id), in, &j)
	return j, err
}

// deleteJob deletes the project's job with id.
func (c *apiClient) deleteJob(projectID, id string) error {
	return c.call(http.MethodDelete, jobAPIPath(projectID, id), nil, nil)
}

// jobAction posts action, pause or resume, to the project's job with id.
func (c *apiClient) jobAction(projectID, id, action string) (apiJobDetail, error) {
	var j apiJobDetail
	err := c.call(http.MethodPost, jobAPIPath(projectID, id)+"/"+action, nil, &j)
	return j, err
}

// resumeJob resumes the project's job with id, approving the content of
// its playbook with hash, unless it's "" (#231).
func (c *apiClient) resumeJob(projectID, id, hash string) (apiJobDetail, error) {
	if hash == "" {
		return c.jobAction(projectID, id, "resume")
	}
	var j apiJobDetail
	err := c.call(http.MethodPost, jobAPIPath(projectID, id)+"/resume", map[string]string{"approve_content_hash": hash}, &j)
	return j, err
}

// runJob starts a run of the project's job with id now, with the
// idempotency key key, so that a post that's sent again starts no other
// run.
func (c *apiClient) runJob(projectID, id, key string) (apiRun, error) {
	var r apiRun
	err := c.callWith(http.MethodPost, jobAPIPath(projectID, id)+"/run", http.Header{"Idempotency-Key": {key}}, nil, &r)
	return r, err
}

// schedulePreview returns the next times of schedule, in zone.
func (c *apiClient) schedulePreview(projectID, schedule, zone string) (apiSchedulePreview, error) {
	q := url.Values{"schedule": {schedule}}
	if zone != "" {
		q.Set("time_zone", zone)
	}
	var p apiSchedulePreview
	err := c.call(http.MethodGet, jobsAPIPath(projectID)+"/schedule-preview?"+q.Encode(), nil, &p)
	return p, err
}

// jobsPath returns the path of the project's jobs, below which are their
// pages; jobPath that of its job with id; newJobPath that of New job's
// drawer, over the list with f; and schedulePreviewPath that of the region
// of a schedule's next times.
func (p apiProject) jobsPath() string { return projectPath(p.ID) + "/jobs" }
func (p apiProject) jobPath(id string) string {
	return p.jobsPath() + "/" + url.PathEscape(id)
}
func (p apiProject) newJobPath(f jobFilter) string {
	return withQuery(p.jobsPath()+"/new", f.query())
}
func (p apiProject) schedulePreviewPath() string { return p.jobsPath() + "/schedule-preview" }

// jobsOf returns the path of the list of the project's jobs of the
// playbook ref, and scheduleOf that of New job with ref filled in.
func (p apiProject) jobsOf(ref playbookRef) string {
	return withQuery(p.jobsPath(), jobFilter{playbook: ref}.query())
}
func (p apiProject) scheduleOf(ref playbookRef) string { return p.newJobPath(jobFilter{playbook: ref}) }

// runsOfJob returns the path of the Runs list of the project's job with
// id.
func (p apiProject) runsOfJob(id string) string {
	return p.runsPath() + "?" + url.Values{"job_id": {id}}.Encode()
}

// withQuery returns path with q, unless it's empty.
func withQuery(path string, q url.Values) string {
	if len(q) == 0 {
		return path
	}
	return path + "?" + q.Encode()
}

// jobFilter is the list of jobs' filters, from its query: the playbook,
// and paused, "true" or "false", or "" for any.
type jobFilter struct {
	playbook playbookRef
	paused   string
}

// jobFilterOf returns the filter of r's query: a playbook or a paused
// that isn't one is left out.
func jobFilterOf(r *http.Request) jobFilter {
	q := r.URL.Query()
	f := jobFilter{playbook: parsePlaybookRef(q.Get("playbook")), paused: q.Get("paused")}
	if f.paused != "true" && f.paused != "false" {
		f.paused = ""
	}
	return f
}

// query returns f as the UI's query, with only what's set, and apiQuery as
// the API's.
func (f jobFilter) query() url.Values {
	q := url.Values{}
	if f.playbook.kind != "" {
		q.Set("playbook", f.playbook.String())
	}
	if f.paused != "" {
		q.Set("paused", f.paused)
	}
	return q
}

func (f jobFilter) apiQuery() url.Values {
	q := url.Values{}
	if f.playbook.kind != "" {
		q.Set(f.playbook.apiParam(), f.playbook.id)
	}
	if f.paused != "" {
		q.Set("paused", f.paused)
	}
	return q
}

// filtered reports whether f has a filter set.
func (f jobFilter) filtered() bool { return f.playbook.kind != "" || f.paused != "" }

// jobPeople names the users that the jobs' pages name: the viewer, You,
// and the project's members, by their display names, should the viewer
// may read them.
type jobPeople struct {
	viewer  string
	members []apiMember
}

// name returns the name of the user with id, whose email the page may
// know, or "": You, a member's display name, or their email, or else a
// user and their ID's start.
func (n jobPeople) name(id, email string) string {
	if id == n.viewer {
		return "You"
	}
	if i := slices.IndexFunc(n.members, func(m apiMember) bool { return m.UserID == id }); i >= 0 {
		return cmp.Or(n.members[i].DisplayName, n.members[i].Email)
	}
	if email != "" {
		return email
	}
	return "User " + shortID(id)
}

// inSentence returns name's name for the middle of a sentence: you, for
// the viewer.
func (n jobPeople) inSentence(id, email string) string {
	if id == n.viewer {
		return "you"
	}
	return n.name(id, email)
}

// owner returns the name of the job's owner.
func (n jobPeople) owner(j apiJob) string { return n.name(j.Owner.ID, j.Owner.Email) }

// pausedBy returns the name of the user who paused the job, for a
// sentence.
func (n jobPeople) pausedBy(j apiJob) string {
	if j.PausedBy == nil {
		return "the master"
	}
	email := ""
	if *j.PausedBy == j.Owner.ID {
		email = j.Owner.Email
	}
	return n.inSentence(*j.PausedBy, email)
}

// loadPeople returns the names that v's pages of proj know: the
// members', should v may read them. Should they fail, the page names whom
// it can.
func (s *server) loadPeople(v *viewer, proj apiProject) jobPeople {
	n := jobPeople{viewer: v.user.ID}
	if v.perms.canInProject("members.read") {
		var err error
		if n.members, err = v.api.members(proj.ID); err != nil {
			s.log.Warn("can't list the members for a job's page", "error", err.Error())
		}
	}
	return n
}

// reason returns the reason of the job's pause, or "".
func (j apiJob) reason() string {
	if j.PausedReason == nil {
		return ""
	}
	return *j.PausedReason
}

// kindTag returns the tag of the kind of the job's playbook: Platform,
// Built-in, or "" for the project's.
func (j apiJob) kindTag() string {
	switch j.Playbook.Kind {
	case jobKindPlatform:
		return "Platform"
	case jobKindBuiltin:
		return "Built-in"
	}
	return ""
}

// modeLabel says what the job's mode is: Dry run, or Apply.
func (j apiJob) modeLabel() string { return modeLabel(j.Mode) }

// timeoutLabel says each run's timeout: "30m 0s", or the master's longest.
func (j apiJob) timeoutLabel() string {
	if j.TimeoutSeconds == nil {
		return "The master's longest, at each run"
	}
	return formatDuration(timeSeconds(*j.TimeoutSeconds))
}

// approvedLabel says which version of its playbook the job's owner
// approved: "Version 3", or "Its content as it was" for a built-in, which
// has no version.
func (j apiJob) approvedLabel() string {
	if j.Playbook.Version == nil {
		return "The built-in's content as it was"
	}
	return "Version " + strconv.FormatInt(*j.Playbook.Version, 10)
}

// fireView is how a job last fired, as its pages show it: the run that it
// started, with its status, when the viewer may read runs, and the path of
// the run that it started or waits for.
type fireView struct {
	fire *apiJobFire
	// run is the run that it started, or nil when the viewer may not read
	// runs, or it's gone.
	run *apiRun
	// runPath is the page of the run that it started or waits for, or ""
	// when the viewer may not read runs.
	runPath string
}

// code returns the code of a refused fire, or "".
func (f fireView) code() string {
	if f.fire == nil || f.fire.Error == nil {
		return ""
	}
	return f.fire.Error.Code
}

// newFireView returns how j last fired, for v in proj, with the run that
// it started, which it gets, should v may read runs.
func (s *server) newFireView(v *viewer, proj apiProject, j apiJob) fireView {
	fv := fireView{fire: j.LastFire}
	if fv.fire == nil || fv.fire.RunID == nil || !v.perms.canInProject("playbook_runs.read") {
		return fv
	}
	fv.runPath = proj.runPath(*fv.fire.RunID)
	if fv.fire.Outcome != fireStarted {
		return fv
	}
	run, err := v.api.run(proj.ID, *fv.fire.RunID)
	switch {
	case err == nil:
		fv.run = &run.apiRun
	case statusOf(err) == http.StatusNotFound:
		// Runs go with their retention: the fire keeps its ID.
		fv.runPath = ""
	default:
		s.log.Warn("can't read a job's last run", "error", err.Error())
	}
	return fv
}

// optionGroup is a group of a select's options, under its label.
type optionGroup struct {
	label   string
	options []selectOption
}

// playbookChoices are the playbooks that a job may run, or that its list
// filters by: the project's, if the viewer may read them, the platform's,
// and the built-ins that the project's cluster type runs.
type playbookChoices struct {
	project, platform []apiPlaybookSummary
	builtins          []apiBuiltin
}

// loadPlaybookChoices returns the playbooks that v may choose from in
// proj. Should one of their lists fail, the choices have the others.
func (s *server) loadPlaybookChoices(v *viewer, proj apiProject) playbookChoices {
	var c playbookChoices
	var err error
	if v.perms.canInProject("playbooks.read") {
		if c.project, err = v.api.playbookSummaries(proj.ID); err != nil {
			s.log.Warn("can't list the playbooks for the jobs' pages", "error", err.Error())
		}
	}
	if c.platform, err = v.api.platformPlaybooks(); err != nil {
		s.log.Warn("can't list the platform playbooks for the jobs' pages", "error", err.Error())
	}
	builtins, err := v.api.builtins()
	if err != nil {
		s.log.Warn("can't list the built-in playbooks for the jobs' pages", "error", err.Error())
	}
	for _, b := range builtins {
		if b.ClusterType == nil || *b.ClusterType == proj.ClusterType {
			c.builtins = append(c.builtins, b)
		}
	}
	return c
}

// groups returns the choices as a select's groups, with selected among
// them, labeled name, should the choices not have it, as a playbook that
// the viewer may not list.
func (c playbookChoices) groups(selected playbookRef, name string) []optionGroup {
	groups := []optionGroup{{label: "Project playbooks"}, {label: "Platform playbooks"}, {label: "Built-in playbooks"}}
	for _, p := range c.project {
		groups[0].options = append(groups[0].options, selectOption{value: playbookRef{jobKindProject, p.ID}.String(), label: p.Name})
	}
	for _, p := range c.platform {
		groups[1].options = append(groups[1].options, selectOption{value: playbookRef{jobKindPlatform, p.ID}.String(), label: p.Name})
	}
	for _, b := range c.builtins {
		groups[2].options = append(groups[2].options, selectOption{value: playbookRef{jobKindBuiltin, b.Key}.String(), label: b.Name})
	}
	if selected.kind != "" {
		i := map[string]int{jobKindProject: 0, jobKindPlatform: 1, jobKindBuiltin: 2}[selected.kind]
		if !slices.ContainsFunc(groups[i].options, func(o selectOption) bool { return o.value == selected.String() }) {
			groups[i].options = append(groups[i].options, selectOption{value: selected.String(), label: cmp.Or(name, "A deleted playbook")})
		}
	}
	return slices.DeleteFunc(groups, func(g optionGroup) bool { return len(g.options) == 0 })
}

// builtin returns the built-in with key, or false.
func (c playbookChoices) builtin(key string) (apiBuiltin, bool) {
	i := slices.IndexFunc(c.builtins, func(b apiBuiltin) bool { return b.Key == key })
	if i < 0 {
		return apiBuiltin{}, false
	}
	return c.builtins[i], true
}

// jobPlaybookField is the playbook of a job's form, or of the list's filter:
// a select whose options are in groups, by kind.
type jobPlaybookField struct {
	id, name, label string
	// any is the label of the option of none, such as Any, or "".
	any    string
	groups []optionGroup
	value  string
	hint   string
	err    string
}

// hintID and errID are the ids of the select's hint and error.
func (f jobPlaybookField) hintID() string { return f.id + "-hint" }
func (f jobPlaybookField) errID() string  { return f.id + "-error" }

// describedBy returns the id of what describes the select.
func (f jobPlaybookField) describedBy() string {
	return selectField{id: f.id, hint: f.hint, err: f.err}.describedBy()
}

// presetRepeats are the presets of a schedule, and the weekdays and the
// days of the month that they take.
var presetRepeats = []selectOption{
	{value: "hourly", label: "Hourly"}, {value: "daily", label: "Daily at"},
	{value: "weekly", label: "Weekly on"}, {value: "monthly", label: "Monthly on"},
}

// presetFields are a job's form's presets, which fill in its schedule:
// hourly, at the minute of at; daily at at; weekly, on weekday, at at; or
// monthly, on day, at at.
type presetFields struct {
	repeat, weekday, day selectField
	at                   formField
}

// newPresetFields returns the presets, with what form has.
func newPresetFields(form url.Values) presetFields {
	p := presetFields{
		repeat: selectField{id: "preset", name: "preset", label: "Preset", options: presetRepeats,
			value: cmp.Or(form.Get("preset"), "daily")},
		weekday: selectField{id: "preset-weekday", name: "preset_weekday", label: "Weekday",
			value: cmp.Or(form.Get("preset_weekday"), "1")},
		day: selectField{id: "preset-day", name: "preset_day", label: "Day of the month",
			value: cmp.Or(form.Get("preset_day"), "1")},
		at: formField{id: "preset-at", name: "preset_at", label: "At", kind: "text", autocomplete: "off",
			verbatim: true, inputMode: "numeric", value: cmp.Or(form.Get("preset_at"), "02:00"), hint: "HH:MM, 24 hours."},
	}
	for i, day := range []string{"Monday", "Tuesday", "Wednesday", "Thursday", "Friday", "Saturday", "Sunday"} {
		p.weekday.options = append(p.weekday.options, selectOption{value: strconv.Itoa((i + 1) % 7), label: day})
	}
	for d := 1; d <= 31; d++ {
		p.day.options = append(p.day.options, selectOption{value: strconv.Itoa(d), label: strconv.Itoa(d)})
	}
	return p
}

// schedule returns the cron expression that the presets fill in, or false,
// with the error of the field at fault.
func (p *presetFields) schedule() (string, bool) {
	hour, minute, ok := parseClock(p.at.value)
	if !ok {
		p.at.err = "At must be a time of day, HH:MM, such as 02:00."
		return "", false
	}
	switch p.repeat.value {
	case "hourly":
		return fmt.Sprintf("%d * * * *", minute), true
	case "weekly":
		return fmt.Sprintf("%d %d * * %s", minute, hour, p.weekday.value), true
	case "monthly":
		return fmt.Sprintf("%d %d %s * *", minute, hour, p.day.value), true
	}
	return fmt.Sprintf("%d %d * * *", minute, hour), true
}

// parseClock returns the hour and the minute of a time of day, HH:MM.
func parseClock(s string) (hour, minute int, ok bool) {
	h, m, found := strings.Cut(strings.TrimSpace(s), ":")
	hour, errH := strconv.Atoi(h)
	minute, errM := strconv.Atoi(m)
	if !found || errH != nil || errM != nil || hour < 0 || hour > 23 || minute < 0 || minute > 59 || len(m) != 2 {
		return 0, 0, false
	}
	return hour, minute, true
}

// scheduleTime is a time of a schedule: in UTC, and in its time zone, as
// the pages show it, with its weekday and its zone's abbreviation, which
// shows a change of the clocks: "Mon 2026-12-21 02:00 CET".
type scheduleTime struct {
	at    time.Time
	local string
}

// schedulePreview is the next times of a schedule, as a job's form and
// its page show them: in the job's time zone, then in UTC, and, by the
// local-time script, in the viewer's own; or why there are none.
type schedulePreview struct {
	// path is the route that gets the region again as the schedule and
	// the time zone change, or "" on a job's page, where they don't.
	path  string
	zone  string
	times []scheduleTime
	// problem says why the times can't show, such as a schedule that
	// isn't one, or "", and empty that there's no schedule yet.
	problem string
	empty   bool
}

// utcZone reports whether the preview's time zone is UTC, whose times show
// once.
func (p schedulePreview) utcZone() bool { return p.zone == "UTC" || p.zone == "Etc/UTC" }

// newScheduleTimes returns times as a schedule in zone shows them: in the
// zone, which Go's tzdata has as the master's does, or in UTC should it
// not.
func newScheduleTimes(times []time.Time, zone string) []scheduleTime {
	loc, err := time.LoadLocation(zone)
	if err != nil {
		loc = time.UTC
	}
	out := make([]scheduleTime, len(times))
	for i, t := range times {
		out[i] = scheduleTime{at: t, local: t.In(loc).Format("Mon 2006-01-02 15:04 MST")}
	}
	return out
}

// newSchedulePreview returns the next times of schedule in zone, which the
// API previews, or what it refused them for, as v's form in proj shows
// them.
func (s *server) newSchedulePreview(v *viewer, proj apiProject, schedule, zone string) schedulePreview {
	sp := schedulePreview{path: proj.schedulePreviewPath(), zone: cmp.Or(strings.TrimSpace(zone), "UTC")}
	if strings.TrimSpace(schedule) == "" {
		sp.empty = true
		return sp
	}
	got, err := v.api.schedulePreview(proj.ID, strings.TrimSpace(schedule), strings.TrimSpace(zone))
	if err != nil {
		e, ok := asAPIError(err)
		switch {
		case ok && e.status == http.StatusUnprocessableEntity:
			sp.problem = scheduleProblem(e)
		case ok && e.status == http.StatusForbidden:
			sp.problem = "Previewing a schedule requires the permission jobs.read."
		default:
			s.log.Warn("can't preview a job's schedule", "error", err.Error())
			sp.problem = "The next times can't be shown now. Saving checks the schedule all the same."
		}
		return sp
	}
	sp.zone, sp.times = got.TimeZone, newScheduleTimes(got.Times, got.TimeZone)
	return sp
}

// scheduleProblem returns what a 422 of a schedule's preview says, as a
// sentence about its field: "Schedule has 4 fields: …".
func scheduleProblem(e *apiError) string {
	for _, p := range e.fields {
		switch p.Location {
		case "body.schedule", "query.schedule":
			return sentence("Schedule " + p.Message)
		case "body.time_zone", "query.time_zone":
			return sentence("Time zone " + p.Message)
		}
	}
	return sentence(e.detail)
}

// jobForm is New job's form, or Edit job's: the job's name, description,
// playbook, schedule, time zone and the schedule's presets and next times,
// then the run form's fields, which the job's runs take (startRunForm),
// with what its post failed with.
type jobForm struct {
	action string
	// editing is Edit job's form, which changes the job, rather than
	// creating one.
	editing     bool
	notice      *alert
	name        formField
	description formField
	playbook    jobPlaybookField
	schedule    formField
	timeZone    formField
	presets     presetFields
	preview     schedulePreview
	run         startRunForm
	// builtinParams lists a built-in's parameters, whose values the
	// extra vars hold, or "".
	builtinParams string
}

// fieldErrors counts the fields of f that have an error.
func (f *jobForm) fieldErrors() int {
	n := f.run.fieldErrors()
	for _, e := range []string{f.name.err, f.description.err, f.playbook.err, f.schedule.err, f.timeZone.err, f.presets.at.err} {
		if e != "" {
			n++
		}
	}
	return n
}

// timeZoneOptions are the time zones that the form's list offers.
func (f jobForm) timeZoneOptions() []string { return timeZones }

// jobDrawer is the drawer of New job, over the list of jobs, or of Edit
// job, over the job's page.
type jobDrawer struct {
	project apiProject
	// title is New job or Edit job, and jobName the job's name, on Edit.
	title, jobName string
	closePath      string
	// takeover is the name of the job's owner, when the viewer, who saves
	// it, isn't them, or "".
	takeover string
	// change says how the job's playbook changed since it was approved,
	// or is nil: saving the job approves it as it is now only when the
	// form's Approve is checked (#231). playbookPath is the playbook's
	// page, or "" when the viewer may not read it.
	change       *playbookChange
	playbookPath string
	form         jobForm
}

// formValuesOf returns the form's values of j, as Edit job's form starts.
func formValuesOf(j apiJobDetail) url.Values {
	form := url.Values{
		"name": {j.Name}, "description": {j.Description}, "playbook": {refOf(j.Playbook).String()},
		"schedule": {j.Schedule}, "time_zone": {j.TimeZone}, "mode": {j.Mode}, "server_id": j.ServerIDs,
	}
	if len(j.ExtraVars) > 0 && !bytes.Equal(bytes.TrimSpace(j.ExtraVars), []byte("{}")) {
		var b bytes.Buffer
		if json.Indent(&b, j.ExtraVars, "", "  ") == nil {
			form.Set("extra_vars", b.String())
		} else {
			form.Set("extra_vars", string(j.ExtraVars))
		}
	}
	if j.TimeoutSeconds != nil {
		form.Set("timeout", strconv.FormatInt(*j.TimeoutSeconds/60, 10))
	}
	return form
}

// newJobForm returns the form that posts to action, filled with form, as
// v in proj sees it, with the run form's fields of the playbook that it
// names: none of the servers for a platform playbook that runs on the
// master alone, and the cluster's alone for a built-in that forms it.
// posted says that form is a post's, whose empty fields stay empty.
func (s *server) newJobForm(v *viewer, proj apiProject, action string, choices playbookChoices, form url.Values, posted bool) (jobForm, error) {
	ref := parsePlaybookRef(form.Get("playbook"))
	f := jobForm{
		action: action,
		name: formField{id: "name", name: "name", label: "Name", kind: "text", value: form.Get("name"),
			autocomplete: "off", verbatim: true, required: true,
			hint: "Lowercase letters, digits and hyphens, such as nightly-backup: unique in the project."},
		description: formField{id: "description", name: "description", label: "Description", value: form.Get("description"),
			rows: 3, hint: "Optional. What the job does, for people: Markdown, up to 10,000 characters."},
		playbook: jobPlaybookField{id: "playbook", name: "playbook", label: "Playbook", value: ref.String(),
			groups: choices.groups(ref, form.Get("playbook_name")),
			hint:   "Each run copies the playbook as it is then. Saving the job approves it as it is now: a run never starts with content that the job's owner didn't approve."},
		schedule: formField{id: "schedule", name: "schedule", label: "Schedule", kind: "text", value: form.Get("schedule"),
			autocomplete: "off", verbatim: true, required: true,
			hint: "A cron expression of 5 fields, minute, hour, day of the month, month and day of the week, such as 0 2 * * * for 02:00 every day; or @hourly, @daily, @weekly, @monthly or @yearly. The presets below fill one in."},
		timeZone: formField{id: "time_zone", name: "time_zone", label: "Time zone", kind: "text",
			value: form.Get("time_zone"), autocomplete: "off", verbatim: true, list: timeZonesListID,
			hint: "An IANA time zone, such as Europe/Sarajevo: type to search them. The schedule's times are its wall-clock times, and a clock change never runs the job twice for one time. UTC when it's empty."},
		presets: newPresetFields(form),
	}
	if !posted && f.timeZone.value == "" {
		f.timeZone.value = "UTC"
	}
	srvs, err := s.projectServers(v, proj)
	if err != nil {
		return jobForm{}, err
	}
	onMaster, clusterOnly := false, false
	switch ref.kind {
	case jobKindBuiltin:
		if b, ok := choices.builtin(ref.id); ok {
			if b.FormsCluster && srvs != nil {
				srvs = slices.DeleteFunc(srvs, func(srv apiServer) bool { return srv.ClusterRole == clusterRoleDatabase })
			}
			f.builtinParams, clusterOnly = paramsText(b.parametersIn(proj)), b.FormsCluster
		}
	case jobKindPlatform:
		p, err := v.api.platformPlaybook(ref.id)
		switch {
		case err == nil:
			onMaster = !p.NeedsServers
		case !refused(err):
			s.log.Warn("can't read a job's platform playbook", "error", err.Error())
		}
	}
	f.run = newStartRunForm(action, srvs, nil, nil, form, posted)
	if !posted && form.Get("mode") == "" {
		// A job applies its playbook unless it's told to check, as the
		// API's and labctl's do: one that dry-runs by mistake changes
		// nothing, night after night.
		f.run.mode.value = modeRun
	}
	f.run.platform, f.run.clusterOnly = ref.kind == jobKindPlatform, clusterOnly
	if onMaster {
		f.run.runOnMaster()
	}
	f.run.extraVars.hint = `Optional. A JSON object, such as {"retain_days": 14}, up to 256 KiB, for each run. The master keeps it sealed, ` +
		"and shows its values only to holders of jobs.manage. Its values are plain text, never templates: no {{, {% or {#, " +
		"nor a key of Ansible's own, ansible_*. A secret belongs in a secret variable, which the playbook references."
	if f.builtinParams != "" {
		f.run.extraVars.hint = "Optional. The built-in's parameters, as a JSON object: " + f.builtinParams +
			". Those left out keep their defaults. A secret belongs in a secret variable, never here."
	}
	f.run.timeout.hint = "Optional. How long each run may take, in minutes, 1 at least; empty for the master's longest, at each run."
	f.preview = s.newSchedulePreview(v, proj, f.schedule.value, f.timeZone.value)
	return f, nil
}

// paramsText lists a built-in's parameters, each with its type and its
// default, or whether it's required: "install_docker (bool, true by
// default)". The built-in's page describes them in full.
func paramsText(params []apiBuiltinParameter) string {
	parts := make([]string, len(params))
	for i, p := range params {
		switch {
		case p.Required:
			parts[i] = p.Name + " (" + p.Type + ", required)"
		case p.Default != nil:
			def, _ := json.Marshal(p.Default)
			parts[i] = fmt.Sprintf("%s (%s, %s by default)", p.Name, p.Type, def)
		default:
			parts[i] = p.Name + " (" + p.Type + ")"
		}
	}
	return strings.Join(parts, ", ")
}

// request returns the API's body of the form's post, or false, with the
// fields' errors set, when what was posted can't be sent: no playbook,
// extra vars that aren't a JSON object, or a timeout that isn't a number
// of minutes.
func (f *jobForm) request(form url.Values) (jobRequest, bool) {
	in, ok := f.run.request(startRunRequest{}, form)
	ref := parsePlaybookRef(f.playbook.value)
	if ref.kind == "" {
		f.playbook.err = "Choose the playbook that the job runs."
		ok = false
	}
	req := jobRequest{
		Name: strings.TrimSpace(f.name.value), Description: f.description.value, ServerIDs: in.ServerIDs, Mode: in.Mode,
		ExtraVars: in.ExtraVars, TimeoutSeconds: in.TimeoutSeconds, Schedule: strings.TrimSpace(f.schedule.value),
		TimeZone: strings.TrimSpace(f.timeZone.value),
	}
	switch ref.kind {
	case jobKindProject:
		req.PlaybookID = ref.id
	case jobKindPlatform:
		req.PlatformPlaybookID = ref.id
	case jobKindBuiltin:
		req.BuiltinKey = ref.id
	}
	return req, ok
}

// patch returns the change of job, the job as Edit job loaded it, that
// the form's post makes: every field of the form. A job's timeout can't
// be taken off, which the API keeps once it's set, so an empty one is the
// field's error.
func (f *jobForm) patch(form url.Values, job apiJobDetail) (jobPatch, bool) {
	in, ok := f.request(form)
	if in.TimeoutSeconds == 0 && job.TimeoutSeconds != nil && f.run.timeout.err == "" {
		f.run.timeout.err = "Timeout can't be taken off a job once it's set: give a number of minutes. Each run may still take the master's longest at most."
		ok = false
	}
	p := jobPatch{
		Name: &in.Name, Description: &in.Description, Mode: &in.Mode, Schedule: &in.Schedule, TimeZone: &in.TimeZone,
		ExtraVars: in.ExtraVars,
	}
	if p.ExtraVars == nil {
		p.ExtraVars = json.RawMessage("{}")
	}
	// Approve approves the content that the form showed, of the job's
	// playbook: not of another that the form chose since.
	if h := form.Get("approve_content_hash"); h != "" && form.Get("playbook") == refOf(job.Playbook).String() {
		p.ApproveContentHash = h
	}
	switch {
	case in.PlaybookID != "":
		p.PlaybookID = &in.PlaybookID
	case in.PlatformPlaybookID != "":
		p.PlatformPlaybookID = &in.PlatformPlaybookID
	case in.BuiltinKey != "":
		p.BuiltinKey = &in.BuiltinKey
	}
	// A form without servers keeps the job's: the viewer may not read
	// them. One of a playbook that runs on the master takes none.
	switch {
	case f.run.onMaster:
		p.ServerIDs = &[]string{}
	case f.run.servers != nil:
		ids := in.ServerIDs
		if ids == nil {
			ids = []string{}
		}
		p.ServerIDs = &ids
	}
	if in.TimeoutSeconds != 0 {
		p.TimeoutSeconds = &in.TimeoutSeconds
	}
	return p, ok
}

// jobFailed sets what f says when the API refused its post with err, for v in
// proj, titled title, and returns the status to answer with: each problem
// at its field, with the API's text, and the notice above them with its
// code.
func (s *server) jobFailed(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject, err error, title string, f *jobForm) int {
	e, ok := asAPIError(err)
	if !ok {
		var status int
		f.notice, status = s.formFailed(w, r, err, title)
		return status
	}
	at := func(location string) (string, bool) {
		for _, p := range e.fields {
			if p.Location == location || strings.HasPrefix(p.Location, location+".") || strings.HasPrefix(p.Location, location+"[") {
				return p.Message, true
			}
		}
		return "", false
	}
	fieldsNotice := func() int {
		n := f.fieldErrors()
		f.notice = &alert{kind: noticeError, title: title, message: fixBelow(max(n, 1)), code: e.code}
		return e.status
	}
	switch e.code {
	case "job_changed":
		f.notice = &alert{kind: noticeWarning, title: title,
			message: "Someone changed the job since this form loaded: open it again, and make your change on what it is now.", code: e.code}
		return e.status
	case "playbook_changed":
		f.notice = &alert{kind: noticeWarning, title: title,
			message: "Its playbook changed again since this form loaded: open it again, review what changed now, and approve that.", code: e.code}
		return e.status
	case "job_name_taken":
		f.name.err = "Name is another job's: choose another."
		return fieldsNotice()
	case "job_limit_reached", "playbook_invalid", "no_servers", "builtin_cluster_type_mismatch",
		"builtin_cluster_source_mismatch", "unknown_parameter", "permission_denied":
		f.notice = &alert{kind: noticeError, title: title, message: sentence(e.detail), code: e.code}
		if e.code == "playbook_invalid" {
			f.notice.message = "The playbook doesn't pass the master's validation: validate it on its page, and fix its errors."
		}
		return e.status
	case "playbook_not_found", "builtin_playbook_not_found":
		f.playbook.err = "The playbook is gone: choose another."
		return fieldsNotice()
	case "schedule_invalid":
		msg, _ := at("body.schedule")
		f.schedule.err = sentence("Schedule " + cmp.Or(msg, e.detail))
		return fieldsNotice()
	case "time_zone_invalid":
		msg, _ := at("body.time_zone")
		f.timeZone.err = sentence("Time zone " + cmp.Or(msg, e.detail))
		return fieldsNotice()
	case "extra_var_reserved", "unsupported_variable_reference", "extra_vars_templated":
		if len(e.fields) > 0 {
			key := strings.TrimPrefix(strings.TrimPrefix(e.fields[0].Location, "body.extra_vars"), ".")
			f.run.extraVars.err = sentence("Extra vars: " + key + " " + e.fields[0].Message)
		}
		return fieldsNotice()
	case "unknown_servers":
		f.run.serverErr = "A server that the form listed is no longer the project's: choose the servers again."
		return fieldsNotice()
	case "database_server":
		f.run.serverErr = sentence(e.detail)
		return fieldsNotice()
	case "variables_missing", "server_named_localhost":
		status := s.startFailed(w, r, v, proj, err, &f.run)
		f.run.notice.title = title
		if e.code == "variables_missing" {
			f.run.notice.message = "The playbook or the extra vars reference variables that neither the project nor the platform has: create them, then save the job again."
		}
		f.notice, f.run.notice = f.run.notice, nil
		f.notice.code = e.code
		return status
	case "validation_failed":
		fields := map[string]*string{
			"body.name": &f.name.err, "body.description": &f.description.err, "body.schedule": &f.schedule.err,
			"body.time_zone": &f.timeZone.err, "body.extra_vars": &f.run.extraVars.err, "body.timeout_seconds": &f.run.timeout.err,
			"body.mode": &f.run.mode.err, "body.server_ids": &f.run.serverErr, "body.builtin_key": &f.playbook.err,
			"body.playbook_id": &f.playbook.err, "body.platform_playbook_id": &f.playbook.err,
		}
		labels := map[string]string{
			"body.name": "Name", "body.description": "Description", "body.schedule": "Schedule", "body.time_zone": "Time zone",
			"body.extra_vars": "Extra vars", "body.timeout_seconds": "Timeout", "body.mode": "Mode", "body.server_ids": "Servers",
			"body.builtin_key": "Playbook", "body.playbook_id": "Playbook", "body.platform_playbook_id": "Playbook",
		}
		placed := 0
		for _, p := range e.fields {
			key := p.Location
			if i := strings.IndexAny(key[min(len(key), 5):], ".["); i >= 0 {
				key = key[:5+i]
			}
			if dst, ok := fields[key]; ok && *dst == "" {
				*dst = sentence(labels[key] + " " + p.Message)
				placed++
			}
		}
		if placed > 0 {
			return fieldsNotice()
		}
	}
	var status int
	f.notice, status = s.formFailed(w, r, err, title)
	if f.notice != nil && f.notice.code == "" {
		f.notice.code = e.code
	}
	return status
}

// jobRow is a job in the list: the job, and how it last fired.
type jobRow struct {
	job  apiJob
	fire fireView
}

// jobListView is the list of a project's jobs, with its filters, and the
// drawer of New job over it, if it's open.
type jobListView struct {
	project apiProject
	filter  jobFilter
	rows    []jobRow
	people  jobPeople
	choices playbookChoices
	// canCreate gives New job.
	canCreate bool
	drawer    *jobDrawer
}

// playbookField and pausedField are the filter's selects.
func (v jobListView) playbookField() jobPlaybookField {
	return jobPlaybookField{id: "filter-playbook", name: "playbook", label: "Playbook", any: "Any",
		value: v.filter.playbook.String(), groups: v.choices.groups(v.filter.playbook, "")}
}

func (v jobListView) pausedField() selectField {
	return selectField{id: "filter-paused", name: "paused", label: "Paused", value: v.filter.paused,
		options: []selectOption{{value: "", label: "Any"}, {value: "true", label: "Paused"}, {value: "false", label: "Not paused"}}}
}

// empty is what the list says when it has no jobs.
func (v jobListView) empty() string {
	switch {
	case v.filter.filtered():
		return "No jobs match the filters."
	case v.canCreate:
		return "The project has no jobs yet. Schedule a playbook with New job, or with Schedule… on its page."
	}
	return "The project has no jobs yet."
}

// canChangeJobs reports whether v may create, change and resume jobs in
// the project: jobs.manage, and playbook_runs.execute, since their runs
// start as v from then on.
func canChangeJobs(v *viewer) bool {
	return v.perms.canInProject("jobs.manage") && v.perms.canInProject("playbook_runs.execute")
}

// loadJobList returns the list of proj's jobs, filtered by r's query, as v
// sees it. Should the API fail, it answers with failPage, and ok is false.
func (s *server) loadJobList(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) (jobListView, bool) {
	lv := jobListView{project: proj, filter: jobFilterOf(r), canCreate: canChangeJobs(v)}
	list, err := v.api.jobs(proj.ID, lv.filter.apiQuery())
	if err != nil {
		s.failPage(w, r, v, err)
		return jobListView{}, false
	}
	for _, j := range list {
		lv.rows = append(lv.rows, jobRow{job: j, fire: s.newFireView(v, proj, j)})
	}
	lv.people = s.loadPeople(v, proj)
	lv.choices = s.loadPlaybookChoices(v, proj)
	return lv, true
}

// jobList serves GET /projects/{id}/jobs: the project's jobs, in the order
// of their names, filtered by its query, which a GET form sets, so that a
// filtered view is a link, with New job for those who may create one.
func (s *server) jobList(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if !v.perms.canInProject("jobs.read") {
		s.notAllowed(w, r, v, jobsNotAllowed)
		return
	}
	lv, ok := s.loadJobList(w, r, v, proj)
	if !ok {
		return
	}
	s.render(w, r, http.StatusOK, jobListPage(s.newPage(r, v, "Jobs"), lv))
}

// renderNewJob renders the list of jobs with New job's drawer, d, open over
// it, with status: a live page, whose region of the schedule's next times
// follows the fields.
func (s *server) renderNewJob(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject, status int, lv jobListView, f jobForm) {
	lv.drawer = &jobDrawer{project: proj, title: "New job", closePath: withQuery(proj.jobsPath(), lv.filter.query()), form: f}
	p := s.newPage(r, v, "New job")
	p.live = true
	s.render(w, r, status, jobListPage(p, lv))
}

// newJob serves GET /projects/{id}/jobs/new: New job's drawer, over the
// list of jobs, with the playbook of the list's filter filled in, as a
// playbook's Schedule… opens it.
func (s *server) newJob(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if !canChangeJobs(v) || !v.perms.canInProject("jobs.read") {
		s.notAllowed(w, r, v, manageJobNotAllowed)
		return
	}
	lv, ok := s.loadJobList(w, r, v, proj)
	if !ok {
		return
	}
	form := url.Values{"playbook": {lv.filter.playbook.String()}}
	f, err := s.newJobForm(v, proj, r.URL.RequestURI(), lv.choices, form, false)
	if err != nil {
		s.failPage(w, r, v, err)
		return
	}
	s.renderNewJob(w, r, v, proj, http.StatusOK, lv, f)
}

// fillOrPreview answers a post of a job's form whose button saves nothing:
// Fill in schedule, which fills the schedule in from the presets, and
// Show next times. It reports whether the post was one of them.
func (s *server) fillOrPreview(v *viewer, proj apiProject, form url.Values, f *jobForm) (status int, ok bool) {
	switch {
	case form.Has("fill"):
		if cron, valid := f.presets.schedule(); valid {
			f.schedule.value = cron
			f.preview = s.newSchedulePreview(v, proj, f.schedule.value, f.timeZone.value)
		}
	case form.Has("preview"):
		// newJobForm previewed the schedule as it was posted.
	default:
		return 0, false
	}
	if f.presets.at.err != "" {
		return http.StatusUnprocessableEntity, true
	}
	return http.StatusOK, true
}

// createJob serves POST /projects/{id}/jobs/new: it creates the job, and
// sends the browser to its page. Fill in schedule and Show next times
// answer the form again, saving nothing. Should the post fail, the form
// answers again, with what was posted, and what the API refused, at its
// fields.
func (s *server) createJob(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	form, ok := readForm(w, r)
	if !ok {
		return
	}
	form = lineFeedsOf(form, "description", "extra_vars")
	if !canChangeJobs(v) || !v.perms.canInProject("jobs.read") {
		s.notAllowed(w, r, v, manageJobNotAllowed)
		return
	}
	lv, ok := s.loadJobList(w, r, v, proj)
	if !ok {
		return
	}
	f, err := s.newJobForm(v, proj, r.URL.RequestURI(), lv.choices, form, true)
	if err != nil {
		s.failPage(w, r, v, err)
		return
	}
	if status, done := s.fillOrPreview(v, proj, form, &f); done {
		s.renderNewJob(w, r, v, proj, status, lv, f)
		return
	}
	status := http.StatusUnprocessableEntity
	in, valid := f.request(form)
	if valid {
		j, err := v.api.createJob(proj.ID, in)
		switch {
		case err == nil:
			s.setFlash(w, alert{kind: noticeSuccess, title: "Job created.", message: "It runs as you, at the times of its schedule."})
			http.Redirect(w, r, proj.jobPath(j.ID), http.StatusSeeOther) //nolint:gosec // G710: projectPath and jobPath escape the IDs, so the path stays below /projects/ on this site.
			return
		case isUnauthenticated(err):
			s.toSignIn(w, r, true)
			return
		case statusOf(err) == http.StatusNotFound && hasCode(err, "project_not_found"):
			s.failPage(w, r, v, err)
			return
		}
		status = s.jobFailed(w, r, v, proj, err, "Job not created.", &f)
	} else {
		f.notice = &alert{kind: noticeError, title: "Job not created.", message: fixBelow(f.fieldErrors())}
	}
	s.renderNewJob(w, r, v, proj, status, lv, f)
}

// lineFeedsOf returns form with the line breaks of the fields named as LF,
// as textareas post them as CRLF.
func lineFeedsOf(form url.Values, names ...string) url.Values {
	for _, name := range names {
		if form.Has(name) {
			form.Set(name, lineFeeds(form.Get(name)))
		}
	}
	return form
}

// schedulePreviewRegion serves GET /projects/{id}/jobs/schedule-preview,
// which a job's form's region gets as its schedule and its time zone are
// typed: the schedule's next times, from the API's preview, as the region's
// content.
func (s *server) schedulePreviewRegion(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if !v.perms.canInProject("jobs.read") {
		s.notAllowed(w, r, v, jobsNotAllowed)
		return
	}
	q := r.URL.Query()
	s.render(w, r, http.StatusOK, schedulePreviewBody(s.newSchedulePreview(v, proj, q.Get("schedule"), q.Get("time_zone"))))
}

// playbookChange says how a job's playbook changed since it was approved:
// its version and hash now, and what changed, if a run of the approved
// version is kept to compare it with.
type playbookChange struct {
	// version is the playbook's version now, or 0 for a built-in, hash
	// the hash of its content now, which approving it names, and known
	// whether the page could read the playbook.
	version int64
	hash    string
	known   bool
	// diff is how the approved content differs from the content now, and
	// approvedRun the page of the run whose copy is the approved content,
	// or nil and "" when no run of it is at hand.
	diff        []diffHunk
	approvedRun string
}

// jobView is a job's page: the job, with what the viewer may do with it,
// how it last fired, its runs, its alerts, whether its playbook changed
// since it was approved, and Edit job's drawer, when it's open.
type jobView struct {
	project apiProject
	job     apiJobDetail
	people  jobPeople
	// canManage pauses and deletes it, and reads its extra vars' values;
	// canChange edits and resumes it, canRun runs it now, and canReadRuns
	// lists its runs.
	canManage, canChange, canRun, canReadRuns bool
	// servers are the project's servers' names, by ID, or nil when the
	// viewer may not read them.
	servers map[string]string
	fire    fireView
	runs    []apiRun
	// playbookPath is the page of its playbook, or "" when the viewer may
	// not read it.
	playbookPath string
	change       *playbookChange
	alerts       *targetAlertsView
	preview      schedulePreview
	// runKey is Run now's idempotency key, and failed what an action's
	// post failed with, with failure's notices of the start that it
	// refused: the run in progress, the missing variables and the servers.
	runKey  string
	failed  *alert
	failure startRunForm
	drawer  *jobDrawer
}

// path returns the job's page, and the paths of its actions.
func (v jobView) path() string       { return v.project.jobPath(v.job.ID) }
func (v jobView) editPath() string   { return v.path() + "/edit" }
func (v jobView) pausePath() string  { return v.path() + "/pause" }
func (v jobView) resumePath() string { return v.path() + "/resume" }
func (v jobView) runPath() string    { return v.path() + "/run" }
func (v jobView) deletePath() string { return v.path() + "/delete" }

// owned reports whether the viewer owns the job, which their change or
// resume doesn't take over.
func (v jobView) owned() bool { return v.job.Owner.ID == v.people.viewer }

// takeoverNote says, to a viewer who may take the job over, that their
// resume or change makes it run as them, and as whom it runs now; or ""
// for its owner, and for one who may not.
func (v jobView) takeoverNote() string {
	if !v.canChange || v.owned() {
		return ""
	}
	how := "if you edit it"
	switch {
	case v.job.Paused:
		how = "if you resume it or edit it"
	case v.change != nil:
		how = "if you approve its playbook or edit it"
	}
	return "This job will run as you from now on " + how + ": it runs as " + v.people.owner(v.job.apiJob) + " now."
}

// approveLabel is the label of the approval of a job's playbook as it is
// now, which resumes a paused job too.
func (v jobView) approveLabel() string {
	if v.job.Paused {
		return "Approve and resume"
	}
	return "Approve the current playbook"
}

// serverNames returns the names of the job's servers, or their IDs, for
// those whom the page doesn't know.
func (v jobView) serverNames() []string {
	names := make([]string, len(v.job.ServerIDs))
	for i, id := range v.job.ServerIDs {
		names[i] = cmp.Or(v.servers[id], id)
	}
	return names
}

// extraVarsText returns the job's extra vars, as a JSON object, indented,
// for a viewer who may read their values, or "" for one who may not, and
// for a job without any.
func (v jobView) extraVarsText() string {
	if !v.canManage || len(v.job.ExtraVars) == 0 || bytes.Equal(bytes.TrimSpace(v.job.ExtraVars), []byte("{}")) {
		return ""
	}
	var b bytes.Buffer
	if json.Indent(&b, v.job.ExtraVars, "", "  ") != nil {
		return string(v.job.ExtraVars)
	}
	return b.String()
}

// playbookPathOf returns the page of the job's playbook in proj, or ""
// when v may not read it.
func playbookPathOf(v *viewer, proj apiProject, pb apiJobPlaybook) string {
	ref := refOf(pb)
	switch ref.kind {
	case jobKindPlatform:
		return proj.platformPlaybookPath(ref.id)
	case jobKindBuiltin:
		return proj.builtinPath(ref.id)
	case jobKindProject:
		if v.perms.canInProject("playbooks.read") {
			return proj.playbookPath(ref.id)
		}
	}
	return ""
}

// loadJob returns the job of proj whose ID the path has. Should the API
// fail, as for a job that doesn't exist, it answers with failPage, and ok
// is false.
func (s *server) loadJob(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) (apiJobDetail, bool) {
	j, err := v.api.job(proj.ID, r.PathValue("job_id"))
	if err != nil {
		s.failPage(w, r, v, err)
		return apiJobDetail{}, false
	}
	return j, true
}

// newJobView returns the page of j, of proj, for v: with how it last
// fired, its newest runs, the names of its servers and its people, its
// alerts, and whether its playbook changed since it was approved.
func (s *server) newJobView(r *http.Request, v *viewer, proj apiProject, j apiJobDetail) jobView {
	jv := jobView{
		project: proj, job: j, canManage: v.perms.canInProject("jobs.manage"), canChange: canChangeJobs(v),
		canRun: v.perms.canInProject("playbook_runs.execute"), canReadRuns: v.perms.canInProject("playbook_runs.read"),
		playbookPath: playbookPathOf(v, proj, j.Playbook), runKey: newIdempotencyKey(),
		preview: schedulePreview{zone: j.TimeZone, times: newScheduleTimes(j.NextRuns, j.TimeZone)},
	}
	jv.people = s.loadPeople(v, proj)
	jv.fire = s.newFireView(v, proj, j.apiJob)
	if v.perms.canInProject("servers.read") {
		list, err := v.api.servers(proj.ID)
		if err != nil {
			s.log.Warn("can't list the servers for a job's page", "error", err.Error())
		}
		jv.servers = map[string]string{}
		for _, srv := range list {
			jv.servers[srv.ID] = srv.Name
		}
	}
	var runs []apiRun
	if jv.canReadRuns {
		page, err := v.api.runs(proj.ID, runFilter{jobID: j.ID})
		if err != nil {
			s.log.Warn("can't list a job's runs", "error", err.Error())
		}
		runs = page.Items
		jv.runs = runs[:min(len(runs), jobRunsShown)]
	}
	jv.change = s.playbookChangeOf(v, proj, j, runs)
	jv.alerts = s.targetAlerts(r, v, proj, alertTarget{"job", j.ID})
	return jv
}

// playbookChangeOf returns how j's playbook changed since it was approved,
// or nil when it didn't: its content's hash now differs from the approved
// one, or, for a viewer who may not read the playbook, its last fire was
// refused with playbook_changed since it was last approved. What changed
// shows when a run of the approved content is at hand, among runs, the
// job's newest, or the playbook's.
func (s *server) playbookChangeOf(v *viewer, proj apiProject, j apiJobDetail, runs []apiRun) *playbookChange {
	ref := refOf(j.Playbook)
	var hash, content string
	var version int64
	var err error
	switch ref.kind {
	case jobKindProject:
		if v.perms.canInProject("playbooks.read") {
			var p apiPlaybook
			if p, err = v.api.playbook(proj.ID, ref.id); err == nil {
				hash, content, version = p.ContentHash, p.Content, p.Version
			}
		}
	case jobKindPlatform:
		var p apiPlatformPlaybook
		if p, err = v.api.platformPlaybook(ref.id); err == nil {
			hash, content, version = p.ContentHash, p.Content, p.Version
		}
	case jobKindBuiltin:
		var b apiBuiltinDetail
		if b, err = v.api.builtin(ref.id); err == nil {
			hash, content = b.ContentHash, b.Content
		}
	}
	if err != nil {
		s.log.Warn("can't read a job's playbook", "error", err.Error())
	}
	if hash == "" {
		f := j.LastFire
		if f != nil && f.Error != nil && f.Error.Code == "playbook_changed" && f.At.After(j.UpdatedAt) {
			return &playbookChange{}
		}
		return nil
	}
	if hash == j.Playbook.ContentHash {
		return nil
	}
	c := &playbookChange{version: version, hash: hash, known: true}
	if !v.perms.canInProject("playbook_runs.read") {
		return c
	}
	approved := func(list []apiRun) (string, bool) {
		i := slices.IndexFunc(list, func(r apiRun) bool { return r.Playbook.ContentHash == j.Playbook.ContentHash })
		if i < 0 {
			return "", false
		}
		return list[i].ID, true
	}
	id, found := approved(runs)
	if !found {
		f := runFilter{}
		switch ref.kind {
		case jobKindProject:
			f.playbookID = ref.id
		case jobKindPlatform:
			f.platformPlaybookID = ref.id
		case jobKindBuiltin:
			f.builtinKey = ref.id
		}
		if page, err := v.api.runs(proj.ID, f); err == nil {
			id, found = approved(page.Items)
		}
	}
	if !found {
		return c
	}
	run, err := v.api.run(proj.ID, id)
	if err != nil {
		s.log.Warn("can't read the run of a job's approved playbook", "error", err.Error())
		return c
	}
	c.diff, c.approvedRun = lineDiff(run.PlaybookContent, content), proj.runPath(id)
	return c
}

// renderJob renders jv, a job's page, with status: a live page while Edit
// job's drawer is open, whose region of the schedule's next times follows
// the fields.
func (s *server) renderJob(w http.ResponseWriter, r *http.Request, v *viewer, status int, jv jobView) {
	title := jv.job.Name
	if jv.drawer != nil {
		title = "Edit " + jv.job.Name
	}
	p := s.newPage(r, v, title)
	p.path = jv.path()
	p.live = jv.drawer != nil
	if jv.drawer != nil {
		p.path = jv.editPath()
	}
	s.render(w, r, status, jobPage(p, jv))
}

// showJob serves GET /projects/{id}/jobs/{job_id}: the job, its next runs,
// how it last fired and its runs, with Run now, Edit, Pause or Resume and
// Delete for those who may.
func (s *server) showJob(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if !v.perms.canInProject("jobs.read") {
		s.notAllowed(w, r, v, jobsNotAllowed)
		return
	}
	j, ok := s.loadJob(w, r, v, proj)
	if !ok {
		return
	}
	s.renderJob(w, r, v, http.StatusOK, s.newJobView(r, v, proj, j))
}

// newEditDrawer returns Edit job's drawer of jv's job, with f.
func newEditDrawer(jv jobView, f jobForm) *jobDrawer {
	d := &jobDrawer{project: jv.project, title: "Edit job", jobName: jv.job.Name, closePath: jv.path(), form: f,
		change: jv.change, playbookPath: jv.playbookPath}
	if !jv.owned() {
		d.takeover = jv.people.owner(jv.job.apiJob)
	}
	return d
}

// editJob serves GET /projects/{id}/jobs/{job_id}/edit: Edit job's drawer,
// over the job's page, filled with the job.
func (s *server) editJob(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if !canChangeJobs(v) || !v.perms.canInProject("jobs.read") {
		s.notAllowed(w, r, v, manageJobNotAllowed)
		return
	}
	j, ok := s.loadJob(w, r, v, proj)
	if !ok {
		return
	}
	jv := s.newJobView(r, v, proj, j)
	form := formValuesOf(j)
	form.Set("playbook_name", j.Playbook.Name)
	f, err := s.newJobForm(v, proj, jv.editPath(), s.loadPlaybookChoices(v, proj), form, false)
	if err != nil {
		s.failPage(w, r, v, err)
		return
	}
	f.editing = true
	jv.drawer = newEditDrawer(jv, f)
	s.renderJob(w, r, v, http.StatusOK, jv)
}

// updateJob serves POST /projects/{id}/jobs/{job_id}/edit: it changes the
// job, which takes it over, and approves its playbook as it is now when the
// form's Approve is checked, or it names another playbook, and sends the
// browser to its page. Fill in schedule and Show next times
// answer the form again, saving nothing. Should the post fail, the form
// answers again, with what was posted, and what the API refused.
func (s *server) updateJob(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	form, ok := readForm(w, r)
	if !ok {
		return
	}
	form = lineFeedsOf(form, "description", "extra_vars")
	if !canChangeJobs(v) || !v.perms.canInProject("jobs.read") {
		s.notAllowed(w, r, v, manageJobNotAllowed)
		return
	}
	j, ok := s.loadJob(w, r, v, proj)
	if !ok {
		return
	}
	jv := s.newJobView(r, v, proj, j)
	form.Set("playbook_name", j.Playbook.Name)
	f, err := s.newJobForm(v, proj, jv.editPath(), s.loadPlaybookChoices(v, proj), form, true)
	if err != nil {
		s.failPage(w, r, v, err)
		return
	}
	f.editing = true
	if status, done := s.fillOrPreview(v, proj, form, &f); done {
		jv.drawer = newEditDrawer(jv, f)
		s.renderJob(w, r, v, status, jv)
		return
	}
	status := http.StatusUnprocessableEntity
	in, valid := f.patch(form, j)
	if valid {
		saved, err := v.api.updateJob(proj.ID, j.ID, in)
		switch {
		case err == nil:
			var said []string
			if !jv.owned() {
				said = append(said, "It runs as you from now on.")
			}
			switch {
			case saved.Playbook.ContentHash != j.Playbook.ContentHash:
				said = append(said, "Its playbook is approved as it is now.")
			case jv.change != nil:
				said = append(said, "Its playbook's change isn't approved: its fires are refused until someone approves it.")
			}
			flash := alert{kind: noticeSuccess, title: "Job saved.", message: strings.Join(said, " ")}
			s.setFlash(w, flash)
			http.Redirect(w, r, jv.path(), http.StatusSeeOther) //nolint:gosec // G710: projectPath and jobPath escape the IDs, so the path stays below /projects/ on this site.
			return
		case isUnauthenticated(err):
			s.toSignIn(w, r, true)
			return
		case hasCode(err, "job_not_found"), hasCode(err, "project_not_found"):
			s.failPage(w, r, v, err)
			return
		}
		status = s.jobFailed(w, r, v, proj, err, "Job not saved.", &f)
	} else {
		f.notice = &alert{kind: noticeError, title: "Job not saved.", message: fixBelow(f.fieldErrors())}
	}
	jv.drawer = newEditDrawer(jv, f)
	s.renderJob(w, r, v, status, jv)
}

// jobActionFailed renders the job's page, for v in proj, with what the
// post of an action, titled title, failed with, err: the start's refusal,
// with the run in progress, the missing variables or the servers that keep
// it from starting, or the API's error, with its code. key is Run now's
// idempotency key, which the page posts again.
func (s *server) jobActionFailed(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject, err error, title, key string) {
	j, ok := s.loadJob(w, r, v, proj)
	if !ok {
		return
	}
	jv := s.newJobView(r, v, proj, j)
	if key != "" {
		jv.runKey = key
	}
	e, _ := asAPIError(err)
	status := statusOf(err)
	switch {
	case hasCode(err, "run_in_progress"):
		for _, p := range e.fields {
			if p.Location == "run_id" {
				jv.failure.active = proj.runPath(p.Message)
			}
		}
		jv.failed = &alert{kind: noticeWarning, title: title,
			message: "This playbook has a run queued or running: wait for it to finish, or cancel it.", code: e.code}
	case hasCode(err, "variables_missing"), hasCode(err, "host_key_pending"), hasCode(err, "server_named_localhost"):
		f := &jv.failure
		status = s.startFailed(w, r, v, proj, err, f)
		jv.failed, f.notice = f.notice, nil
		jv.failed.title, jv.failed.code = title, e.code
	case e != nil && e.status < 500 && e.status != http.StatusTooManyRequests:
		jv.failed = &alert{kind: noticeError, title: title, message: sentence(e.detail), code: e.code}
		switch e.code {
		case "job_changed":
			jv.failed.kind = noticeWarning
			jv.failed.message = "Someone changed the job meanwhile: here it is as it is now. Try again, if you still mean to."
		case "playbook_changed":
			jv.failed.kind = noticeWarning
			jv.failed.message = "Its playbook changed since it was approved, or since this page showed it: review what changed now, below, and approve that."
		}
	default:
		var a alert
		a, status = s.failure(r, err)
		a.title = title
		jv.failed = &a
		passRetryAfter(w, err)
	}
	s.renderJob(w, r, v, status, jv)
}

// pauseJob serves POST /projects/{id}/jobs/{job_id}/pause: it pauses the
// job, which doesn't take it over, and sends the browser back to its page.
func (s *server) pauseJob(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if _, ok := readForm(w, r); !ok {
		return
	}
	if !v.perms.canInProject("jobs.manage") {
		s.notAllowed(w, r, v, pauseJobNotAllowed)
		return
	}
	id := r.PathValue("job_id")
	_, err := v.api.jobAction(proj.ID, id, "pause")
	switch {
	case err == nil:
		s.setFlash(w, alert{kind: noticeSuccess, title: "Job paused.", message: "It fires no more until it's resumed."})
	case isUnauthenticated(err):
		s.toSignIn(w, r, true)
		return
	case refused(err):
		s.failPage(w, r, v, err)
		return
	default:
		s.jobActionFailed(w, r, v, proj, err, "Job not paused.", "")
		return
	}
	http.Redirect(w, r, proj.jobPath(id), http.StatusSeeOther) //nolint:gosec // G710: projectPath and jobPath escape the IDs, so the path stays below /projects/ on this site.
}

// resumeJob serves POST /projects/{id}/jobs/{job_id}/resume: it resumes
// the job, which takes it over, approving the content of its playbook that
// the page showed when the form names its hash (#231), and sends the
// browser back to its page.
func (s *server) resumeJob(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	form, ok := readForm(w, r)
	if !ok {
		return
	}
	if !canChangeJobs(v) {
		s.notAllowed(w, r, v, manageJobNotAllowed)
		return
	}
	id := r.PathValue("job_id")
	approve := form.Get("approve_content_hash")
	j, err := v.api.resumeJob(proj.ID, id, approve)
	switch {
	case err == nil:
		flash := alert{kind: noticeSuccess, title: "Job resumed.", message: "It runs as you from now on."}
		if approve != "" {
			flash.title, flash.message = "Playbook approved.", "It runs as you from now on, with its playbook as it is now."
		}
		if j.NextRunAt != nil {
			flash.message = strings.TrimSuffix(flash.message, ".") + ", next at " + fullTime(*j.NextRunAt) + "."
		}
		s.setFlash(w, flash)
	case isUnauthenticated(err):
		s.toSignIn(w, r, true)
		return
	case refused(err) && !hasCode(err, "playbook_not_found") && !hasCode(err, "builtin_playbook_not_found"):
		s.failPage(w, r, v, err)
		return
	default:
		s.jobActionFailed(w, r, v, proj, err, "Job not resumed.", "")
		return
	}
	http.Redirect(w, r, proj.jobPath(id), http.StatusSeeOther) //nolint:gosec // G710: projectPath and jobPath escape the IDs, so the path stays below /projects/ on this site.
}

// runJobNow serves POST /projects/{id}/jobs/{job_id}/run: it starts the
// job's run now, as the viewer, once, with the form's idempotency key, and
// sends the browser to the run's page, which follows it live.
func (s *server) runJobNow(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	form, ok := readForm(w, r)
	if !ok {
		return
	}
	if !v.perms.canInProject("playbook_runs.execute") {
		s.notAllowed(w, r, v, runJobNotAllowed)
		return
	}
	key := cmp.Or(form.Get("idempotency_key"), newIdempotencyKey())
	run, err := v.api.runJob(proj.ID, r.PathValue("job_id"), key)
	switch {
	case err == nil:
		s.setFlash(w, alert{kind: noticeSuccess, title: "Run started.", message: modeLabel(run.Mode) + " of " + run.Playbook.Name + ", as you."})
		http.Redirect(w, r, proj.runPath(run.ID), http.StatusSeeOther) //nolint:gosec // G710: projectPath and runPath escape the IDs, so the path stays below /projects/ on this site.
	case isUnauthenticated(err):
		s.toSignIn(w, r, true)
	case refused(err) && !hasCode(err, "playbook_not_found") && !hasCode(err, "builtin_playbook_not_found"):
		s.failPage(w, r, v, err)
	default:
		s.jobActionFailed(w, r, v, proj, err, "Run not started.", key)
	}
}

// deleteJobView is the form that deletes a job, and what its post failed
// with.
type deleteJobView struct {
	project apiProject
	job     apiJobDetail
	failed  *alert
}

// deleteJobForm serves GET /projects/{id}/jobs/{job_id}/delete: the form
// that deletes the job.
func (s *server) deleteJobForm(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if !v.perms.canInProject("jobs.manage") {
		s.notAllowed(w, r, v, deleteJobNotAllowed)
		return
	}
	j, ok := s.loadJob(w, r, v, proj)
	if !ok {
		return
	}
	s.render(w, r, http.StatusOK, deleteJobPage(s.newPage(r, v, "Delete job"), deleteJobView{project: proj, job: j}))
}

// deleteJob serves POST /projects/{id}/jobs/{job_id}/delete: it deletes
// the job, whose runs stay, and sends the browser to the list of jobs.
func (s *server) deleteJob(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if _, ok := readForm(w, r); !ok {
		return
	}
	if !v.perms.canInProject("jobs.manage") {
		s.notAllowed(w, r, v, deleteJobNotAllowed)
		return
	}
	j, ok := s.loadJob(w, r, v, proj)
	if !ok {
		return
	}
	err := v.api.deleteJob(proj.ID, j.ID)
	switch {
	case err == nil:
		s.setFlash(w, alert{kind: noticeSuccess, title: "Job deleted.", message: "Its runs stay, as runs of no job."})
		http.Redirect(w, r, proj.jobsPath(), http.StatusSeeOther) //nolint:gosec // G710: projectPath escapes the ID, so the path stays below /projects/ on this site.
		return
	case isUnauthenticated(err):
		s.toSignIn(w, r, true)
		return
	case refused(err):
		s.failPage(w, r, v, err)
		return
	}
	dv := deleteJobView{project: proj, job: j}
	var status int
	dv.failed, status = s.formFailed(w, r, err, "Job not deleted.")
	s.render(w, r, status, deleteJobPage(s.newPage(r, v, "Delete job"), dv))
}

// playbookJobsView is the jobs of a playbook, on its page: their list,
// for those who may read jobs, and Schedule…, which opens New job with the
// playbook filled in, for those who may create one.
type playbookJobsView struct {
	project apiProject
	// jobs are the playbook's jobs, or nil when the viewer may not read
	// them.
	jobs []apiJob
	// list is the list of the playbook's jobs, and schedule New job with
	// the playbook filled in, or "" for a viewer who may not create one.
	list, schedule string
}

// playbookJobs returns the jobs of the playbook ref in proj, as v sees
// them, or nil when v may neither read jobs nor create one. Should the
// list fail, the page does without it.
func (s *server) playbookJobs(v *viewer, proj apiProject, ref playbookRef) *playbookJobsView {
	canRead := v.perms.canInProject("jobs.read")
	if !canRead {
		return nil
	}
	jv := &playbookJobsView{project: proj, list: proj.jobsOf(ref)}
	if canChangeJobs(v) {
		jv.schedule = proj.scheduleOf(ref)
	}
	list, err := v.api.jobs(proj.ID, jobFilter{playbook: ref}.apiQuery())
	if err != nil {
		s.log.Warn("can't list a playbook's jobs", "error", err.Error())
	}
	jv.jobs = list
	return jv
}

// hasJobsNotice returns the notice of a 409 playbook_has_jobs, titled
// title, with the API's detail and code, or false for another error.
func hasJobsNotice(err error, title string) (*alert, bool) {
	e, ok := asAPIError(err)
	if !ok || e.code != "playbook_has_jobs" {
		return nil, false
	}
	return &alert{kind: noticeError, title: title, message: sentence(e.detail) + " The jobs are below.", code: e.code}, true
}

// jobLink is a job that a page names, with its page, or "" for one whose
// project the page doesn't know.
type jobLink struct {
	name, path string
}

// hasJobsList returns the jobs that a 409 playbook_has_jobs names, each
// with its page in proj, should the page know proj, and its name, as the
// API's details have them: job.<id>, with the job's name, and, for a
// platform playbook, its project's.
func hasJobsList(err error, proj *apiProject) []jobLink {
	e, ok := asAPIError(err)
	if !ok || e.code != "playbook_has_jobs" {
		return nil
	}
	var jobs []jobLink
	for _, p := range e.fields {
		id, ok := strings.CutPrefix(p.Location, "job.")
		if !ok {
			continue
		}
		j := jobLink{name: p.Message}
		if proj != nil {
			j.path = proj.jobPath(id)
		}
		jobs = append(jobs, j)
	}
	return jobs
}
