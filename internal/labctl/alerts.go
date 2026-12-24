package labctl

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/analitika-tech/mylab/internal/labctl/api"
	"github.com/analitika-tech/mylab/internal/labctl/client"
)

var (
	alertCols = cols("STATE state, SEVERITY severity, RULE rule, TARGET target.name, SUMMARY summary, " +
		"STARTED started_at, SILENCED silenced, ID id")
	alertInfo = cols("ID id, Rule rule, Severity severity, State state, Summary summary, Value value, " +
		"Project project_id, Target target.type, Target_ID target.id, Target_name target.name, Started started_at, " +
		"Fired fired_at, Resolved resolved_at, Silenced silenced")
	alertHistoryCols = cols("AT at, STATE state, SEVERITY severity, VALUE value, SUMMARY summary")
	alertRuleCols    = cols("NAME name, SOURCE source, FOR_SECONDS for_seconds, SEVERITY severity, CONDITION condition")
	silenceCols      = cols("RULE rule, PROJECT project_id, TARGET target_type, TARGET_ID target_id, SEVERITY severity, " +
		"EXPIRES expires_at, UNTIL_ALERT until_alert_id, COMMENT comment, ID id")
	silenceInfo = cols("ID id, Rule rule, Project project_id, Target target_type, Target_ID target_id, Severity severity, " +
		"Expires expires_at, Until_alert until_alert_id, Comment comment, Created created_at, Updated updated_at")
	viewInfo = cols("Severity severity, Project project_id, Rule rule, Target target_type, Target_ID target_id, " +
		"State state, Silenced silenced, Saved updated_at")
	notifyCols = cols("CHANNEL channel, WEBHOOK webhook_host, RULE rule, PROJECT project_id, TARGET target_type, " +
		"TARGET_ID target_id, MIN_SEVERITY min_severity, ON on, LAST_SENT last_sent_at, LAST_ERROR last_error, ID id")
	notifyInfo = cols("ID id, Channel channel, Webhook webhook_host, Rule rule, Project project_id, Target target_type, " +
		"Target_ID target_id, Min_severity min_severity, On on, Last_sent last_sent_at, Last_error last_error, " +
		"Last_error_at last_error_at, Created created_at")
	notifyTestInfo = cols("Status status, Error error")
	thresholdCols  = cols("RULE rule, ABOVE above, FOR_SECONDS for_seconds, PROJECT project_id, TARGET target_type, " +
		"TARGET_ID target_id, ID id")
	thresholdInfo = cols("ID id, Rule rule, Above above, For_seconds for_seconds, Project project_id, Target target_type, " +
		"Target_ID target_id, Created created_at, Updated updated_at")
	checkCols = cols("NAME name, KIND kind, INTERVAL interval_seconds, FOR for_seconds, SEVERITY severity, " +
		"LAST_OK last_ok, LAST_RUN last_run_at, SUMMARY last_summary, ID id")
	checkInfo = cols("ID id, Name name, Description description, Kind kind, Method method, URL url, " +
		"Expected_status expected_status, Command command, Servers server_ids, All all, No_root no_root, " +
		"Timeout_seconds timeout_seconds, Interval_seconds interval_seconds, For_seconds for_seconds, Severity severity, " +
		"Next_run next_run_at, Last_run last_run_at, Last_OK last_ok, Last_summary last_summary, Created created_at, " +
		"Skipped skipped_at, Skipped_reason skipped_reason")
)

// alertCommands are the alerts' commands (ALR-01).
func alertCommands() *command {
	return group("alert", "Alerts: their list, their changes as they come, and the rules that raise them",
		alertListCommand(),
		spec{name: "get", op: "get-alert", args: []arg{{name: "alert", field: "alert_id"}}, cols: alertInfo,
			print: printAlert}.command(),
		alertWatchCommand(),
		group("rule", "The built-in rules that raise alerts",
			spec{name: "list", op: "list-alert-rules", cols: alertRuleCols}.command()),
		group("silence", "Your own silences, which hide alerts for you alone",
			silenceCreateCommand(),
			spec{name: "list", op: "list-my-alert-silences", cols: silenceCols}.command(),
			spec{name: "get", op: "get-my-alert-silence", args: []arg{{name: "silence", field: "silence_id"}},
				cols: silenceInfo}.command(),
			silenceUpdateCommand(),
			spec{name: "delete", op: "delete-my-alert-silence", args: []arg{{name: "silence", field: "silence_id"}},
				done: "Silence deleted."}.command(),
		),
		group("threshold", "Your own thresholds of the vitals rules, which hide their alerts from you alone until their value is above them",
			thresholdSetCommand(),
			spec{name: "list", op: "list-my-alert-thresholds", cols: thresholdCols}.command(),
			spec{name: "delete", op: "delete-my-alert-threshold", args: []arg{{name: "threshold", field: "threshold_id"}},
				done: "Threshold deleted."}.command(),
		),
		group("notify", "Your own notification rules, which tell you about alerts by email or webhook",
			notifyCreateCommand(),
			spec{name: "list", op: "list-my-alert-notifications", cols: notifyCols}.command(),
			spec{name: "get", op: "get-my-alert-notification", args: []arg{{name: "rule", field: "notification_id"}},
				cols: notifyInfo}.command(),
			spec{name: "delete", op: "delete-my-alert-notification", args: []arg{{name: "rule", field: "notification_id"}},
				done: "Notification rule deleted."}.command(),
			spec{name: "test", op: "test-my-alert-notification", args: []arg{{name: "rule", field: "notification_id"}},
				cols: notifyTestInfo}.command(),
		),
		group("check", "The project's custom checks: URLs and commands whose failure raises custom_check",
			checkCreateCommand(),
			spec{name: "list", op: "list-alert-checks", cols: checkCols}.command(),
			spec{name: "get", op: "get-alert-check", args: []arg{{name: "check", field: "check_id", ref: "check"}},
				cols: checkInfo}.command(),
			checkUpdateCommand(),
			checkRunCommand(),
			spec{name: "delete", op: "delete-alert-check", args: []arg{{name: "check", field: "check_id", ref: "check"}},
				done: "Check deleted."}.command(),
		),
		group("view", "Your saved filters of the alerts, which the web UI's Alerts page restores",
			spec{name: "get", op: "get-my-alert-view", cols: viewInfo}.command(),
			spec{name: "set", op: "set-my-alert-view", cols: viewInfo, doc: "It replaces the filters saved " +
				"before: a filter that isn't given isn't set."}.command(),
		),
	)
}

// expiryFlags are the flags of a silence's expiry.
type expiryFlags struct {
	forDuration time.Duration
	until       string
}

func (f *expiryFlags) define(fs *flag.FlagSet) {
	fs.DurationVar(&f.forDuration, "for", 0, "end it after this `duration`, such as 1h or 8h; without --for and --until, it lasts always")
	fs.StringVar(&f.until, "until", "", "end it at this `time`, in RFC 3339, such as 2026-12-16T09:00:00Z")
}

// expiresAt returns the expiry that the flags give, or "".
func (f *expiryFlags) expiresAt(now time.Time) (string, error) {
	switch {
	case f.forDuration != 0 && f.until != "":
		return "", usagef("give --for or --until, not both")
	case f.forDuration < 0:
		return "", usagef("--for must be more than zero")
	case f.forDuration > 0:
		return now.Add(f.forDuration).UTC().Format(time.RFC3339), nil
	case f.until != "":
		if _, err := time.Parse(time.RFC3339, f.until); err != nil {
			return "", usagef("--until must be an RFC 3339 time, such as 2026-12-16T09:00:00Z")
		}
		return f.until, nil
	}
	return "", nil
}

// silenceCreateCommand creates a silence of the caller's.
func silenceCreateCommand() *command {
	var (
		rule, project, target, severity, alertID, comment string
		untilResolved                                     bool
		expiry                                            expiryFlags
	)
	return &command{
		name: "create", summary: "Silence alerts for you alone", ops: []string{"create-my-alert-silence"}, shows: silenceInfo,
		doc: `It silences the alerts that match every matcher that's given, at least one,
or with --alert the alert's rule on its target. --target names a target as
type:name or type:ID, such as server:vm-3 or service:shop_web, a server's
and a service's by their names in the project. It lasts always, unless
--for, --until, or with --alert --until-resolved, which ends it when the
alert resolves. It changes nothing for anyone else.`,
		flags: func(fs *flag.FlagSet) {
			fs.StringVar(&rule, "rule", "", "silence the alerts of this `rule`, such as cpu")
			fs.StringVar(&project, "of-project", "", "silence the alerts of this `project`, by its name or ID")
			fs.StringVar(&target, "target", "", "silence the alerts about this `target`, as type:name or type:ID, such as server:vm-3")
			fs.StringVar(&severity, "severity", "", "silence the alerts of this `severity`: warning or critical")
			fs.StringVar(&alertID, "alert", "", "silence this `alert`, by its ID: its rule on its target")
			fs.BoolVar(&untilResolved, "until-resolved", false, "with --alert, end it when the alert resolves")
			fs.StringVar(&comment, "comment", "", "why, for you")
			expiry.define(fs)
		},
		run: func(ctx context.Context, a *app, _ call) error {
			body := map[string]any{}
			for name, v := range map[string]string{"rule": rule, "severity": severity, "alert_id": alertID, "comment": comment} {
				if v != "" {
					body[name] = v
				}
			}
			if project != "" {
				id, err := a.resolve(ctx, "project", project)
				if err != nil {
					return err
				}
				body["project_id"] = id
			}
			if target != "" {
				kind, id, err := a.target(ctx, target)
				if err != nil {
					return err
				}
				body["target_type"], body["target_id"] = kind, id
			}
			if untilResolved {
				body["until_resolved"] = true
			}
			at, err := expiry.expiresAt(time.Now())
			if err != nil {
				return err
			}
			if at != "" {
				body["expires_at"] = at
			}
			res, err := a.do(ctx, "create-my-alert-silence", nil, nil, body, "labctl alert silence list")
			if err != nil {
				return err
			}
			return a.printResource(res.Body, silenceInfo, nil)
		},
	}
}

// thresholdSetCommand sets a threshold of the caller's (ALR-05).
func thresholdSetCommand() *command {
	var (
		project, target string
		above           float64
		forDuration     time.Duration
	)
	return &command{
		name: "set", args: "<rule>", nargs: 1, summary: "Set your threshold of a vitals rule: cpu, memory or disk",
		ops: []string{"set-my-alert-threshold"}, shows: thresholdInfo,
		doc: `The rule's alerts stay hidden from you, in your list, your stream and your
notifications, until their value has been above --above for --for: the
rule's own duration without it. --above is at or above the rule's default
(disk 85, memory 90, cpu 90), up to 100, which hides them always.

It applies to every server, or with --of-project to a project's, or with
--target to one server of the project, by its name or ID: --of-project's,
or --project's. A threshold of the same rule, project and target is
replaced. The most specific of yours applies to an alert: a server's, then
a project's, then the rule's. It changes nothing for anyone else.`,
		flags: func(fs *flag.FlagSet) {
			fs.Float64Var(&above, "above", 0, "the `percent` above which the alerts show to you, such as 100")
			fs.DurationVar(&forDuration, "for", -1, "how long the value must stay above it, such as 30m: the rule's own duration without it")
			fs.StringVar(&project, "of-project", "", "only the alerts of this `project`, by its name or ID")
			fs.StringVar(&target, "target", "", "only the alerts of this `target`, as server:name or worker:ID, such as server:runner-1")
		},
		run: func(ctx context.Context, a *app, in call) error {
			if !in.set["above"] {
				return usagef("give --above, the percent above which the alerts show to you, such as --above 100")
			}
			body := map[string]any{"rule": in.args[0], "above": above}
			if in.set["for"] {
				if forDuration < 0 || forDuration%time.Second != 0 {
					return usagef("--for must be whole seconds, such as 30m")
				}
				body["for_seconds"] = int(forDuration / time.Second)
			}
			if project != "" {
				id, err := a.resolve(ctx, "project", project)
				if err != nil {
					return err
				}
				// The target is the project's.
				body["project_id"], a.opts.project = id, id
			}
			if target != "" {
				if kind, _, _ := strings.Cut(target, ":"); kind != "server" && kind != "worker" {
					return usagef("--target must be a server or a worker, such as server:runner-1")
				}
				kind, id, err := a.target(ctx, target)
				if err != nil {
					return err
				}
				projectID, err := a.projectID(ctx)
				if err != nil {
					return err
				}
				body["target_type"], body["target_id"], body["project_id"] = kind, id, projectID
			}
			res, err := a.do(ctx, "set-my-alert-threshold", nil, nil, body, "labctl alert threshold list")
			if err != nil {
				return err
			}
			return a.printResource(res.Body, thresholdInfo, nil)
		},
	}
}

// notifyCreateCommand creates a notification rule of the caller's.
func notifyCreateCommand() *command {
	var (
		email                                 bool
		webhook, rule, project, target, sever string
		on                                    string
	)
	return &command{
		name: "create", summary: "Tell you about alerts by email or webhook", ops: []string{"create-my-alert-notification"},
		shows: notifyInfo,
		doc: `It sends the alerts that you may read and that match every matcher that's
given, none needed, of at least --severity, when they fire, resolve, or both
(--on): with --email to your address, or with --webhook-file a POST of
JSON {"change", "alert", "text"} to the URL that the file, or stdin for -,
holds, such as a Slack or Mattermost incoming webhook's, whose token a
flag's value would leave in the shell's history. --target names a target as type:name or type:ID, such as
server:vm-3 or service:shop_web. Your silences hold its messages back.
Emails wait a minute from the first change: more than 10 changes then go as
one email.`,
		flags: func(fs *flag.FlagSet) {
			fs.BoolVar(&email, "email", false, "send emails to your address")
			fs.StringVar(&webhook, "webhook-file", "", "POST to the http:// or https:// URL in this `file`, or stdin for -, "+
				"with a prompt without echo on a terminal; the master stores it encrypted")
			fs.StringVar(&sever, "severity", "", "send the alerts of this `severity` and above: warning, the default, or critical")
			fs.StringVar(&on, "on", "", "send these `changes`, fired, resolved or fired,resolved, the default")
			fs.StringVar(&rule, "rule", "", "send the alerts of this `rule`, such as service_down")
			fs.StringVar(&project, "of-project", "", "send the alerts of this `project`, by its name or ID")
			fs.StringVar(&target, "target", "", "send the alerts about this `target`, as type:name or type:ID, such as server:vm-3")
		},
		run: func(ctx context.Context, a *app, _ call) error {
			body := map[string]any{}
			switch {
			case email && webhook != "":
				return usagef("give --email or --webhook-file, not both")
			case email:
				body["channel"] = "email"
			case webhook != "":
				u, err := a.readSecret(webhook, "webhook URL", false)
				if err != nil {
					return err
				}
				body["channel"], body["webhook_url"] = "webhook", u
			default:
				return usagef("give --email or --webhook-file")
			}
			if sever != "" {
				body["min_severity"] = sever
			}
			if on != "" {
				changes := strings.Split(on, ",")
				for _, c := range changes {
					if c != "fired" && c != "resolved" {
						return usagef("--on must be fired, resolved or fired,resolved")
					}
				}
				body["on"] = changes
			}
			if rule != "" {
				body["rule"] = rule
			}
			if project != "" {
				id, err := a.resolve(ctx, "project", project)
				if err != nil {
					return err
				}
				body["project_id"] = id
			}
			if target != "" {
				kind, id, err := a.target(ctx, target)
				if err != nil {
					return err
				}
				body["target_type"], body["target_id"] = kind, id
			}
			res, err := a.do(ctx, "create-my-alert-notification", nil, nil, body, "labctl alert notify list")
			if err != nil {
				return err
			}
			return a.printResource(res.Body, notifyInfo, nil)
		},
	}
}

// checkCreateCommand creates a check of the project.
func checkCreateCommand() *command {
	var (
		urlFlag, method, severity, description string
		expect                                 int
		all, noRoot                            bool
		servers                                stringList
		timeout, interval, forDuration         time.Duration
	)
	return &command{
		name: "create", args: "<name> [-- <command>]", nargs: -1, rest: true, summary: "Check a URL or a command, every interval",
		ops: []string{"create-alert-check"}, shows: checkInfo,
		doc: `A URL check (--url) sends a request from the master, and expects a status:
200, or --expect's. No redirect is followed, so a 3xx can be expected.

A command check runs the command after -- on the project's servers, named by
--server, or on every one with --all, as labctl server exec runs it: as root
unless --no-root, with ${NAME} references to the project's variables, its
output masked. It must exit 0 on each server. It needs servers.exec too.

The check runs at once, and then every --interval, at least 30s. When it
fails for --for, its custom_check alert fires, with its --severity, and
resolves once it passes. The summary has the status, or the last line of
the output of the first server that failed.`,
		flags: func(fs *flag.FlagSet) {
			fs.StringVar(&urlFlag, "url", "", "check this http:// or https:// `URL`")
			fs.StringVar(&method, "method", "", "the URL check's `method`: GET, the default, HEAD or POST")
			fs.IntVar(&expect, "expect", 0, "the `status` that the URL check expects: 200 by default")
			fs.Var(&servers, "server", "run the command on this `server`, by its name or ID; repeat it for more")
			fs.BoolVar(&all, "all", false, "run the command on every server of the project")
			fs.BoolVar(&noRoot, "no-root", false, "run the command as the server's SSH user, or as nobody when that's root")
			fs.DurationVar(&timeout, "timeout", 0, "how long a run may take, such as 10s, the default, up to the interval")
			fs.DurationVar(&interval, "interval", 0, "how often it runs, such as 5m: at least 30s, 1m by default")
			fs.DurationVar(&forDuration, "for", 0, "how long it must fail before its alert fires, such as 2m: at once by default")
			fs.StringVar(&severity, "severity", "", "its alert's `severity`: warning, the default, or critical")
			fs.StringVar(&description, "description", "", "what it checks, for people")
		},
		run: func(ctx context.Context, a *app, in call) error {
			if len(in.args) != 1 {
				return usagef("give the check's name, such as: labctl alert check create seaweedfs --url http://10.0.0.5:9333/cluster/status")
			}
			body := map[string]any{"name": in.args[0]}
			switch {
			case urlFlag != "" && len(in.rest) > 0:
				return usagef("give --url, or a command after --, not both")
			case urlFlag != "":
				if len(servers) > 0 || all || noRoot {
					return usagef("--server, --all and --no-root are a command check's")
				}
				body["kind"], body["url"] = "url", urlFlag
				if method != "" {
					body["method"] = strings.ToUpper(method)
				}
				if expect != 0 {
					body["expected_status"] = expect
				}
			case len(in.rest) > 0:
				if method != "" || expect != 0 {
					return usagef("--method and --expect are a URL check's")
				}
				switch {
				case all && len(servers) > 0:
					return usagef("give --server, or --all, not both")
				case !all && len(servers) == 0:
					return usagef("give the servers to run the command on, with --server, or --all")
				}
				body["kind"], body["command"] = "command", shellLine(in.rest)
				if all {
					body["all"] = true
				} else {
					ids := make([]string, len(servers))
					for i, name := range servers {
						var err error
						if ids[i], err = a.resolve(ctx, "server", name); err != nil {
							return err
						}
					}
					body["server_ids"] = ids
				}
				if noRoot {
					body["no_root"] = true
				}
			default:
				return usagef("give --url, or a command after --")
			}
			for name, d := range map[string]time.Duration{"timeout_seconds": timeout, "interval_seconds": interval,
				"for_seconds": forDuration} {
				if d < 0 || d%time.Second != 0 {
					return usagef("--%s must be whole seconds, such as 30s", strings.TrimSuffix(name, "_seconds"))
				}
				if d > 0 {
					body[name] = int(d / time.Second)
				}
			}
			if severity != "" {
				body["severity"] = severity
			}
			if description != "" {
				body["description"] = description
			}
			res, err := a.do(ctx, "create-alert-check", nil, nil, body, "labctl alert check list")
			if err != nil {
				return err
			}
			return a.printResource(res.Body, checkInfo, nil)
		},
	}
}

// checkUpdateCommand changes a check of the project (UI-43).
func checkUpdateCommand() *command {
	var (
		name, urlFlag, method, severity, description string
		expect                                       int
		all, noRoot                                  bool
		servers                                      stringList
		timeout, interval, forDuration               time.Duration
	)
	return &command{
		name: "update", args: "<check> [-- <command>]", nargs: -1, rest: true, summary: "Change a check",
		ops: []string{"update-alert-check"}, shows: checkInfo,
		doc: `It changes what its flags give, and a command check's command when one
follows --; the rest stays. A check's kind doesn't change: a URL check takes
--url, --method and --expect, and a command check --server, --all and
--no-root. --server replaces the servers, and --all runs on every one.
--no-root=false runs the command as root again.

The check runs at once, and then every --interval. A command check's change
needs servers.exec too.`,
		flags: func(fs *flag.FlagSet) {
			fs.StringVar(&name, "name", "", "a new `name` in the project")
			fs.StringVar(&urlFlag, "url", "", "the URL check's new http:// or https:// `URL`")
			fs.StringVar(&method, "method", "", "the URL check's `method`: GET, HEAD or POST")
			fs.IntVar(&expect, "expect", 0, "the `status` that the URL check expects")
			fs.Var(&servers, "server", "run the command on this `server`, by its name or ID, rather than on its servers; repeat it for more")
			fs.BoolVar(&all, "all", false, "run the command on every server of the project")
			fs.BoolVar(&noRoot, "no-root", false, "run the command as the server's SSH user; --no-root=false as root")
			fs.DurationVar(&timeout, "timeout", 0, "how long a run may take, such as 10s, up to the interval")
			fs.DurationVar(&interval, "interval", 0, "how often it runs, such as 5m: at least 30s")
			fs.DurationVar(&forDuration, "for", 0, "how long it must fail before its alert fires, such as 2m; 0s fires at once")
			fs.StringVar(&severity, "severity", "", "its alert's `severity`: warning or critical")
			fs.StringVar(&description, "description", "", "what it checks, for people")
		},
		run: func(ctx context.Context, a *app, in call) error {
			if len(in.args) != 1 {
				return usagef("give the check, by its name or ID, such as: labctl alert check update seaweedfs --interval 5m")
			}
			body := map[string]any{}
			for flag, field := range map[string]string{"name": name, "url": urlFlag, "severity": severity,
				"description": description} {
				if in.set[flag] {
					body[flag] = field
				}
			}
			if in.set["method"] {
				body["method"] = strings.ToUpper(method)
			}
			if in.set["expect"] {
				body["expected_status"] = expect
			}
			if len(in.rest) > 0 {
				body["command"] = shellLine(in.rest)
			}
			switch {
			case in.set["all"] && all && len(servers) > 0:
				return usagef("give --server, or --all, not both")
			case len(servers) > 0:
				ids := make([]string, len(servers))
				for i, s := range servers {
					var err error
					if ids[i], err = a.resolve(ctx, "server", s); err != nil {
						return err
					}
				}
				body["server_ids"] = ids
			}
			if in.set["all"] {
				body["all"] = all
			}
			if in.set["no-root"] {
				body["no_root"] = noRoot
			}
			for flag, d := range map[string]time.Duration{"timeout": timeout, "interval": interval, "for": forDuration} {
				if !in.set[flag] {
					continue
				}
				if d < 0 || d%time.Second != 0 {
					return usagef("--%s must be whole seconds, such as 30s", flag)
				}
				body[flag+"_seconds"] = int(d / time.Second)
			}
			if len(body) == 0 {
				return usagef("nothing to change: give a flag, or a command after --")
			}
			id, err := a.resolve(ctx, "check", in.args[0])
			if err != nil {
				return err
			}
			res, err := a.do(ctx, "update-alert-check", map[string]string{"check_id": id}, nil, body,
				"labctl alert check get "+in.args[0])
			if err != nil {
				return err
			}
			return a.printResource(res.Body, checkInfo, nil)
		},
	}
}

// checkRunCommand makes a check of the project run now (UI-43), and with
// --wait waits for that run's result.
func checkRunCommand() *command {
	var wait bool
	return &command{
		name: "run", args: "<check>", nargs: 1, summary: "Run a check now",
		ops: []string{"run-alert-check", "get-alert-check"}, shows: checkInfo,
		doc: `The check runs now, rather than at its next interval, as it runs every
interval: should it fail, its custom_check alert follows, as it does then.
Its interval starts again from this run.

With --wait, labctl waits for the run's result, and prints the check with it:
it exits with 0 when the check passed, and 1 when it failed.`,
		flags: func(fs *flag.FlagSet) {
			fs.BoolVar(&wait, "wait", false, "wait for the run's result, and exit with 1 when the check failed")
		},
		run: func(ctx context.Context, a *app, in call) error {
			id, err := a.resolve(ctx, "check", in.args[0])
			if err != nil {
				return err
			}
			params := map[string]string{"check_id": id}
			res, err := a.do(ctx, "run-alert-check", params, nil, nil, "labctl alert check get "+in.args[0])
			if err != nil {
				return err
			}
			if !wait {
				a.notef("The check runs now: see how it went with labctl alert check get %s", in.args[0])
				return a.printResource(res.Body, checkInfo, nil)
			}
			var queued checkRun
			if err := json.Unmarshal(res.Body, &queued); err != nil {
				return fmt.Errorf("the check's answer: %w", err)
			}
			// Its run may wait for 8 others, each up to its timeout.
			deadline := time.Now().Add(time.Duration(queued.TimeoutSeconds)*time.Second + 2*time.Minute)
			for {
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-time.After(time.Second):
				}
				res, err = a.do(ctx, "get-alert-check", params, nil, nil, "")
				if err != nil {
					return err
				}
				var got checkRun
				if err := json.Unmarshal(res.Body, &got); err != nil {
					return fmt.Errorf("the check's answer: %w", err)
				}
				if got.skipped(queued.NextRunAt) {
					if err := a.printResource(res.Body, checkInfo, nil); err != nil {
						return err
					}
					return fmt.Errorf("the check was skipped: %s", got.SkippedReason)
				}
				if got.ran(queued.NextRunAt) {
					if err := a.printResource(res.Body, checkInfo, nil); err != nil {
						return err
					}
					if got.LastOK != nil && !*got.LastOK {
						return exitCode(exitFailed)
					}
					return nil
				}
				if time.Now().After(deadline) {
					return fmt.Errorf("the check hasn't run yet: see how it goes with labctl alert check get %s", in.args[0])
				}
			}
		},
	}
}

// checkRun is what labctl alert check run --wait reads of a check.
type checkRun struct {
	TimeoutSeconds int        `json:"timeout_seconds"`
	NextRunAt      time.Time  `json:"next_run_at"`
	LastRunAt      *time.Time `json:"last_run_at"`
	LastOK         *bool      `json:"last_ok"`
	SkippedAt      *time.Time `json:"skipped_at"`
	SkippedReason  string     `json:"skipped_reason"`
}

// skipped reports whether the check was skipped at or after the time that
// its run was asked for, since the token that set it up ended (LATER-01).
func (c checkRun) skipped(asked time.Time) bool {
	return c.SkippedAt != nil && !c.SkippedAt.Before(asked.Truncate(time.Second))
}

// ran reports whether the check ran at or after the time that its run was
// asked for: the API stores times to the second.
func (c checkRun) ran(asked time.Time) bool {
	return c.LastRunAt != nil && !c.LastRunAt.Before(asked.Truncate(time.Second))
}

// target returns a --target's type and ID: type:name, whose server or
// service is looked up by its name in the project, or type:ID.
func (a *app) target(ctx context.Context, value string) (string, string, error) {
	kind, name, ok := strings.Cut(value, ":")
	if !ok || kind == "" || name == "" {
		return "", "", usagef("--target must be type:name or type:ID, such as server:vm-3")
	}
	switch kind {
	case "server", "service", "worker", "check":
		id, err := a.resolve(ctx, kind, name)
		return kind, id, err
	case "node", "cluster", "workload", "playbook_run", "deployment":
		return kind, name, nil
	}
	return "", "", usagef("--target's type must be server, node, cluster, service, workload, worker, playbook_run, " +
		"deployment or check")
}

// silenceUpdateCommand changes a silence of the caller's.
func silenceUpdateCommand() *command {
	var (
		comment string
		always  bool
		expiry  expiryFlags
	)
	return &command{
		name: "update", args: "<silence>", nargs: 1, summary: "Change one of your silences", ops: []string{"update-my-alert-silence"},
		shows: silenceInfo,
		doc:   `It changes the comment, or the expiry: --for, --until, or --always for none.`,
		flags: func(fs *flag.FlagSet) {
			fs.StringVar(&comment, "comment", "", "a new comment")
			fs.BoolVar(&always, "always", false, "no expiry: it lasts always")
			expiry.define(fs)
		},
		run: func(ctx context.Context, a *app, in call) error {
			body := map[string]any{}
			if in.set["comment"] {
				body["comment"] = comment
			}
			at, err := expiry.expiresAt(time.Now())
			switch {
			case err != nil:
				return err
			case always && at != "":
				return usagef("give --always or an expiry, not both")
			case always:
				body["always"] = true
			case at != "":
				body["expires_at"] = at
			}
			if len(body) == 0 {
				return usagef("nothing to change: give a flag")
			}
			res, err := a.do(ctx, "update-my-alert-silence", map[string]string{"silence_id": in.args[0]}, nil, body,
				"labctl alert silence get "+in.args[0])
			if err != nil {
				return err
			}
			return a.printResource(res.Body, silenceInfo, nil)
		},
	}
}

// alertFilters are the flags that filter the alerts, of list and watch.
type alertFilters struct {
	platform                                              bool
	state, severity, rule, targetType, targetID, silenced string
}

func (f *alertFilters) define(fs *flag.FlagSet) {
	fs.BoolVar(&f.platform, "platform", false, "every project's alerts, deleted ones' too, rather than the project's; a platform admin's, or a holder of alerts.read_all")
	fs.StringVar(&f.state, "state", "", "only the alerts in this `state`: pending, firing or resolved")
	fs.StringVar(&f.severity, "severity", "", "only the alerts of this `severity`: warning or critical")
	fs.StringVar(&f.rule, "rule", "", "only the alerts of this `rule`, such as service_down: labctl alert rule list lists them")
	fs.StringVar(&f.targetType, "target-type", "", "only the alerts about the targets of this `type`, such as server or service")
	fs.StringVar(&f.targetID, "target-id", "", "only the alerts about the target with this `ID`")
	fs.StringVar(&f.silenced, "silenced", "", "the alerts that your silences match: hide leaves them out, only lists them alone, show, the default, marks them")
}

// query returns the filters' query: the command's project, unless
// --platform asks for every project's. Without a project, as with a context
// that has no default, it's every project that the caller may read.
func (f *alertFilters) query(ctx context.Context, a *app) (url.Values, error) {
	q := url.Values{}
	if f.platform {
		q.Set("scope", "platform")
	} else if a.opts.project != "" || a.hasDefaultProject() {
		id, err := a.projectID(ctx)
		if err != nil {
			return nil, err
		}
		q.Set("project_id", id)
	}
	for name, v := range map[string]string{"state": f.state, "severity": f.severity, "rule": f.rule,
		"target_type": f.targetType, "target_id": f.targetID, "silenced": f.silenced} {
		if v != "" {
			q.Set(name, v)
		}
	}
	return q, nil
}

// hasDefaultProject reports whether the current context has a default
// project.
func (a *app) hasDefaultProject() bool {
	_, c, err := a.currentContext()
	return err == nil && c.ProjectID != ""
}

// alertListCommand lists the alerts.
func alertListCommand() *command {
	var (
		f      alertFilters
		since  string
		limit  int
		cursor string
	)
	return &command{
		name: "list", summary: "List the alerts of the project, newest first", ops: []string{"list-alerts"}, shows: alertCols,
		doc: `It lists the project's alerts: --project's, or the context's default
project's, or, without either, those of every project in which you may read
them. With --platform, it lists every project's, which needs alerts.read_all.`,
		flags: func(fs *flag.FlagSet) {
			f.define(fs)
			fs.StringVar(&since, "since", "", "only the alerts that were pending or firing at or after this `time`, in RFC 3339, such as 2026-12-15T09:00:00Z")
			fs.IntVar(&limit, "limit", 0, "print one page, of up to this `number` of items, from 1 to 200; a table has every page without it")
			fs.StringVar(&cursor, "cursor", "", "start after the page whose next_cursor this `cursor` was")
		},
		run: func(ctx context.Context, a *app, in call) error {
			q, err := f.query(ctx, a)
			if err != nil {
				return err
			}
			if since != "" {
				q.Set("since", since)
			}
			return spec{cols: alertCols}.list(ctx, a, api.ByID("list-alerts"), nil, q, in, limit, cursor)
		},
	}
}

// printAlert prints an alert, your threshold that applies to it, then its
// history.
func printAlert(a *app, v any) error {
	if err := a.details(alertInfo, v); err != nil {
		return err
	}
	// Your threshold that applies to it (ALR-05).
	if above := lookup(v, "threshold.above"); above != nil {
		line := fmt.Sprintf("Your threshold: above %s%% for %ss", cell(above), cell(lookup(v, "threshold.for_seconds")))
		if lookup(v, "hidden") == true {
			line = fmt.Sprintf("Hidden by your threshold, above %s%% for %ss: it's left out of your list, your "+
				"stream and your notifications.", cell(above), cell(lookup(v, "threshold.for_seconds")))
		}
		if _, err := fmt.Fprintln(a.Stdout, line); err != nil {
			return err
		}
	}
	history, _ := lookup(v, "history").([]any)
	if _, err := fmt.Fprintln(a.Stdout, "\nHistory:"); err != nil {
		return err
	}
	return a.table(alertHistoryCols, history)
}

// alertWatchCommand prints the changes of the alerts as they come.
func alertWatchCommand() *command {
	var f alertFilters
	return &command{
		name: "watch", nargs: 0, summary: "Print the changes of the project's alerts as they come, until Ctrl-C",
		ops: []string{"stream-alerts"},
		doc: `Each line is a change, pending, firing, resolved or cleared (a pending
alert that ended before its rule's duration), with the alert's severity,
rule, target and summary. With --output json, each line is a JSON object,
{"change": …, "alert": …}, whose silenced says whether one of your
silences matches it. It watches the alerts that list would list: the
project's, or with --platform every project's.`,
		flags: f.define,
		run: func(ctx context.Context, a *app, _ call) error {
			q, err := f.query(ctx, a)
			if err != nil {
				return err
			}
			c, err := a.api()
			if err != nil {
				return err
			}
			return c.Stream(ctx, client.Request{Op: api.ByID("stream-alerts"), Query: q}, func(e client.Event) error {
				switch e.Name {
				case client.Resumed:
					return nil
				case "reset":
					a.notef("Some changes were missed: labctl alert list shows the alerts as they are now.")
					return nil
				case "alert":
				default:
					return nil
				}
				if a.opts.output != "table" {
					_, err := a.printJSON(e.Data)
					return err
				}
				var ch struct {
					Change string `json:"change"`
					Alert  struct {
						Severity, Rule, Summary string
						Target                  struct{ Type, Name string }
						Silenced                bool
					} `json:"alert"`
				}
				if err := json.Unmarshal(e.Data, &ch); err != nil {
					return errors.New("the master sent a change that doesn't decode")
				}
				mark := ""
				if ch.Alert.Silenced {
					mark = " (silenced)"
				}
				_, err := fmt.Fprintf(a.Stdout, "%s %s %s %s:%s %s%s\n", plain(ch.Change), plain(ch.Alert.Severity),
					plain(ch.Alert.Rule), plain(ch.Alert.Target.Type), plain(ch.Alert.Target.Name), plain(ch.Alert.Summary), mark)
				return err
			})
		},
	}
}
