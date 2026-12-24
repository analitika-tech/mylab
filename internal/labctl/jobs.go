package labctl

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"strings"
	"time"

	"github.com/analitika-tech/myLab/internal/labctl/client"
	"github.com/analitika-tech/myLab/internal/platform/linediff"
)

// The columns of the jobs (RUN-10): of their list, and of one of them.
var (
	jobCols = cols("NAME name, PLAYBOOK playbook.name, KIND playbook.kind, SCHEDULE schedule, TIME_ZONE time_zone, " +
		"NEXT_RUN next_run_at, LAST_OUTCOME last_fire.outcome, PAUSED paused")
	jobInfo = cols("Name name, ID id, Description description, Playbook playbook.name, Kind playbook.kind, " +
		"Approved_version playbook.version, Approved_content playbook.content_hash, " +
		"Schedule schedule, Time_zone time_zone, Paused paused, Paused_because paused_reason, Next_run next_run_at, " +
		"Next_runs next_runs, Last_fire last_fire.at, Last_outcome last_fire.outcome, Last_run last_fire.run_id, " +
		"Last_error last_fire.error.code, Error_message last_fire.error.message, Owner owner.email, Mode mode, " +
		"Servers server_ids, Extra_vars extra_var_keys, Timeout_(s) timeout_seconds, Created created_at, Updated updated_at")
	previewCols = cols("TIME times")
)

func jobCommands() *command {
	job := []arg{{"job", "job_id", "job"}}
	return group("job", "Jobs: the project's playbooks on a schedule, which run as their owners",
		spec{name: "list", op: "list-jobs", cols: jobCols}.command(),
		spec{name: "get", op: "get-job", args: job, cols: jobInfo}.command(),
		jobCreateCommand(),
		jobUpdateCommand(),
		spec{name: "delete", op: "delete-job", args: job, done: "Job deleted."}.command(),
		spec{name: "pause", op: "pause-job", args: job, cols: jobInfo, check: "labctl job get"}.command(),
		jobResumeCommand(),
		jobRunCommand(),
		jobPreviewCommand(),
	)
}

// jobFlags are the flags of a job's body that job create and job update
// share, as labctl run's.
type jobFlags struct {
	schedule, timeZone, description, varsFile string
	timeout                                   time.Duration
	servers, vars                             stringList
	check, platform, builtin                  bool
}

func (j *jobFlags) define(fs *flag.FlagSet) {
	fs.StringVar(&j.schedule, "schedule", "", "the `cron` expression, 5 fields such as \"0 2 * * *\", or @hourly, @daily, @weekly, @monthly or @yearly")
	fs.StringVar(&j.timeZone, "time-zone", "", "the IANA time `zone` in which the schedule runs, such as Europe/Sarajevo; UTC without it")
	fs.StringVar(&j.description, "description", "", "what it does, for people, in Markdown")
	fs.BoolVar(&j.platform, "platform", false, "the playbook is the platform's with this name")
	fs.BoolVar(&j.builtin, "builtin", false, "the playbook is the built-in one with this key")
	fs.BoolVar(&j.check, "check", false, "each run is a dry run, with --check --diff, which still runs code on the master")
	fs.Var(&j.servers, "server", "limit each run to this `server`, by its name or ID (may be given more than once); every server at each run without it")
	fs.Var(&j.vars, "e", "set an extra var, as `name=text` (may be given more than once)")
	fs.StringVar(&j.varsFile, "extra-vars-file", "", "read the extra vars from this `file`, a JSON or YAML mapping, or from stdin for -")
	timeoutFlag(fs, &j.timeout)
}

// body sets in body the fields that the flags give: the playbook, named
// by playbook, when it isn't "".
func (j *jobFlags) body(ctx context.Context, a *app, in call, playbook string, body map[string]any) error {
	if j.platform && j.builtin {
		return usagef("give --platform or --builtin, not both")
	}
	if (j.platform || j.builtin) && playbook == "" {
		return usagef("--platform and --builtin say what --playbook names: give it too")
	}
	if err := setTimeout(body, j.timeout); err != nil {
		return err
	}
	if in.set["schedule"] {
		body["schedule"] = j.schedule
	}
	if in.set["time-zone"] {
		body["time_zone"] = j.timeZone
	}
	if in.set["description"] {
		body["description"] = j.description
	}
	if in.set["check"] {
		body["mode"] = "run"
		if j.check {
			body["mode"] = "check"
		}
	}
	if in.set["e"] || in.set["extra-vars-file"] {
		extra, err := a.extraVars(j.varsFile, j.vars)
		if err != nil {
			return err
		}
		body["extra_vars"] = extra
	}
	switch {
	case playbook == "":
	case j.builtin:
		body["builtin_key"] = playbook
	case j.platform:
		id, err := a.resolve(ctx, "platform-playbook", playbook)
		if err != nil {
			return err
		}
		body["platform_playbook_id"] = id
	default:
		id, err := a.resolve(ctx, "playbook", playbook)
		if _, missing := errors.AsType[*notFoundError](err); missing {
			return fmt.Errorf("%w: for the platform's, add --platform, and for a built-in one --builtin", err)
		}
		if err != nil {
			return err
		}
		body["playbook_id"] = id
	}
	if len(j.servers) > 0 {
		ids := make([]string, len(j.servers))
		for i, s := range j.servers {
			id, err := a.resolve(ctx, "server", s)
			if err != nil {
				return err
			}
			ids[i] = id
		}
		body["server_ids"] = ids
	}
	return nil
}

func jobCreateCommand() *command {
	var (
		j      jobFlags
		paused bool
	)
	return &command{
		name: "create", args: "<name> <playbook>", nargs: 2, summary: "Create a job: a playbook on a schedule",
		ops: []string{"create-job"},
		doc: `A job starts the run that labctl run would start, with the same flags, at
the times of its schedule, in its time zone, as you: you're its owner, and its
runs use your permissions as they are then. The playbook is the project's, or
the platform's with --platform, or a built-in one, by its key, with --builtin.
The start's checks run at once, so a broken job fails now. A secret doesn't
belong in an extra var: keep it in a variable, and reference it as
{{ mylab_vars.NAME }}.`,
		flags: func(fs *flag.FlagSet) {
			j.define(fs)
			fs.BoolVar(&paused, "paused", false, "create it paused: it fires once it's resumed")
		},
		run: func(ctx context.Context, a *app, in call) error {
			if !in.set["schedule"] {
				return usagef("--schedule is required")
			}
			body := map[string]any{"name": in.args[0]}
			if paused {
				body["paused"] = true
			}
			if err := j.body(ctx, a, in, in.args[1], body); err != nil {
				return err
			}
			res, err := a.do(ctx, "create-job", nil, nil, body, "labctl job list")
			if err != nil {
				return err
			}
			return a.printResource(res.Body, jobInfo, nil)
		},
	}
}

func jobUpdateCommand() *command {
	var (
		j                       jobFlags
		name, playbook, approve string
		allServers              bool
		emptyExtraVars          bool
	)
	return &command{
		name: "update", args: "<job>", nargs: 1, summary: "Change a job, and take it over",
		ops: []string{"update-job"},
		doc: `The flags that you give replace the job's, with the start's checks on its
whole new body, as job create's. You take it over: its runs start as you from
then on. The content of its playbook that was approved stays approved, unless
--playbook names another playbook, which you approve as it is, or --approve
approves the content now, by its SHA-256, after you read what changed: labctl
job resume shows it. A paused job stays paused: labctl job resume resumes it.
-e and --extra-vars-file replace every extra var.`,
		flags: func(fs *flag.FlagSet) {
			j.define(fs)
			fs.StringVar(&name, "name", "", "a new `name`")
			fs.StringVar(&playbook, "playbook", "", "run this `playbook` instead, the project's, or with --platform or --builtin the platform's or a built-in one")
			fs.BoolVar(&allServers, "all-servers", false, "target every server of the project at each run, rather than --server's")
			fs.BoolVar(&emptyExtraVars, "no-extra-vars", false, "remove every extra var")
			fs.StringVar(&approve, "approve", "", "approve the content of the job's playbook as it is now, by its SHA-256 `hash`")
		},
		run: func(ctx context.Context, a *app, in call) error {
			if allServers && len(j.servers) > 0 {
				return usagef("give --server or --all-servers, not both")
			}
			if emptyExtraVars && (in.set["e"] || in.set["extra-vars-file"]) {
				return usagef("give -e, --extra-vars-file or --no-extra-vars, not both")
			}
			id, err := a.resolve(ctx, "job", in.args[0])
			if err != nil {
				return err
			}
			body := map[string]any{}
			if in.set["name"] {
				body["name"] = name
			}
			if allServers {
				body["server_ids"] = []string{}
			}
			if emptyExtraVars {
				body["extra_vars"] = map[string]any{}
			}
			if in.set["approve"] {
				body["approve_content_hash"] = approve
			}
			if err := j.body(ctx, a, in, playbook, body); err != nil {
				return err
			}
			if len(body) == 0 {
				return usagef("nothing to change: give a flag")
			}
			res, err := a.do(ctx, "update-job", map[string]string{"job_id": id}, nil, body, "labctl job get")
			if err != nil {
				return err
			}
			return a.printResource(res.Body, jobInfo, nil)
		},
	}
}

func jobRunCommand() *command {
	var f followFlags
	return &command{
		name: "run", args: "<job>", nargs: 1, summary: "Run a job now, as you",
		ops: []string{"run-job"},
		doc: `It starts the job's run now, as labctl run would, as you rather than the
job's owner, and works while the job is paused. The job's next run stays as it
was.`,
		flags: f.define,
		run: func(ctx context.Context, a *app, in call) error {
			if err := f.check(); err != nil {
				return err
			}
			id, err := a.resolve(ctx, "job", in.args[0])
			if err != nil {
				return err
			}
			fl, done := a.newFollower(runKind, f)
			defer done()
			res, err := a.do(ctx, "run-job", map[string]string{"job_id": id}, nil, nil, "labctl playbook-run list --job "+in.args[0])
			if err != nil {
				return err
			}
			return fl.started(ctx, res.Body, f.follow)
		},
	}
}

func jobPreviewCommand() *command {
	var zone, after string
	return &command{
		name: "schedule-preview", args: "<schedule>", nargs: 1, summary: "Print the next 5 times of a schedule",
		ops: []string{"preview-job-schedule"},
		doc: `The schedule is a cron expression of 5 fields, quoted, such as "0 2 * * 1-5",
or @hourly, @daily, @weekly, @monthly or @yearly. The times are in UTC, from
now, or from --after's time, such as the days around a clock change.`,
		flags: func(fs *flag.FlagSet) {
			fs.StringVar(&zone, "time-zone", "", "the IANA time `zone` in which the schedule runs, such as Europe/Sarajevo; UTC without it")
			fs.StringVar(&after, "after", "", "the times after this RFC 3339 `time`, such as 2026-10-02T00:00:00Z, rather than after now")
		},
		run: func(ctx context.Context, a *app, in call) error {
			q := url.Values{"schedule": {in.args[0]}}
			if zone != "" {
				q.Set("time_zone", zone)
			}
			if after != "" {
				if _, err := time.Parse(time.RFC3339, after); err != nil {
					return usagef("--after takes an RFC 3339 time, such as 2026-10-02T00:00:00Z")
				}
				q.Set("after", after)
			}
			res, err := a.do(ctx, "preview-job-schedule", nil, q, nil, "")
			if err != nil {
				return err
			}
			if done, err := a.printJSON(res.Body); done || err != nil {
				return err
			}
			v, err := decode(res.Body)
			if err != nil {
				return err
			}
			times, _ := lookup(v, "times").([]any)
			items := make([]any, len(times))
			for i, t := range times {
				items[i] = map[string]any{"times": t}
			}
			return a.table(previewCols, items)
		},
	}
}

func jobResumeCommand() *command {
	var approve string
	return &command{
		name: "resume", args: "<job>", nargs: 1, summary: "Resume a job, take it over, and approve its playbook's change",
		ops: []string{"resume-job"},
		doc: `It runs the start's checks on the job as yours, and takes it over: its runs
start as you from then on. A job whose playbook changed since its owner
approved it is refused with playbook_changed at each fire, paused or not, and
resumes only once you approve the playbook's content as it is now, which you
must be able to read. On a terminal, job resume shows what changed and asks;
otherwise, or to answer in advance, --approve names the content that you
approve by its SHA-256, which job resume's question and its refusal show.`,
		flags: func(fs *flag.FlagSet) {
			fs.StringVar(&approve, "approve", "", "approve the content of the job's playbook as it is now, by its SHA-256 `hash`")
		},
		run: func(ctx context.Context, a *app, in call) error {
			id, err := a.resolve(ctx, "job", in.args[0])
			if err != nil {
				return err
			}
			res, err := a.resumeJob(ctx, id, approve)
			if client.HasCode(err, "playbook_changed") && approve == "" {
				if a.Terminal == nil {
					a.notef("The job's playbook changed since its owner approved it: labctl job resume %s on a terminal "+
						"shows what changed, and --approve <hash> approves its content now.", in.args[0])
					return err
				}
				hash, rerr := a.reviewPlaybookChange(ctx, id)
				if rerr != nil {
					return rerr
				}
				res, err = a.resumeJob(ctx, id, hash)
			}
			if err != nil {
				return err
			}
			return a.printResource(res.Body, jobInfo, nil)
		},
	}
}

// resumeJob resumes the job with the ID, approving the content of its
// playbook with the hash, unless it's "".
func (a *app) resumeJob(ctx context.Context, id, hash string) (client.Response, error) {
	var body any
	if hash != "" {
		body = map[string]any{"approve_content_hash": hash}
	}
	return a.do(ctx, "resume-job", map[string]string{"job_id": id}, nil, body, "labctl job get")
}

// jobPlaybook is a job's playbook, as job resume reads it.
type jobPlaybook struct {
	Kind               string `json:"kind"`
	ID                 string `json:"id"`
	PlatformPlaybookID string `json:"platform_playbook_id"`
	BuiltinKey         string `json:"builtin_key"`
	Name               string `json:"name"`
	Version            int64  `json:"version"`
	ContentHash        string `json:"content_hash"`
}

// playbookNow is a playbook as it is now: its content, its hash and its
// version, 0 for a built-in.
type playbookNow struct {
	Content     string `json:"content"`
	ContentHash string `json:"content_hash"`
	Version     int64  `json:"version"`
}

// reviewPlaybookChange shows, on the terminal, how the playbook of the job
// with the ID changed since its owner approved it: the versions and the
// hashes, and the lines that changed, when a run keeps the approved
// content; then asks whether to approve its content now, and returns its
// hash, or an error when the answer isn't yes.
func (a *app) reviewPlaybookChange(ctx context.Context, id string) (string, error) {
	res, err := a.do(ctx, "get-job", map[string]string{"job_id": id}, nil, nil, "")
	if err != nil {
		return "", err
	}
	var job struct {
		Name     string      `json:"name"`
		Playbook jobPlaybook `json:"playbook"`
	}
	if err := res.Decode(&job); err != nil {
		return "", err
	}
	pb := job.Playbook
	switch pb.Kind {
	case "platform":
		res, err = a.do(ctx, "get-platform-playbook", map[string]string{"platform_playbook_id": pb.PlatformPlaybookID}, nil, nil, "")
	case "builtin":
		res, err = a.do(ctx, "get-builtin-playbook", map[string]string{"key": pb.BuiltinKey}, nil, nil, "")
	default:
		res, err = a.do(ctx, "get-playbook", map[string]string{"playbook_id": pb.ID}, nil, nil, "")
	}
	if err != nil {
		return "", err
	}
	var now playbookNow
	if err := res.Decode(&now); err != nil {
		return "", err
	}
	w := a.Stderr
	_, _ = fmt.Fprintf(w, "The playbook %s of the job %s changed since its owner approved it.\n", plain(pb.Name), plain(job.Name))
	_, _ = fmt.Fprintf(w, "  Approved: %s\n  Now:      %s\n", versionAndHash(pb.Version, pb.ContentHash),
		versionAndHash(now.Version, now.ContentHash))
	approved, run := a.approvedContent(ctx, id, pb)
	if run == "" {
		_, _ = fmt.Fprintln(w, "No run keeps the approved content to compare it with: here's the playbook as it is now.")
		for _, line := range linediff.SplitLines(now.Content) {
			_, _ = fmt.Fprintln(w, "  "+plain(line))
		}
	} else {
		_, _ = fmt.Fprintf(w, "--- the approved content, as the run %s keeps it\n+++ the playbook now\n", run)
		printHunks(w, linediff.Hunks(approved, now.Content))
	}
	_, _ = fmt.Fprintf(w, "Approve the content as it is now, %s, and resume the job? [y/N] ", now.ContentHash)
	answer, _ := bufio.NewReader(a.Stdin).ReadString('\n')
	switch strings.ToLower(strings.TrimSpace(answer)) {
	case "y", "yes":
		return now.ContentHash, nil
	}
	return "", errors.New("not approved: the job is as it was")
}

// versionAndHash returns "version 3, content <hash>", or "content <hash>"
// for a built-in's, which has no version.
func versionAndHash(version int64, hash string) string {
	if version == 0 {
		return "content " + hash
	}
	return fmt.Sprintf("version %d, content %s", version, hash)
}

// approvedContent returns the content of the job's playbook that its owner
// approved, as a run of it keeps it, and that run's ID; or "" and "" when no
// run that the caller may read keeps it: the job's runs first, then the
// playbook's.
func (a *app) approvedContent(ctx context.Context, id string, pb jobPlaybook) (content, runID string) {
	filters := []url.Values{{"job_id": {id}}}
	switch pb.Kind {
	case "platform":
		filters = append(filters, url.Values{"platform_playbook_id": {pb.PlatformPlaybookID}})
	case "builtin":
		filters = append(filters, url.Values{"builtin_key": {pb.BuiltinKey}})
	default:
		filters = append(filters, url.Values{"playbook_id": {pb.ID}})
	}
	for _, q := range filters {
		q.Set("limit", "100")
		res, err := a.do(ctx, "list-playbook-runs", nil, q, nil, "")
		if err != nil {
			a.debugf("the runs of the job's playbook: %v", err)
			return "", ""
		}
		var runs struct {
			Items []struct {
				ID       string `json:"id"`
				Playbook struct {
					ContentHash string `json:"content_hash"`
				} `json:"playbook"`
			} `json:"items"`
		}
		if err := res.Decode(&runs); err != nil {
			return "", ""
		}
		for _, r := range runs.Items {
			if r.Playbook.ContentHash != pb.ContentHash {
				continue
			}
			res, err := a.do(ctx, "get-playbook-run", map[string]string{"run_id": r.ID}, nil, nil, "")
			var run struct {
				PlaybookContent string `json:"playbook_content"`
			}
			if err != nil || res.Decode(&run) != nil {
				return "", ""
			}
			return run.PlaybookContent, r.ID
		}
	}
	return "", ""
}

// printHunks prints a diff's hunks, as a unified diff does: each with the
// lines that it spans, then its lines, unchanged, removed (-) or added (+).
func printHunks(w io.Writer, hunks []linediff.Hunk) {
	if len(hunks) == 0 {
		_, _ = fmt.Fprintln(w, "Their lines are the same: only their line endings or the file's end differ.")
	}
	for _, h := range hunks {
		first, last := h.Span()
		_, _ = fmt.Fprintf(w, "@@ lines %d to %d @@\n", first, last)
		for _, l := range h.Lines {
			_, _ = fmt.Fprintln(w, string(l.Kind)+plain(l.Text))
		}
	}
}
