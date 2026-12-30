package alerts

import (
	"math"
	"slices"
	"time"
)

// Severity is how serious an alert is.
type Severity string

// The severities, the least serious first.
const (
	Warning  Severity = "warning"
	Critical Severity = "critical"
)

// rank orders the severities.
func (s Severity) rank() int {
	if s == Critical {
		return 1
	}
	return 0
}

// Source is where a rule's condition comes from.
type Source string

// The sources of the rules.
const (
	// Attention is the inventory's attention items, which the engine
	// evaluates every MYLAB_ALERTS_INTERVAL.
	Attention Source = "attention"
	// Vitals is the workers' vitals, checked on each telemetry.report.
	Vitals Source = "vitals"
	// Event is what a run or a deployment ended with.
	Event Source = "event"
	// Check is a project's custom checks (ALR-04), each on its own
	// interval.
	CheckSource Source = "check"
	// NoteSource is the notes' dates (NOTE-02), which the engine evaluates
	// every MYLAB_ALERTS_INTERVAL, and as soon as a note changes.
	NoteSource Source = "note"
)

// The names of the built-in rules.
const (
	RuleWorkerDisconnected  = "worker_disconnected"
	RuleNodeDown            = "node_down"
	RuleClusterUnavailable  = "cluster_unavailable"
	RuleServiceDown         = "service_down"
	RuleHostKeyChanged      = "host_key_changed"
	RuleDisk                = "disk"
	RuleMemory              = "memory"
	RuleCPU                 = "cpu"
	RuleVolumeMissing       = "volume_missing"
	RuleContainerRestarting = "container_restarting"
	RuleRunFailed           = "run_failed"
	RuleJobNotStarted       = "job_not_started"
	RuleDeploymentFailed    = "deployment_failed"
	RuleCustomCheck         = "custom_check"
	RuleReminderDue         = "reminder_due"
)

// Threshold is a vitals rule's level: the percent above which it holds,
// with its severity.
type Threshold struct {
	Severity Severity
	Above    float64
}

// Rule is a built-in rule: a source, a condition, how long the condition
// must hold before the alert fires, and a severity.
type Rule struct {
	Name   string
	Source Source
	// Condition says when it holds, for people.
	Condition string
	// For is how long the condition must hold: 0 fires at once.
	For time.Duration
	// Severity is its alerts' severity, the lowest of Thresholds' for a
	// rule with several.
	Severity Severity
	// Thresholds are a vitals rule's levels, the lowest first.
	Thresholds []Threshold
}

// builtins are the built-in rules (ALR-01), in the order in which they're
// listed: from the workers up to the services, then the vitals, then the
// events, the custom checks, and the notes' dates. A new rule is an entry
// here, raised by its source.
var builtins = []Rule{
	{Name: RuleWorkerDisconnected, Source: Attention, For: 2 * time.Minute, Severity: Critical,
		Condition: "A server's worker isn't connected: it's stopped, or it can't reach the master."},
	{Name: RuleNodeDown, Source: Attention, For: 2 * time.Minute, Severity: Critical,
		Condition: "A node of the cluster isn't ready, or a server isn't a node of the project's cluster."},
	{Name: RuleClusterUnavailable, Source: Attention, For: time.Minute, Severity: Critical,
		Condition: "No worker of the project's cluster answers for it."},
	{Name: RuleServiceDown, Source: Attention, For: 3 * time.Minute, Severity: Critical,
		Condition: "A service runs fewer tasks than it desires, or a Kubernetes workload has fewer pods ready."},
	{Name: RuleHostKeyChanged, Source: Attention, Severity: Critical,
		Condition: "A server presented another host key than the pinned one."},
	{Name: RuleDisk, Source: Vitals, For: 5 * time.Minute, Severity: Warning,
		Condition: "A server's root filesystem, Docker's data root, or a local disk mounted under /mnt, /media or /srv, " +
			"is over 85% full (warning), or over 95% (critical).",
		Thresholds: []Threshold{{Severity: Warning, Above: 85}, {Severity: Critical, Above: 95}}},
	{Name: RuleMemory, Source: Vitals, For: 10 * time.Minute, Severity: Warning,
		Condition:  "A server's memory is over 90% used.",
		Thresholds: []Threshold{{Severity: Warning, Above: 90}}},
	{Name: RuleCPU, Source: Vitals, For: 15 * time.Minute, Severity: Warning,
		Condition:  "A server's CPU is over 90% busy.",
		Thresholds: []Threshold{{Severity: Warning, Above: 90}}},
	// #204: a disk that's gone shows as its volumes' directories.
	{Name: RuleVolumeMissing, Source: Vitals, For: time.Minute, Severity: Critical,
		Condition: "The directory of a stack's local bind volume, under /mnt, /media or /srv, doesn't exist on a " +
			"server: the disk that held it may be gone."},
	// The worker holds the condition's time: the alert fires at once.
	{Name: RuleContainerRestarting, Source: Vitals, Severity: Warning,
		Condition: "Docker restarted a container of a bare-metal project's server, by its restart policy, 3 times or " +
			"more within 10 minutes: its process keeps ending."},
	{Name: RuleRunFailed, Source: Event, Severity: Warning,
		Condition: "A playbook run failed, or timed out. The next successful run of the same playbook resolves it."},
	// A job's fire that started no run (RUN-10): a waiting one raises
	// nothing, since its playbook's run is in flight.
	{Name: RuleJobNotStarted, Source: Event, Severity: Warning,
		Condition: "A job was due, and started no run: its playbook changed since its owner approved it, the start " +
			"refused it, or the master paused the job, since its owner lost a permission that it needs, or the " +
			"personal access token that set it up ended. Its next started run, a user's pause, resume or change, or " +
			"its deletion resolves it."},
	{Name: RuleDeploymentFailed, Source: Event, Severity: Critical,
		Condition: "A stack's or a resource's deployment failed. The next successful deployment of the same stack or " +
			"resource resolves it."},
	// A check's own duration and severity replace the rule's (ALR-04).
	{Name: RuleCustomCheck, Source: CheckSource, Severity: Warning,
		Condition: "A project's custom check failed: a URL that didn't answer with its expected status, or a command " +
			"that didn't exit 0 on each of its servers. Each check has its own interval, duration and severity."},
	// Its lead times aren't durations of the rule: MYLAB_ALERTS_DURATION_SCALE
	// doesn't scale them (NOTE-02).
	{Name: RuleReminderDue, Source: NoteSource, Severity: Warning,
		Condition: "A note's date, with its alert on, is within its first lead time: a warning, which changes at each " +
			"further lead time, and turns critical once the date has passed. Marking the note done, archiving or " +
			"deleting it, or moving its date out of its lead time resolves it. A platform note's alert is of no " +
			"project: only holders of alerts.read_all see it."},
}

// ruleNamed returns the built-in rule with the name.
func ruleNamed(name string) (Rule, bool) {
	i := slices.IndexFunc(builtins, func(r Rule) bool { return r.Name == name })
	if i < 0 {
		return Rule{}, false
	}
	return builtins[i], true
}

// RuleNames returns the built-in rules' names, in their order.
func RuleNames() []string {
	names := make([]string, len(builtins))
	for i, r := range builtins {
		names[i] = r.Name
	}
	return names
}

// scaled returns the duration d multiplied by scale, MYLAB_ALERTS_DURATION_SCALE,
// to the millisecond.
func scaled(d time.Duration, scale float64) time.Duration {
	return time.Duration(math.Round(float64(d)*scale/float64(time.Millisecond))) * time.Millisecond
}

// level returns the highest threshold that the value is above, of a vitals
// rule, and whether it's above any.
func (r Rule) level(value float64) (Severity, bool) {
	var (
		sev Severity
		ok  bool
	)
	for _, t := range r.Thresholds {
		if value > t.Above {
			sev, ok = t.Severity, true
		}
	}
	return sev, ok
}
