package web

import (
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/robfig/cron/v3"
)

// fakeJob is a job of a fakeProject (RUN-10): a saved run with a schedule,
// whose extra vars the fake keeps as their JSON.
type fakeJob struct {
	id, name, description string
	// kind is project, platform or builtin, and ref the playbook's ID, or
	// the built-in's key; version and hash are what the owner approved.
	kind, ref    string
	playbookName string
	version      int64
	hash         string
	serverIDs    []string
	mode         string
	extraVars    string
	timeout      int64
	schedule     string
	zone         string
	pausedAt     *time.Time
	pausedBy     string
	pausedReason string
	nextRunAt    *time.Time
	// lastFire is how it last fired, as the API shows it, or nil.
	lastFire  map[string]any
	ownerID   string
	ownerMail string
	created   time.Time
	updated   time.Time
}

// fakeNow is the fake's time for the schedules' next times, so that the
// tests know them.
var fakeNow = utcTime(2026, time.December, 21, 12, 0)

// fakeCron parses the fake's schedules as the master does: 5 fields, or a
// descriptor.
var fakeCron = cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow | cron.Descriptor)

// fakeJobName is a job's name: a DNS label.
var fakeJobName = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// fakeNextTimes returns the next 5 times of schedule in zone after fakeNow,
// in UTC, or the problem of a 422, which it writes to w.
func fakeNextTimes(w http.ResponseWriter, schedule, zone string) ([]time.Time, bool) {
	schedule = strings.TrimSpace(schedule)
	if n := len(strings.Fields(schedule)); !strings.HasPrefix(schedule, "@") && n != 5 {
		writeProblem(w, http.StatusUnprocessableEntity, "schedule_invalid", "the schedule isn't a cron expression of 5 fields",
			fieldProblem{Location: "body.schedule", Message: "has " + strconv.Itoa(n) + " fields: give 5, minute, hour, day of the month, month and day of the week, without seconds"})
		return nil, false
	}
	sched, err := fakeCron.Parse(schedule)
	if err != nil {
		writeProblem(w, http.StatusUnprocessableEntity, "schedule_invalid", "the schedule isn't a cron expression of 5 fields",
			fieldProblem{Location: "body.schedule", Message: err.Error()})
		return nil, false
	}
	if zone == "" {
		zone = "UTC"
	}
	loc, err := time.LoadLocation(zone)
	if err != nil || zone == "Local" {
		writeProblem(w, http.StatusUnprocessableEntity, "time_zone_invalid", "the time zone isn't an IANA time zone",
			fieldProblem{Location: "body.time_zone", Message: "isn't an IANA time zone: " + zone})
		return nil, false
	}
	times := make([]time.Time, 0, 5)
	t := fakeNow.In(loc)
	for range 5 {
		t = sched.Next(t)
		times = append(times, t.UTC())
	}
	return times, true
}

// json returns j as the API shows it: in a list, with its extra vars'
// keys alone, or, if detail, with its next runs, and its extra vars'
// values, if values.
func (j *fakeJob) json(detail, values bool) map[string]any {
	pb := map[string]any{"kind": j.kind, "id": nil, "platform_playbook_id": nil, "builtin_key": nil,
		"name": j.playbookName, "version": nil, "content_hash": j.hash}
	switch j.kind {
	case jobKindProject:
		pb["id"], pb["version"] = j.ref, j.version
	case jobKindPlatform:
		pb["platform_playbook_id"], pb["version"] = j.ref, j.version
	default:
		pb["builtin_key"] = j.ref
	}
	keys := []string{}
	var vars map[string]any
	if j.extraVars != "" {
		_ = json.Unmarshal([]byte(j.extraVars), &vars)
		for k := range vars {
			keys = append(keys, k)
		}
		slices.Sort(keys)
	}
	var timeout any
	if j.timeout != 0 {
		timeout = j.timeout
	}
	str := func(s string) any {
		if s == "" {
			return nil
		}
		return s
	}
	out := map[string]any{
		"id": j.id, "name": j.name, "description": j.description, "playbook": pb, "server_ids": nonNilStrings(j.serverIDs),
		"mode": j.mode, "extra_var_keys": keys, "timeout_seconds": timeout, "schedule": j.schedule, "time_zone": j.zone,
		"paused": j.pausedAt != nil, "paused_at": j.pausedAt, "paused_by": str(j.pausedBy), "paused_reason": str(j.pausedReason),
		"next_run_at": j.nextRunAt, "last_fire": j.lastFire,
		"owner":      map[string]any{"id": j.ownerID, "email": j.ownerMail},
		"created_at": j.created, "created_by": j.ownerID, "updated_at": j.updated, "updated_by": j.ownerID,
	}
	if !detail {
		return out
	}
	out["next_runs"] = []time.Time{}
	if j.pausedAt == nil {
		w := &discardWriter{header: http.Header{}}
		if times, ok := fakeNextTimes(w, j.schedule, j.zone); ok {
			out["next_runs"] = times
		}
	}
	if values {
		out["extra_vars"] = json.RawMessage(cmpOr(j.extraVars, "{}"))
	}
	return out
}

// playbookName is the job's playbook's name, which json sets as the API
// does: its name now.
func (j *fakeJob) setName(f *fakeAPI, p *fakeProject) {
	switch j.kind {
	case jobKindProject:
		if i := slices.IndexFunc(p.playbooks, func(pb *fakePlaybook) bool { return pb.id == j.ref }); i >= 0 {
			j.playbookName = p.playbooks[i].name
		}
	case jobKindPlatform:
		if i := slices.IndexFunc(f.platform.playbooks, func(pb *fakePlaybook) bool { return pb.id == j.ref }); i >= 0 {
			j.playbookName = f.platform.playbooks[i].name
		}
	default:
		if b, ok := builtinNamed(j.ref); ok {
			j.playbookName = b.name
		}
	}
}

// discardWriter is a ResponseWriter that keeps nothing, for fakeNextTimes'
// problems that nobody answers.
type discardWriter struct{ header http.Header }

func (d *discardWriter) Header() http.Header         { return d.header }
func (d *discardWriter) Write(b []byte) (int, error) { return len(b), nil }
func (d *discardWriter) WriteHeader(int)             {}

func nonNilStrings(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func cmpOr(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

// fakeJobOptions are the settings of a job that a test adds.
type fakeJobOptions struct {
	kind, ref        string
	schedule, zone   string
	mode             string
	extraVars        string
	serverIDs        []string
	owner            string
	pausedBy, reason string
	timeout          int64
	lastFire         map[string]any
	approvedHash     string
	approvedVersion  int64
	description      string
	updated          time.Time
}

// addJob adds to p a job named name, of the playbook pb, which o
// describes, owned by o.owner, or the fake's admin, and returns it.
func (f *fakeAPI) addJob(p *fakeProject, name string, pb *fakePlaybook, o fakeJobOptions) *fakeJob {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.nextID++
	j := &fakeJob{
		id: fmt.Sprintf("job-%04d", f.nextID), name: name, description: o.description, kind: cmpOr(o.kind, jobKindProject),
		ref: o.ref, mode: cmpOr(o.mode, modeRun), extraVars: o.extraVars, serverIDs: o.serverIDs, timeout: o.timeout,
		schedule: cmpOr(o.schedule, "0 2 * * *"), zone: cmpOr(o.zone, "UTC"), lastFire: o.lastFire,
		ownerMail: cmpOr(o.owner, adminEmail), created: fakeCreated, updated: fakeCreated,
	}
	if !o.updated.IsZero() {
		j.updated = o.updated
	}
	j.ownerID = fakeUserID(j.ownerMail)
	if pb != nil {
		j.ref, j.version, j.hash = pb.id, pb.version, hashOf(pb.content)
	}
	if j.kind == jobKindBuiltin {
		b, _ := builtinNamed(j.ref)
		j.hash = hashOf(b.content)
	}
	if o.approvedHash != "" {
		j.hash, j.version = o.approvedHash, o.approvedVersion
	}
	if o.reason != "" {
		at := fakeCreated.Add(time.Hour)
		j.pausedAt, j.pausedReason = &at, o.reason
		if o.reason == pausedByUser {
			j.pausedBy = fakeUserID(cmpOr(o.pausedBy, j.ownerMail))
		}
	} else {
		times, _ := fakeNextTimes(&discardWriter{header: http.Header{}}, j.schedule, j.zone)
		j.nextRunAt = &times[0]
	}
	j.setName(f, p)
	p.jobs = append(p.jobs, j)
	return j
}

// fakeJobRequest is the body of the jobs' create and change, whose fields
// are each nil when they're missing.
type fakeJobRequest struct {
	Name               *string          `json:"name"`
	Description        *string          `json:"description"`
	PlaybookID         *string          `json:"playbook_id"`
	PlatformPlaybookID *string          `json:"platform_playbook_id"`
	BuiltinKey         *string          `json:"builtin_key"`
	ServerIDs          *[]string        `json:"server_ids"`
	Mode               *string          `json:"mode"`
	ExtraVars          *json.RawMessage `json:"extra_vars"`
	TimeoutSeconds     *int64           `json:"timeout_seconds"`
	Schedule           *string          `json:"schedule"`
	TimeZone           *string          `json:"time_zone"`
	// ApproveContentHash approves the playbook's content now, by its hash,
	// in a change and a resume (#231).
	ApproveContentHash string `json:"approve_content_hash"`
}

// approveLocked checks the approval of the content of the playbook of kind,
// now hash, version, by the user with email, in p, as the API does (#231):
// a project's playbook needs playbooks.read, and approve, when it isn't "",
// must be its hash now, or the API's 409 playbook_changed. It reports
// whether the approval stands, or else wrote the API's problem.
func (f *fakeAPI) approveLocked(w http.ResponseWriter, email string, p *fakeProject, kind, hash, approve string, version int64) bool {
	if kind == jobKindProject && !slices.Contains(f.projectPermissionsLocked(email, p), "playbooks.read") {
		writePermissionDenied(w, "playbooks.read")
		return false
	}
	now := hash
	if version > 0 {
		now += ", version " + strconv.FormatInt(version, 10)
	}
	switch approve {
	case hash:
		return true
	case "":
		writeProblem(w, http.StatusConflict, "playbook_changed", "the job's playbook changed since its owner approved it: "+
			"review the change, then approve its content as it is now by its SHA-256, with approve_content_hash",
			fieldProblem{Location: "body.approve_content_hash", Message: "is missing: the playbook's content is " + now})
	default:
		writeProblem(w, http.StatusConflict, "playbook_changed", "approve_content_hash isn't the hash of the playbook's "+
			"content now: it changed since you read it, so review it again, and approve it as it is now",
			fieldProblem{Location: "body.approve_content_hash", Message: "isn't the playbook's content now, which is " + now})
	}
	return false
}

// serveJobs answers the operations of the jobs of the project with
// projectID, of the user with email, below /projects/{id}/jobs, as the API
// does: the list, its filters, and a creation; the schedule's preview; a
// job, its change and its deletion; and its pause, resume and Run now. It
// checks first that the user sees the project, then the operation's
// permissions, then that the job exists.
func (f *fakeAPI) serveJobs(w http.ResponseWriter, r *http.Request, email, projectID, rest string, body []byte) {
	id, action, _ := strings.Cut(rest, "/")
	var need []string
	switch {
	case rest == "" && r.Method == http.MethodGet, rest == "schedule-preview" && r.Method == http.MethodGet:
		need = []string{"jobs.read"}
	case rest == "" && r.Method == http.MethodPost, action == "" && r.Method == http.MethodPatch,
		action == "resume" && r.Method == http.MethodPost:
		need = []string{"jobs.manage", "playbook_runs.execute"}
	case action == "" && r.Method == http.MethodGet:
		need = []string{"jobs.read"}
	case action == "" && r.Method == http.MethodDelete, action == "pause" && r.Method == http.MethodPost:
		need = []string{"jobs.manage"}
	case action == "run" && r.Method == http.MethodPost:
		need = []string{"playbook_runs.execute"}
	default:
		writeProblem(w, http.StatusMethodNotAllowed, "method_not_allowed", "the method isn't allowed")
		return
	}
	p := f.visibleProjectLocked(email, projectID)
	if p == nil {
		writeProjectNotFound(w)
		return
	}
	perms := f.projectPermissionsLocked(email, p)
	for _, perm := range need {
		if !slices.Contains(perms, perm) {
			writePermissionDenied(w, perm)
			return
		}
	}
	var in fakeJobRequest
	if len(body) > 0 {
		if err := json.Unmarshal(body, &in); err != nil {
			writeProblem(w, http.StatusBadRequest, "invalid_body", "the body isn't JSON")
			return
		}
	}
	switch {
	case rest == "schedule-preview":
		q := r.URL.Query()
		if times, ok := fakeNextTimes(w, q.Get("schedule"), q.Get("time_zone")); ok {
			writeJSON(w, http.StatusOK, map[string]any{"schedule": q.Get("schedule"), "time_zone": cmpOr(q.Get("time_zone"), "UTC"), "times": times})
		}
		return
	case rest == "" && r.Method == http.MethodGet:
		f.listJobs(w, r, p)
		return
	case rest == "":
		j := &fakeJob{mode: modeRun, zone: "UTC", created: fakeNow, updated: fakeNow}
		if f.writeJobChange(w, email, p, j, in, true) {
			p.jobs = append(p.jobs, j)
			writeJSON(w, http.StatusCreated, j.json(true, true))
		}
		return
	}
	i := slices.IndexFunc(p.jobs, func(j *fakeJob) bool { return j.id == id })
	if i < 0 {
		writeProblem(w, http.StatusNotFound, "job_not_found", "the project has no job with the ID")
		return
	}
	j := p.jobs[i]
	j.setName(f, p)
	switch {
	case action == "" && r.Method == http.MethodGet:
		writeJSON(w, http.StatusOK, j.json(true, slices.Contains(perms, "jobs.manage")))
	case action == "" && r.Method == http.MethodPatch:
		if f.writeJobChange(w, email, p, j, in, false) {
			writeJSON(w, http.StatusOK, j.json(true, true))
		}
	case action == "" && r.Method == http.MethodDelete:
		p.jobs = slices.Delete(p.jobs, i, i+1)
		for _, run := range p.runs {
			if run.jobID == j.id {
				run.jobID, run.jobName = "", ""
			}
		}
		w.WriteHeader(http.StatusNoContent)
	case action == "pause":
		now := fakeNow
		j.pausedAt, j.pausedBy, j.pausedReason, j.nextRunAt = &now, fakeUserID(email), pausedByUser, nil
		writeJSON(w, http.StatusOK, j.json(true, true))
	case action == "resume":
		hash, version, ok := f.currentPlaybookLocked(w, p, j.kind, j.ref)
		if !ok {
			return
		}
		// A playbook that changed resumes only with its approval; one that
		// didn't keeps its approval.
		if (in.ApproveContentHash != "" || hash != j.hash) &&
			!f.approveLocked(w, email, p, j.kind, hash, in.ApproveContentHash, version) {
			return
		}
		times, _ := fakeNextTimes(&discardWriter{header: http.Header{}}, j.schedule, j.zone)
		j.pausedAt, j.pausedBy, j.pausedReason, j.nextRunAt = nil, "", "", &times[0]
		j.hash, j.version, j.ownerID, j.ownerMail, j.updated = hash, version, fakeUserID(email), email, fakeNow
		writeJSON(w, http.StatusOK, j.json(true, true))
	default:
		f.runJobLocked(w, r, p, j)
	}
}

// listJobs answers GET /projects/{id}/jobs of p: its jobs, in the order of
// their names, filtered by the query, a page at a time.
func (f *fakeAPI) listJobs(w http.ResponseWriter, r *http.Request, p *fakeProject) {
	q := r.URL.Query()
	list := slices.Clone(p.jobs)
	slices.SortFunc(list, func(a, b *fakeJob) int { return strings.Compare(a.name, b.name) })
	items := []map[string]any{}
	for _, j := range list {
		switch {
		case q.Get("playbook_id") != "" && (j.kind != jobKindProject || j.ref != q.Get("playbook_id")),
			q.Get("platform_playbook_id") != "" && (j.kind != jobKindPlatform || j.ref != q.Get("platform_playbook_id")),
			q.Get("builtin_key") != "" && (j.kind != jobKindBuiltin || j.ref != q.Get("builtin_key")),
			q.Get("paused") == "true" && j.pausedAt == nil, q.Get("paused") == "false" && j.pausedAt != nil:
			continue
		}
		j.setName(f, p)
		items = append(items, j.json(false, false))
	}
	writePageBy(w, r, items, "name")
}

// currentPlaybookLocked returns the content's hash and the version of the
// playbook of kind with ref, as it is now in p, or writes the API's 404.
func (f *fakeAPI) currentPlaybookLocked(w http.ResponseWriter, p *fakeProject, kind, ref string) (hash string, version int64, ok bool) {
	switch kind {
	case jobKindBuiltin:
		b, found := builtinNamed(ref)
		if !found {
			writeProblem(w, http.StatusNotFound, "builtin_playbook_not_found", "the built-in playbook doesn't exist",
				fieldProblem{Location: "body.builtin_key", Message: "isn't a built-in playbook"})
			return "", 0, false
		}
		return hashOf(b.content), 0, true
	case jobKindPlatform:
		p = f.platform
	}
	i := slices.IndexFunc(p.playbooks, func(pb *fakePlaybook) bool { return pb.id == ref })
	if i < 0 {
		writeProblem(w, http.StatusNotFound, "playbook_not_found", "the playbook doesn't exist",
			fieldProblem{Location: "body.playbook_id", Message: "isn't a playbook of the project"})
		return "", 0, false
	}
	return hashOf(p.playbooks[i].content), p.playbooks[i].version, true
}

// writeJobChange applies in to j, a new job if create, as the user with
// email, in the API's order: the fields, the name, the schedule and its
// time zone, the playbook, a built-in's extra permissions, the servers,
// the extra vars and the timeout, the variables that the playbook
// references; then the approval, of a new playbook, or of the content now
// that in names; then the caller becomes its owner. It reports whether it
// changed j, or else wrote the API's problem.
func (f *fakeAPI) writeJobChange(w http.ResponseWriter, email string, p *fakeProject, j *fakeJob, in fakeJobRequest, create bool) bool {
	next := *j
	if in.Name != nil {
		next.name = *in.Name
	}
	if in.Description != nil {
		next.description = *in.Description
	}
	if in.Schedule != nil {
		next.schedule = *in.Schedule
	}
	if in.TimeZone != nil {
		next.zone = cmpOr(*in.TimeZone, "UTC")
	}
	switch {
	case in.PlaybookID != nil:
		next.kind, next.ref = jobKindProject, *in.PlaybookID
	case in.PlatformPlaybookID != nil:
		next.kind, next.ref = jobKindPlatform, *in.PlatformPlaybookID
	case in.BuiltinKey != nil:
		next.kind, next.ref = jobKindBuiltin, *in.BuiltinKey
	}
	if in.Mode != nil {
		next.mode = *in.Mode
	}
	if in.ServerIDs != nil {
		next.serverIDs = *in.ServerIDs
	}
	if in.ExtraVars != nil {
		next.extraVars = string(*in.ExtraVars)
		if next.extraVars == "{}" {
			next.extraVars = ""
		}
	}
	if in.TimeoutSeconds != nil {
		next.timeout = *in.TimeoutSeconds
	}
	if create && (in.Name == nil || in.Schedule == nil) {
		writeProblem(w, http.StatusUnprocessableEntity, "validation_failed", "the request is invalid",
			fieldProblem{Location: "body", Message: "lacks name or schedule"})
		return false
	}
	if !fakeJobName.MatchString(next.name) {
		writeProblem(w, http.StatusUnprocessableEntity, "validation_failed", "the request is invalid",
			fieldProblem{Location: "body.name", Message: "isn't a DNS label: 1 to 63 lowercase letters, digits and hyphens, which start and end with a letter or a digit"})
		return false
	}
	if next.name != j.name && slices.ContainsFunc(p.jobs, func(o *fakeJob) bool { return o.name == next.name }) {
		writeProblem(w, http.StatusConflict, "job_name_taken", "the project has a job with this name",
			fieldProblem{Location: "body.name", Message: "is another job's"})
		return false
	}
	times, ok := fakeNextTimes(w, next.schedule, next.zone)
	if !ok {
		return false
	}
	if next.kind == "" {
		writeProblem(w, http.StatusUnprocessableEntity, "validation_failed", "the request is invalid",
			fieldProblem{Location: "body", Message: "names no playbook: give playbook_id, platform_playbook_id or builtin_key"})
		return false
	}
	hash, version, ok := f.currentPlaybookLocked(w, p, next.kind, next.ref)
	if !ok {
		return false
	}
	content := ""
	if next.kind == jobKindBuiltin {
		b, _ := builtinNamed(next.ref)
		for _, perm := range b.extra {
			if !slices.Contains(f.projectPermissionsLocked(email, p), perm) {
				writePermissionDenied(w, perm)
				return false
			}
		}
		content = b.content
	} else {
		src := p
		if next.kind == jobKindPlatform {
			src = f.platform
		}
		content = src.playbooks[slices.IndexFunc(src.playbooks, func(pb *fakePlaybook) bool { return pb.id == next.ref })].content
	}
	var unknown []fieldProblem
	for k, sid := range next.serverIDs {
		if !slices.ContainsFunc(p.servers, func(s *fakeServer) bool { return s.id == sid }) {
			unknown = append(unknown, fieldProblem{Location: "body.server_ids[" + strconv.Itoa(k) + "]", Message: "isn't a server of the project"})
		}
	}
	if len(unknown) > 0 {
		writeProblem(w, http.StatusUnprocessableEntity, "unknown_servers", "the run targets servers that the project doesn't have", unknown...)
		return false
	}
	if next.extraVars != "" {
		var vars map[string]any
		if json.Unmarshal([]byte(next.extraVars), &vars) != nil {
			writeProblem(w, http.StatusUnprocessableEntity, "validation_failed", "the request is invalid",
				fieldProblem{Location: "body.extra_vars", Message: "isn't a JSON object"})
			return false
		}
		for k := range vars {
			if strings.HasPrefix(k, "mylab_") {
				writeProblem(w, http.StatusUnprocessableEntity, "extra_var_reserved", "the extra vars have reserved keys",
					fieldProblem{Location: "body.extra_vars." + k, Message: "is reserved: mylab_vars and mylab_* are the master's"})
				return false
			}
		}
	}
	if next.timeout != 0 && next.timeout < 60 {
		writeProblem(w, http.StatusUnprocessableEntity, "validation_failed", "the request is invalid",
			fieldProblem{Location: "body.timeout_seconds", Message: "isn't from 60 to 7200 seconds, the master's longest"})
		return false
	}
	var missing []fieldProblem
	for _, name := range validateFake(content).variables() {
		if x, _ := f.variableIn(p, name); x == nil {
			missing = append(missing, fieldProblem{Location: "variables[" + strconv.Itoa(len(missing)) + "].name", Message: name})
		}
	}
	if len(missing) > 0 {
		writeProblem(w, http.StatusUnprocessableEntity, "variables_missing", "neither the project nor the platform has the variables …", missing...)
		return false
	}
	if create || next.kind != j.kind || next.ref != j.ref || in.ApproveContentHash != "" {
		approve := cmpOr(in.ApproveContentHash, hash)
		if !f.approveLocked(w, email, p, next.kind, hash, approve, version) {
			return false
		}
		next.hash, next.version = hash, version
	}
	if create {
		f.nextID++
		next.id = fmt.Sprintf("job-%04d", f.nextID)
	}
	next.ownerID, next.ownerMail, next.updated = fakeUserID(email), email, fakeNow
	if next.pausedAt == nil {
		next.nextRunAt = &times[0]
	}
	*j = next
	j.setName(f, p)
	return true
}

// runJobLocked answers POST …/jobs/{id}/run of j, in p: a run of its
// playbook as it is now, as the caller, which the job's runs list, once
// per Idempotency-Key, unless a run of the same playbook is in flight
// (RUN-09).
func (f *fakeAPI) runJobLocked(w http.ResponseWriter, r *http.Request, p *fakeProject, j *fakeJob) {
	key := r.Header.Get("Idempotency-Key")
	if key == "" {
		writeProblem(w, http.StatusBadRequest, "idempotency_key_required", "the request needs an Idempotency-Key")
		return
	}
	if id, ok := f.idempotent[key]; ok {
		for _, run := range p.runs {
			if run.id == id {
				writeJSON(w, http.StatusAccepted, run.json(false))
				return
			}
		}
	}
	for _, run := range p.runs {
		if run.active() && (run.playbookID == j.ref || run.platformPlaybookID == j.ref || run.builtinKey == j.ref) {
			writeProblem(w, http.StatusConflict, "run_in_progress", "this playbook has a run queued or running in the project",
				fieldProblem{Location: "run_id", Message: run.id})
			return
		}
	}
	f.nextID++
	run := &fakeRun{
		id: fmt.Sprintf("run-%04d", f.nextID), playbookName: j.playbookName, version: j.version, mode: j.mode,
		status: runQueued, serverIDs: nonNilStrings(j.serverIDs), extraVarKeys: []string{}, timeout: 7200, created: time.Now(),
		jobID: j.id, jobName: j.name,
	}
	switch j.kind {
	case jobKindProject:
		run.playbookID = j.ref
	case jobKindPlatform:
		run.platformPlaybookID = j.ref
	default:
		run.builtinKey = j.ref
	}
	p.runs = append(p.runs, run)
	if f.idempotent == nil {
		f.idempotent = map[string]string{}
	}
	f.idempotent[key] = run.id
	writeJSON(w, http.StatusAccepted, run.json(false))
}

// jobsUsingLocked returns the problems of a 409 playbook_has_jobs of the
// jobs of the projects that run the playbook of kind with ref, or nil.
func (f *fakeAPI) jobsUsingLocked(kind, ref string) []fieldProblem {
	var details []fieldProblem
	for _, p := range f.projects {
		for _, j := range p.jobs {
			if j.kind == kind && j.ref == ref {
				msg := j.name
				if kind == jobKindPlatform {
					msg += ", in the project " + p.name
				}
				details = append(details, fieldProblem{Location: "job." + j.id, Message: msg})
			}
		}
	}
	return details
}
