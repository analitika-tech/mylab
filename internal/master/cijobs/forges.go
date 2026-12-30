package cijobs

import (
	"bytes"
	"encoding/json"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/analitika-tech/mylab/internal/master/forge"
)

// adapter reads the deliveries of one forge. It's all that the CI jobs know
// of a forge: another one is another adapter, its headers and its signature
// in package forge, and its name in the migration's CHECK, the API's enum
// and the pages that connect it.
type adapter interface {
	// label is the forge's name, for people.
	label() string
	// defaultURL is the forge's address, or "" for one that people host.
	defaultURL() string
	// read returns what the event's payload says of a job or a run. ok is
	// false for an event that tells of neither, and err is set for one
	// that should and can't be read. What a forge says goes into the
	// update as it is: clean bounds it, and drops what isn't safe.
	read(event string, payload []byte) (u update, ok bool, err error)
}

var adapters = map[string]adapter{forge.GitHub: github{}, forge.Forgejo: forgejo{}}

// update is what a delivery says of a run, and of the run itself or one of
// its jobs. A field that the forge doesn't send is the zero value, which
// changes nothing.
type update struct {
	// runID is the forge's ID of the run, and attempt which attempt of the
	// run this is about, as far as the forge says.
	runID                 string
	attempt               int64
	repository, workflow  string
	branch, event, runURL string
	run                   *runUpdate
	job                   *jobUpdate
}

// runUpdate is the state of the attempt of a run as a whole, which GitHub
// tells of. Without it, the run's is counted from its jobs.
type runUpdate struct {
	status, result string
	endedAt        time.Time
}

// jobUpdate is the state of an attempt of a job.
type jobUpdate struct {
	id string
	// key is what the job keeps over its attempts.
	key            string
	attempt        int64
	name           string
	labels         []string
	runner, url    string
	status, result string
	// timed says that the forge sends the job's times, which are these.
	// Without it, the master takes the times when the deliveries came.
	timed                        bool
	queuedAt, startedAt, endedAt time.Time
	steps                        []Step
}

// The bounds of what's kept, in characters, and of the lists.
const (
	maxText   = 255
	maxEvent  = 64
	maxLink   = 2048
	maxLabel  = 100
	maxLabels = 50
	maxSteps  = 200
	// maxAttempt is more than any forge allows, so that a number out of
	// range doesn't hide every later attempt.
	maxAttempt = 1_000_000
)

// text returns s without unprintable characters, cut to n characters.
func text(s string, n int) string {
	s = strings.TrimSpace(strings.Map(func(r rune) rune {
		if unprintable(r) {
			return ' '
		}
		return r
	}, s))
	if r := []rune(s); len(r) > n {
		s = strings.TrimSpace(string(r[:n-1])) + "…"
	}
	return s
}

// link returns the forge's link, or "" for one that isn't an http or https
// link to the connection's forge.
func link(raw, forgeURL string) string {
	base, err := url.Parse(forgeURL)
	if err != nil {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || len(raw) > maxLink || u.User != nil || u.Opaque != "" || (u.Scheme != "http" && u.Scheme != "https") ||
		!strings.EqualFold(u.Host, base.Host) || strings.ContainsFunc(raw, unprintable) {
		return ""
	}
	// Dots would climb out of the forge's path, below which it's served.
	if p := u.EscapedPath(); strings.Contains(p, "/..") || strings.Contains(strings.ToLower(p), "%2e") ||
		(p != base.EscapedPath() && !strings.HasPrefix(p, base.EscapedPath()+"/")) {
		return ""
	}
	return u.String()
}

// clean bounds what came from the forge, and reports whether what
// identifies the run and the job is there.
func (u *update) clean(forgeURL string) bool {
	u.repository, u.workflow, u.branch = text(u.repository, maxText), text(u.workflow, maxText), text(u.branch, maxText)
	u.event, u.runURL = text(u.event, maxEvent), link(u.runURL, forgeURL)
	if u.runID == "" || u.repository == "" || u.attempt < 1 || u.attempt > maxAttempt {
		return false
	}
	j := u.job
	if j == nil {
		return true
	}
	j.key, j.name, j.runner, j.url = text(j.key, maxText), text(j.name, maxText), text(j.runner, maxText), link(j.url, forgeURL)
	labels := []string{}
	for _, l := range j.labels[:min(len(j.labels), maxLabels)] {
		if l = text(l, maxLabel); l != "" {
			labels = append(labels, l)
		}
	}
	j.labels = labels
	j.steps = j.steps[:min(len(j.steps), maxSteps)]
	for i := range j.steps {
		j.steps[i].Name = text(j.steps[i].Name, maxText)
	}
	return j.id != "" && j.key != "" && j.attempt >= 1 && j.attempt <= maxAttempt
}

// number returns a forge's ID, a positive integer, as a string, or "".
func number(n int64) string {
	if n <= 0 {
		return ""
	}
	return strconv.FormatInt(n, 10)
}

func decode(payload []byte, into any) error {
	return json.NewDecoder(bytes.NewReader(payload)).Decode(into)
}

// github is GitHub's adapter, for the events workflow_job and workflow_run
// (https://docs.github.com/webhooks/webhook-events-and-payloads). A job's
// event doesn't say what started its run, nor when the run as a whole has
// ended, which the run's says: a job that needs others is first told of
// once they have ended, so between them every known job has.
type github struct{}

func (github) label() string      { return "GitHub" }
func (github) defaultURL() string { return "https://github.com" }

type githubPayload struct {
	Job *struct {
		ID           int64      `json:"id"`
		RunID        int64      `json:"run_id"`
		RunAttempt   int64      `json:"run_attempt"`
		WorkflowName string     `json:"workflow_name"`
		HeadBranch   string     `json:"head_branch"`
		HTMLURL      string     `json:"html_url"`
		Status       string     `json:"status"`
		Conclusion   string     `json:"conclusion"`
		CreatedAt    *time.Time `json:"created_at"`
		StartedAt    *time.Time `json:"started_at"`
		CompletedAt  *time.Time `json:"completed_at"`
		Name         string     `json:"name"`
		Labels       []string   `json:"labels"`
		RunnerID     int64      `json:"runner_id"`
		RunnerName   string     `json:"runner_name"`
		Steps        []struct {
			Name        string     `json:"name"`
			Status      string     `json:"status"`
			Conclusion  string     `json:"conclusion"`
			Number      int        `json:"number"`
			StartedAt   *time.Time `json:"started_at"`
			CompletedAt *time.Time `json:"completed_at"`
		} `json:"steps"`
	} `json:"workflow_job"`
	Run *struct {
		ID         int64      `json:"id"`
		Name       string     `json:"name"`
		Path       string     `json:"path"`
		HeadBranch string     `json:"head_branch"`
		Event      string     `json:"event"`
		HTMLURL    string     `json:"html_url"`
		RunAttempt int64      `json:"run_attempt"`
		Status     string     `json:"status"`
		Conclusion string     `json:"conclusion"`
		UpdatedAt  *time.Time `json:"updated_at"`
	} `json:"workflow_run"`
	Repository struct {
		FullName string `json:"full_name"`
		HTMLURL  string `json:"html_url"`
	} `json:"repository"`
}

func (github) read(event string, payload []byte) (update, bool, error) {
	if event != "workflow_job" && event != "workflow_run" {
		return update{}, false, nil
	}
	var p githubPayload
	if err := decode(payload, &p); err != nil {
		return update{}, true, err
	}
	u := update{repository: p.Repository.FullName}
	if event == "workflow_run" {
		if p.Run == nil {
			return u, true, nil
		}
		r := p.Run
		u.runID, u.attempt, u.branch, u.event, u.runURL = number(r.ID), max(r.RunAttempt, 1), r.HeadBranch, r.Event, r.HTMLURL
		// A workflow without a name goes by its file's.
		if u.workflow = r.Name; u.workflow == "" {
			u.workflow = r.Path[strings.LastIndex(r.Path, "/")+1:]
		}
		u.run = &runUpdate{status: githubStatus(r.Status)}
		switch {
		// A run that waits for an approval is completed, with this
		// conclusion, and goes on in the same attempt.
		case u.run.status == Completed && r.Conclusion == "action_required":
			u.run.status = Waiting
		case u.run.status == Completed:
			u.run.result, u.run.endedAt = githubResult(r.Conclusion), at(r.UpdatedAt)
		case u.run.status == Blocked:
			u.run.status = Waiting
		}
		return u, true, nil
	}
	if p.Job == nil {
		return u, true, nil
	}
	j := p.Job
	u.runID, u.attempt, u.workflow, u.branch = number(j.RunID), max(j.RunAttempt, 1), j.WorkflowName, j.HeadBranch
	if p.Repository.HTMLURL != "" && u.runID != "" {
		u.runURL = p.Repository.HTMLURL + "/actions/runs/" + u.runID
	}
	u.job = &jobUpdate{
		id: number(j.ID), key: j.Name, attempt: u.attempt, name: j.Name, labels: j.Labels, url: j.HTMLURL,
		status: githubStatus(j.Status), timed: true, queuedAt: at(j.CreatedAt),
	}
	// A queued job's started_at is when it was queued, and a job that never
	// reached a runner, such as a skipped one, has no runner.
	onRunner := j.RunnerID != 0 && (u.job.status == Running || u.job.status == Completed)
	if onRunner {
		u.job.runner, u.job.startedAt = j.RunnerName, at(j.StartedAt)
	}
	if u.job.status == Completed {
		u.job.result, u.job.endedAt = githubResult(j.Conclusion), at(j.CompletedAt)
	}
	for _, s := range j.Steps {
		step := Step{Number: s.Number, Name: s.Name, Status: githubStatus(s.Status), StartedAt: at(s.StartedAt), EndedAt: at(s.CompletedAt)}
		if step.Status == Completed {
			step.Result = githubResult(s.Conclusion)
		}
		u.job.steps = append(u.job.steps, step)
	}
	return u, true, nil
}

// at returns the time, or the zero one for none.
func at(t *time.Time) time.Time {
	if t == nil {
		return time.Time{}
	}
	return t.UTC()
}

func githubStatus(s string) string {
	switch s {
	case "in_progress":
		return Running
	case "completed":
		return Completed
	case "waiting", "pending":
		// For an environment's approval, or for its concurrency group.
		return Blocked
	}
	return Waiting
}

func githubResult(s string) string {
	switch s {
	case "success":
		return Success
	case "failure", "startup_failure":
		return Failure
	case "cancelled":
		return Cancelled
	case "skipped":
		return Skipped
	case "timed_out":
		return TimedOut
	}
	return Other
}

// forgejo is Forgejo's adapter, for the events workflow_job_<status> of
// version 17 and newer: the payload has the job and its run. The job has
// its attempt, but neither its runner, nor its times, nor its steps; the
// run's own status and times lag behind the job's, so they aren't read. The
// events workflow_run_<status> tell nothing more, and are ignored, as are
// the older action_run_<status>, which have no jobs.
type forgejo struct{}

func (forgejo) label() string      { return "Forgejo" }
func (forgejo) defaultURL() string { return "" }

type forgejoPayload struct {
	Job *struct {
		ID      int64    `json:"id"`
		RunID   int64    `json:"run_id"`
		Attempt int64    `json:"attempt"`
		Name    string   `json:"name"`
		HTMLURL string   `json:"html_url"`
		RunsOn  []string `json:"runs_on"`
		Status  string   `json:"status"`
	} `json:"job"`
	Run *struct {
		WorkflowID string `json:"workflow_id"`
		PrettyRef  string `json:"prettyref"`
		Event      string `json:"event"`
		// TriggerEvent is what the workflow's on names, such as
		// pull_request_target, where Event is the forge's.
		TriggerEvent string `json:"trigger_event"`
		HTMLURL      string `json:"html_url"`
		Repository   struct {
			FullName string `json:"full_name"`
		} `json:"repository"`
	} `json:"run"`
}

func (forgejo) read(event string, payload []byte) (update, bool, error) {
	if !strings.HasPrefix(event, "workflow_job_") {
		return update{}, false, nil
	}
	var p forgejoPayload
	if err := decode(payload, &p); err != nil {
		return update{}, true, err
	}
	if p.Job == nil || p.Run == nil {
		return update{}, true, nil
	}
	started := p.Run.TriggerEvent
	if started == "" {
		started = p.Run.Event
	}
	status, result := forgejoStatus(p.Job.Status)
	if status == "" {
		return update{}, true, nil
	}
	attempt := max(p.Job.Attempt, 1)
	return update{
		runID: number(p.Job.RunID), attempt: attempt, repository: p.Run.Repository.FullName, workflow: p.Run.WorkflowID,
		branch: p.Run.PrettyRef, event: started, runURL: p.Run.HTMLURL,
		job: &jobUpdate{
			id: number(p.Job.ID), key: number(p.Job.ID), attempt: attempt, name: p.Job.Name, labels: p.Job.RunsOn,
			url: p.Job.HTMLURL, status: status, result: result,
		},
	}, true, nil
}

// forgejoStatus returns the status and the result of a job, both "" for a
// status that Forgejo doesn't have.
func forgejoStatus(s string) (status, result string) {
	switch s {
	case "blocked":
		return Blocked, ""
	case "waiting":
		return Waiting, ""
	case "running":
		return Running, ""
	case "success":
		return Completed, Success
	case "failure":
		return Completed, Failure
	case "cancelled":
		return Completed, Cancelled
	case "skipped":
		return Completed, Skipped
	}
	return "", ""
}
