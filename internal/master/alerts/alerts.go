// Package alerts is the master's alerts (ALR-01, DESIGN §4): built-in rules
// that the master evaluates all the time, by itself, and the alerts that
// they raise for a project's targets, which move from pending to firing to
// resolved, with their history.
//
// The rules' sources are the inventory's attention items, which the engine
// evaluates for every project every MYLAB_ALERTS_INTERVAL through the
// orchestrator's shared queries (inventory.Service.Watch), the workers'
// vitals, which it checks on each report that the gateway keeps, and the
// end of runs and deployments, which their publishers hand it, the
// projects' custom checks, and the notes' dates. Alerts are shared facts: an
// alert fires the same for everyone, and each user sees the alerts of the
// projects in which they hold alerts.read, or every project's with
// alerts.read_all, and the platform's alerts, a platform note's, of no
// project.
//
// Alerts and their changes are stored in their own tables, kept for
// MYLAB_ALERTS_RETENTION after they resolved, never in the audit log, which
// a constant flow would flood. Each change is published as an alert.changed
// event, which the stream sends on.
package alerts

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/analitika-tech/mylab/internal/master/apperr"
	"github.com/analitika-tech/mylab/internal/master/audit"
	"github.com/analitika-tech/mylab/internal/master/egress"
	"github.com/analitika-tech/mylab/internal/master/inventory"
	"github.com/analitika-tech/mylab/internal/master/lifecycle"
	"github.com/analitika-tech/mylab/internal/master/notes"
	"github.com/analitika-tech/mylab/internal/master/platformplaybooks"
	"github.com/analitika-tech/mylab/internal/master/playbooks"
	"github.com/analitika-tech/mylab/internal/master/projects"
	"github.com/analitika-tech/mylab/internal/master/rbac"
	"github.com/analitika-tech/mylab/internal/master/request"
	"github.com/analitika-tech/mylab/internal/master/servers"
	"github.com/analitika-tech/mylab/internal/master/store"
	"github.com/analitika-tech/mylab/internal/master/store/queries"
	"github.com/analitika-tech/mylab/internal/master/users"
)

// State is an alert's state.
type State string

// The states of an alert.
const (
	// Pending is an alert whose condition holds, for less than its
	// rule's duration so far.
	Pending State = "pending"
	// Firing is an alert whose condition held for its rule's duration.
	Firing State = "firing"
	// Resolved is an alert whose condition ended once it fired. One that
	// fires again is a new alert.
	Resolved State = "resolved"
)

// Change is what changed of an alert, as its event says.
type Change string

// The changes of an alert.
const (
	// ChangePending is a new alert, pending.
	ChangePending Change = "pending"
	// ChangeFiring is an alert that fired, or a firing one whose severity
	// went up.
	ChangeFiring Change = "firing"
	// ChangeResolved is an alert that resolved.
	ChangeResolved Change = "resolved"
	// ChangeCleared is a pending alert whose condition ended before its
	// rule's duration: it never fired, and is gone.
	ChangeCleared Change = "cleared"
)

// Target is what an alert is about.
type Target struct {
	// Type is server, node, cluster, service, workload, worker,
	// playbook_run, deployment, check, note or job.
	Type string
	ID   string
	// Name is its name when the alert was raised.
	Name string
}

// The types of targets.
const (
	TargetServer      = "server"
	TargetNode        = "node"
	TargetCluster     = "cluster"
	TargetService     = "service"
	TargetWorkload    = "workload"
	TargetWorker      = "worker"
	TargetPlaybookRun = "playbook_run"
	TargetDeployment  = "deployment"
	// TargetCheck is a project's custom check (ALR-04).
	TargetCheck = "check"
	// TargetNote is a note whose date is due (NOTE-02).
	TargetNote = "note"
	// TargetJob is a project's job that started no run (RUN-10).
	TargetJob = "job"
)

// Alert is a rule firing for a project's target.
type Alert struct {
	ID string
	// ProjectID is the alert's project, or "" for a platform alert: a
	// platform note's reminder_due (NOTE-02), which only holders of
	// alerts.read_all read.
	ProjectID string
	Rule      string
	Severity  Severity
	Target    Target
	State     State
	// Summary says what it's about, such as "Disk / on web-2 at
	// 91%", and Value is its figure, such as 91, or nil, as of its latest
	// change.
	Summary string
	Value   *float64
	// StartedAt is when its condition was first seen to hold, FiredAt
	// when it fired, and ResolvedAt when it resolved: zero until then.
	StartedAt, FiredAt, ResolvedAt time.Time

	// Silenced is set, in what a user reads, when one of their silences
	// matches the alert (ALR-02).
	Silenced bool

	// subject tells two alerts of a rule and a target apart, such as a
	// disk alert's filesystem, and group is what an event's alert
	// resolves by.
	subject, group string
}

// HistoryEntry is a change of an alert's state, as its history keeps it.
type HistoryEntry struct {
	State    State
	Severity Severity
	Summary  string
	Value    *float64
	At       time.Time
}

// Detail is an alert, with its history, in order, the caller's silences
// that match it, and their threshold that applies to it, with whether it
// hides the alert from them (ALR-05).
type Detail struct {
	Alert
	History   []HistoryEntry
	Silences  []Silence
	Threshold *PersonalThreshold
	Hidden    bool
}

// ErrNotFound is an alert that doesn't exist, or that the caller may not
// see.
var ErrNotFound = apperr.New(apperr.NotFound, "alert_not_found", "the alert doesn't exist")

// Publisher publishes the changes of alerts, as alert.changed events:
// Changed runs in the write transaction that ctx is in, and publishes once
// it commits.
type Publisher interface {
	Changed(ctx context.Context, c Change, a Alert) error
}

// ProjectList is the internal access to every project.
type ProjectList interface {
	All(ctx context.Context) ([]projects.Project, error)
}

// Watcher returns what the engine evaluates of a project.
type Watcher interface {
	Watch(ctx context.Context, project projects.Project) (inventory.Inventory, error)
}

// ServerTargets is the internal access to a project's servers.
type ServerTargets interface {
	ProjectTargets(ctx context.Context, projectID string) ([]servers.Target, error)
}

// Names is the internal access to the names of a project's stacks, by
// name, and of its resources, by ID.
type Names interface {
	Names(ctx context.Context, projectID string) (map[string]string, error)
}

// ProjectPlaybooks finds a project's playbooks of failed runs, so that a
// deleted one's alerts resolve.
type ProjectPlaybooks interface {
	ForRun(ctx context.Context, projectID, id string) (playbooks.Playbook, error)
}

// PlatformPlaybooks finds the platform's playbooks of failed runs.
type PlatformPlaybooks interface {
	ForRun(ctx context.Context, id string) (platformplaybooks.Playbook, error)
}

// Reminders returns the notes whose dates raise reminder_due at the time
// at (NOTE-02): those of every scope, the platform's too.
type Reminders interface {
	DueReminders(ctx context.Context, at time.Time) ([]notes.Reminder, error)
}

// Deps are what the alerts use.
type Deps struct {
	DB        *store.DB
	RBAC      *rbac.Service
	Projects  ProjectList
	Inventory Watcher
	Servers   ServerTargets
	// Stacks are the stacks' names, by name, and Resources the
	// resources', by ID.
	Stacks, Resources Names
	Playbooks         ProjectPlaybooks
	PlatformPlaybooks PlatformPlaybooks
	Publisher         Publisher
	// Keyring seals the webhooks' URLs of the notification rules, and
	// Renderer and Outbox make and send their emails (ALR-03).
	Keyring  Keyring
	Renderer MailRenderer
	Outbox   MailOutbox
	// APIAlert returns an alert as the API shows it, which a webhook's
	// JSON holds.
	APIAlert func(Alert) any
	// Audit records the changes of the custom checks, and Commands runs
	// their commands (ALR-04).
	Audit    *audit.Recorder
	Commands CommandChecker
	// Notes are the notes' reminders, which raise reminder_due (NOTE-02):
	// none when it's nil.
	Notes Reminders
	Log   *slog.Logger
}

// Config is the alerts' configuration.
type Config struct {
	// Interval is how often the attention items are evaluated
	// (MYLAB_ALERTS_INTERVAL), and Retention how long a resolved alert is
	// kept (MYLAB_ALERTS_RETENTION).
	Interval, Retention time.Duration
	// Scale multiplies the rules' durations, and the minute that a user's
	// emails wait (MYLAB_ALERTS_DURATION_SCALE): 1 when it's 0.
	Scale float64
}

// Service is the alerts: their engine, a lifecycle component, and their
// reads. It's safe for concurrent use.
type Service struct {
	Deps
	cfg Config
	now func() time.Time
	eng engine
	// silences tells the streams of each user that their silences
	// changed.
	silences userEvents
	// notifier sends what the notification rules queued (ALR-03).
	notifier notifier
	// checks runs the projects' custom checks (ALR-04).
	checks checks
}

// New returns the alerts' service.
func New(d Deps, cfg Config) *Service {
	if cfg.Scale == 0 {
		cfg.Scale = 1
	}
	s := &Service{Deps: d, cfg: cfg, now: time.Now}
	s.eng.init()
	if s.APIAlert == nil {
		s.APIAlert = func(a Alert) any { return queuedAlertOf(a) }
	}
	s.notifier = notifier{
		job:    lifecycle.NewPeriodic(d.Log, "alert notifications", notifyEvery, s.sendNotifications),
		client: guardedClient(egress.Allowed, nil, WebhookTimeout),
		window: scaled(groupWindow, cfg.Scale),
	}
	s.checks = checks{client: guardedClient(egress.Allowed, nil, 0), wake: make(chan struct{}, 1),
		running: map[string]bool{}}
	return s
}

// Rules returns the built-in rules, with their durations as the master
// applies them, MYLAB_ALERTS_DURATION_SCALE's factor included.
func (s *Service) Rules() []Rule {
	out := make([]Rule, len(builtins))
	for i, r := range builtins {
		r.For = s.duration(r)
		r.Thresholds = slices.Clone(r.Thresholds)
		out[i] = r
	}
	return out
}

// duration returns how long the rule's condition must hold.
func (s *Service) duration(r Rule) time.Duration {
	return scaled(r.For, s.cfg.Scale)
}

// Filter selects alerts: those that match each field that's set.
type Filter struct {
	ProjectID, Rule string
	Severity        Severity
	State           State
	TargetType      string
	TargetID        string
	// Since selects the alerts that were pending or firing at or after
	// it.
	Since time.Time
	// Platform asks for every project's, which needs alerts.read_all.
	Platform bool
	// Silenced is SilencedHide for the alerts that none of the caller's
	// silences matches, SilencedOnly for those that one does, and
	// SilencedShow or "" for both.
	Silenced string
}

// List returns up to limit of the alerts that f selects, of the projects
// that the caller may read them in, newest first, from the one before the
// ID before, or from the newest when it's "". Those that a threshold of the
// caller's hides are left out (ALR-05). A caller with
// alerts.read_all reads every project's, deleted ones' too, and anyone else
// those of the projects in which they hold alerts.read. f.Platform needs
// alerts.read_all, and a project of f.ProjectID that the caller doesn't
// see is rbac.ErrProjectNotFound.
func (s *Service) List(ctx context.Context, f Filter, before string, limit int) ([]Alert, error) {
	if f.Platform {
		if err := s.RBAC.CheckPlatform(ctx, rbac.AlertsReadAll); err != nil {
			return nil, err
		}
	}
	e, userID, err := s.caller(ctx)
	if err != nil {
		return nil, err
	}
	now := s.now()
	params := queries.ListAlertsParams{
		BeforeID: before, ProjectID: nullable(f.ProjectID), Rule: nullable(f.Rule),
		Severity: nullable(string(f.Severity)), State: nullable(string(f.State)), TargetType: nullable(f.TargetType),
		TargetID: nullable(f.TargetID), RowLimit: int64(limit), ProjectIDs: "[]",
		Silenced: cmp.Or(f.Silenced, SilencedShow), UserID: userID, Now: new(store.TimeToDB(now)),
	}
	if before == "" {
		params.BeforeID = "~" // after every UUID
	}
	if !f.Since.IsZero() {
		params.Since = store.TimeToDB(f.Since)
	}
	switch {
	case e.HasPlatform(rbac.AlertsReadAll):
		params.AllProjects = 1
	default:
		visible := []string{f.ProjectID}
		if f.ProjectID != "" {
			if err := s.RBAC.CheckProject(ctx, rbac.AlertsRead, f.ProjectID); err != nil {
				return nil, err
			}
		} else if visible = e.ProjectsWith(rbac.AlertsRead); len(visible) == 0 {
			return []Alert{}, nil
		}
		b, err := json.Marshal(visible)
		if err != nil {
			return nil, err
		}
		params.ProjectIDs = string(b)
	}
	rows, err := s.DB.Read().ListAlerts(ctx, params)
	if err != nil {
		return nil, fmt.Errorf("alerts: list the alerts: %w", err)
	}
	silences, err := s.ActiveSilences(ctx, userID)
	if err != nil {
		return nil, err
	}
	out := make([]Alert, len(rows))
	for i, row := range rows {
		out[i] = alertOf(row)
		out[i].Silenced = Silenced(silences, out[i], now)
	}
	return out, nil
}

// nullable returns s, or nil when it's "", for a filter of a query.
func nullable(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// Get returns the alert with the ID, with its history, when the caller may
// read its project's alerts, and ErrNotFound otherwise.
func (s *Service) Get(ctx context.Context, id string) (Detail, error) {
	e, userID, err := s.caller(ctx)
	if err != nil {
		return Detail{}, err
	}
	row, err := s.DB.Read().GetAlert(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return Detail{}, ErrNotFound
	}
	if err != nil {
		return Detail{}, fmt.Errorf("alerts: get the alert %s: %w", id, err)
	}
	ok, err := s.readable(ctx, e, row.ProjectID)
	if err != nil {
		return Detail{}, err
	}
	if !ok {
		return Detail{}, ErrNotFound
	}
	changes, err := s.DB.Read().ListAlertChanges(ctx, id)
	if err != nil {
		return Detail{}, fmt.Errorf("alerts: the history of the alert %s: %w", id, err)
	}
	d := Detail{Alert: alertOf(row), History: make([]HistoryEntry, len(changes)), Silences: []Silence{}}
	for i, c := range changes {
		d.History[i] = HistoryEntry{State: State(c.State), Severity: Severity(c.Severity), Summary: c.Summary, Value: c.Value,
			At: store.TimeFromDB(c.At)}
	}
	silences, err := s.ActiveSilences(ctx, userID)
	if err != nil {
		return Detail{}, err
	}
	for _, sil := range silences {
		if sil.Matches(d.Alert) {
			d.Silences = append(d.Silences, sil)
		}
	}
	d.Silenced = len(d.Silences) > 0
	if d.Threshold, d.Hidden, err = s.thresholdFor(ctx, userID, d.Alert); err != nil {
		return Detail{}, err
	}
	return d, nil
}

// readable reports whether the user whose effective permissions are e may
// read the alerts of the project with the ID: with alerts.read_all, or with
// alerts.read in it, while it exists. The platform's alerts, of "", need
// alerts.read_all.
func (s *Service) readable(ctx context.Context, e rbac.Effective, projectID string) (bool, error) {
	if e.HasPlatform(rbac.AlertsReadAll) {
		return true, nil
	}
	if projectID == "" || !e.HasProject(projectID, rbac.AlertsRead) {
		return false, nil
	}
	return s.DB.Read().ProjectExists(ctx, projectID)
}

// Readable reports whether the user with the ID may read the alerts of the
// project with the ID now, as the stream checks for each change that it
// sends: with alerts.read_all, or with alerts.read in it. It records
// nothing, as rbac.Holds doesn't. A user who isn't active, or doesn't
// exist, reads none.
func (s *Service) Readable(ctx context.Context, userID, projectID string) (bool, error) {
	e, err := s.RBAC.Resolve(ctx, userID)
	if apperr.Is(err, apperr.NotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if e.Status != users.Active {
		return false, nil
	}
	return s.readable(ctx, e, projectID)
}

// ReadableAs is Readable for the principal p, a user, within the limits of
// their personal access token when they authenticated with one (LATER-01):
// for the stream that p opened, which sends a change only when p may read
// it.
func (s *Service) ReadableAs(ctx context.Context, p request.Principal, projectID string) (bool, error) {
	e, err := s.RBAC.ResolveAs(ctx, p)
	if apperr.Is(err, apperr.NotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if e.Status != users.Active {
		return false, nil
	}
	return s.readable(ctx, e, projectID)
}

// CheckRead checks, as a stream opens, that the caller may read the alerts
// that f selects: with f.Platform, that they hold alerts.read_all, and with
// f.ProjectID, that they may read that project's.
func (s *Service) CheckRead(ctx context.Context, f Filter) error {
	if f.Platform {
		if err := s.RBAC.CheckPlatform(ctx, rbac.AlertsReadAll); err != nil {
			return err
		}
	}
	e, err := s.RBAC.Caller(ctx)
	if err != nil {
		return err
	}
	if f.ProjectID == "" || e.HasPlatform(rbac.AlertsReadAll) {
		return nil
	}
	return s.RBAC.CheckProject(ctx, rbac.AlertsRead, f.ProjectID)
}

// alertOf returns the alert that a row stores.
func alertOf(row queries.Alert) Alert {
	return Alert{
		ID: row.ID, ProjectID: row.ProjectID, Rule: row.Rule, Severity: Severity(row.Severity),
		Target:  Target{Type: row.TargetType, ID: row.TargetID, Name: row.TargetName},
		State:   State(row.State),
		Summary: row.Summary, Value: row.Value,
		StartedAt: store.TimeFromDB(row.StartedAt), FiredAt: store.NullTimeFromDB(row.FiredAt),
		ResolvedAt: store.NullTimeFromDB(row.ResolvedAt),
		subject:    row.Subject, group: row.GroupKey,
	}
}
