package alerts

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/analitika-tech/mylab/internal/master/apperr"
	"github.com/analitika-tech/mylab/internal/master/audit"
	"github.com/analitika-tech/mylab/internal/master/egress"
	"github.com/analitika-tech/mylab/internal/master/ids"
	"github.com/analitika-tech/mylab/internal/master/pats"
	"github.com/analitika-tech/mylab/internal/master/rbac"
	"github.com/analitika-tech/mylab/internal/master/request"
	"github.com/analitika-tech/mylab/internal/master/serverexecs"
	"github.com/analitika-tech/mylab/internal/master/store"
	"github.com/analitika-tech/mylab/internal/master/store/queries"
)

// A project's custom checks (ALR-04): what myLab doesn't run itself, such
// as a storage layer on the hosts, checked by the master every interval. A
// URL check sends a request from the master, through the egress guard,
// following no redirect, and expects a status; a command check runs a
// command on the project's servers, over RUN-07's SSH path, and expects
// exit 0 on each. A check that fails fires the rule custom_check, with the
// check as its target, and the check's own duration and severity. Checks
// are the project's, shared by its members: alerts.read reads them, and
// alerts.checks.manage creates, changes, runs and deletes them (UI-43), a
// command check's creation and change with servers.exec too, since its
// command runs as root unless no_root.

// The kinds of checks.
const (
	CheckURL     = "url"
	CheckCommand = "command"
)

// The limits of the checks.
const (
	// MaxChecks is how many checks a project may have.
	MaxChecks = 50
	// MinCheckInterval and MaxCheckInterval bound a check's interval, and
	// MaxCheckFor its duration.
	MinCheckInterval = 30 * time.Second
	MaxCheckInterval = 24 * time.Hour
	MaxCheckFor      = 24 * time.Hour
	// MaxCheckTimeout bounds a check's timeout, as its table does.
	MaxCheckTimeout = time.Hour
	// DefaultCheckTimeout and DefaultCheckInterval are a check's when it
	// doesn't give its own.
	DefaultCheckTimeout  = 10 * time.Second
	DefaultCheckInterval = time.Minute
	// ChecksAtOnce is how many checks the master runs at once (decided
	// with the user on 2026-12-15): an overdue check waits its turn. A
	// command check runs on its servers serverexecs.Parallel at once.
	ChecksAtOnce = 8
	// checkEvery is how often the master looks for the checks that are
	// due, besides when a check is created or ends.
	checkEvery = time.Second
	// maxSummary is the longest summary of a check's run, in bytes.
	maxSummary = 1024
)

// checkName is a check's name: a DNS label, as a server's.
var checkName = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// The errors of the checks, besides the validation errors.
var (
	// ErrCheckNotFound is a check that the project doesn't have.
	ErrCheckNotFound = apperr.New(apperr.NotFound, "alert_check_not_found", "the project has no check with the ID")
	// ErrCheckLimit is a check beyond the MaxChecks of a project.
	ErrCheckLimit = apperr.New(apperr.Conflict, "alert_check_limit_reached",
		fmt.Sprintf("the project has %d checks, the most: delete one first", MaxChecks))
	// ErrCheckNameTaken is a name that another check of the project has.
	ErrCheckNameTaken = apperr.New(apperr.Conflict, "alert_check_name_taken", "the project has a check with this name").
				WithDetails(apperr.Detail{Location: "body.name", Message: "is another check's"})
)

// checkErrors translates the errors of the checks' queries.
var checkErrors = store.ErrorMap{
	NotFound: ErrCheckNotFound,
	Unique:   map[string]*apperr.Error{"alert_checks.project_id, alert_checks.name": ErrCheckNameTaken},
}

// CommandChecker runs the commands of command checks, as
// serverexecs.Service does.
type CommandChecker interface {
	ValidateCheck(ctx context.Context, projectID string, req serverexecs.Request) error
	Check(ctx context.Context, projectID string, req serverexecs.Request) ([]serverexecs.CheckResult, error)
}

// Check is a project's custom check.
type Check struct {
	ID, ProjectID, Name, Description string
	// Kind is CheckURL or CheckCommand.
	Kind string
	// Method, URL and ExpectedStatus are a URL check's.
	Method, URL    string
	ExpectedStatus int
	// Command, ServerIDs, AllServers and NoRoot are a command check's:
	// ServerIDs, or every server of the project when AllServers.
	Command    string
	ServerIDs  []string
	AllServers bool
	NoRoot     bool
	// Timeout bounds a run, Interval is how often it runs, and For how
	// long it must fail before its alert fires, before
	// MYLAB_ALERTS_DURATION_SCALE.
	Timeout, Interval, For time.Duration
	Severity               Severity
	// NextRunAt is when it runs next; LastRunAt, LastOK and LastSummary
	// how its last run went, LastOK nil before its first.
	NextRunAt, LastRunAt time.Time
	LastOK               *bool
	LastSummary          string
	CreatedBy            string
	CreatedAt            time.Time
	// PatID is the personal access token with which it was created or
	// last changed, or "" for a session: while that token is revoked or
	// expired, the check is skipped (LATER-01), and SkippedAt and
	// SkippedReason say when it last was, and why.
	PatID         string
	SkippedAt     time.Time
	SkippedReason string
}

// NewCheck is a check to create: a URL check's fields, or a command
// check's. A Timeout, an Interval or a Severity that's zero takes the
// default, and a URL check's Method GET and ExpectedStatus 200.
type NewCheck struct {
	Name, Description, Kind string
	Method, URL             string
	ExpectedStatus          int
	Command                 string
	ServerIDs               []string
	AllServers, NoRoot      bool
	Timeout, Interval, For  time.Duration
	Severity                Severity
}

// checks is the state of the checks' runner.
type checks struct {
	client *http.Client
	wake   chan struct{}
	mu     sync.Mutex
	// running are the checks that run, by ID.
	running map[string]bool
}

// wakeChecks makes the runner look for the checks that are due now.
func (s *Service) wakeChecks() {
	select {
	case s.checks.wake <- struct{}{}:
	default:
	}
}

// commandRequest returns the command of a command check.
func (c Check) commandRequest() serverexecs.Request {
	return serverexecs.Request{Command: c.Command, ServerIDs: c.ServerIDs, All: c.AllServers, NoRoot: c.NoRoot,
		Timeout: c.Timeout}
}

// invalidCheck returns a validation error about the field at the location.
func invalidCheck(location, problem string) error {
	return invalid("the check is invalid", location, problem)
}

// normalize sets nc's defaults, and checks its fields.
func (nc *NewCheck) normalize() error {
	if nc.Timeout == 0 {
		nc.Timeout = DefaultCheckTimeout
	}
	if nc.Interval == 0 {
		nc.Interval = DefaultCheckInterval
	}
	if nc.Severity == "" {
		nc.Severity = Warning
	}
	var errs []error
	if !checkName.MatchString(nc.Name) {
		errs = append(errs, invalidCheck("body.name",
			"isn't a DNS label: 1 to 63 lowercase letters, digits and hyphens, without a hyphen first or last"))
	}
	if n := len([]rune(nc.Description)); n > 1000 {
		errs = append(errs, invalidCheck("body.description", fmt.Sprintf("has %d characters, more than 1000", n)))
	}
	switch {
	case nc.Interval < MinCheckInterval || nc.Interval > MaxCheckInterval || nc.Interval%time.Second != 0:
		errs = append(errs, invalidCheck("body.interval_seconds", fmt.Sprintf("is from %d to %d seconds",
			int(MinCheckInterval.Seconds()), int(MaxCheckInterval.Seconds()))))
	case nc.Timeout < time.Second || nc.Timeout > nc.Interval || nc.Timeout > MaxCheckTimeout || nc.Timeout%time.Second != 0:
		errs = append(errs, invalidCheck("body.timeout_seconds", "is from 1 second to the interval, and an hour at most"))
	}
	if nc.For < 0 || nc.For > MaxCheckFor || nc.For%time.Second != 0 {
		errs = append(errs, invalidCheck("body.for_seconds", fmt.Sprintf("is from 0 to %d seconds", int(MaxCheckFor.Seconds()))))
	}
	if nc.Severity != Warning && nc.Severity != Critical {
		errs = append(errs, invalidCheck("body.severity", "must be warning or critical"))
	}
	switch nc.Kind {
	case CheckURL:
		if nc.Method == "" {
			nc.Method = http.MethodGet
		}
		if nc.ExpectedStatus == 0 {
			nc.ExpectedStatus = http.StatusOK
		}
		errs = append(errs, nc.checkURL())
		if nc.Command != "" || len(nc.ServerIDs) > 0 || nc.AllServers || nc.NoRoot {
			errs = append(errs, invalidCheck("body.command", "is a command check's: a URL check has none of command, "+
				"server_ids, all and no_root"))
		}
	case CheckCommand:
		if nc.URL != "" || nc.Method != "" || nc.ExpectedStatus != 0 {
			errs = append(errs, invalidCheck("body.url", "is a URL check's: a command check has none of url, method "+
				"and expected_status"))
		}
		if nc.Command == "" {
			errs = append(errs, invalidCheck("body.command", "is needed for a command check"))
		}
	default:
		errs = append(errs, invalidCheck("body.kind", "must be url or command"))
	}
	return apperr.JoinValidation(errs...)
}

// checkURL checks a URL check's URL, method and status.
func (nc *NewCheck) checkURL() error {
	var errs []error
	u, err := url.Parse(nc.URL)
	switch {
	case len(nc.URL) > 2048:
		errs = append(errs, invalidCheck("body.url", "is longer than 2048 bytes"))
	case err != nil || nc.URL == "":
		errs = append(errs, invalidCheck("body.url", "isn't a URL"))
	case u.Scheme != "http" && u.Scheme != "https":
		errs = append(errs, invalidCheck("body.url", "must be an http:// or https:// URL"))
	case u.Hostname() == "":
		errs = append(errs, invalidCheck("body.url", "has no host"))
	}
	switch nc.Method {
	case http.MethodGet, http.MethodHead, http.MethodPost:
	default:
		errs = append(errs, invalidCheck("body.method", "must be GET, HEAD or POST"))
	}
	if nc.ExpectedStatus < 100 || nc.ExpectedStatus > 599 {
		errs = append(errs, invalidCheck("body.expected_status", "must be an HTTP status, from 100 to 599"))
	}
	return apperr.JoinValidation(errs...)
}

// CreateCheck creates a check of the project, under alerts.checks.manage,
// and a command check under servers.exec too, and records
// alert_check.created. A command check's command is checked as it will
// run: the project's server_exec setting, its servers and its variables.
// The check runs at once, and then every interval.
func (s *Service) CreateCheck(ctx context.Context, projectID string, nc NewCheck) (Check, error) {
	if err := s.RBAC.CheckProject(ctx, rbac.AlertsChecksManage, projectID); err != nil {
		return Check{}, err
	}
	if err := nc.normalize(); err != nil {
		return Check{}, err
	}
	if nc.Kind == CheckCommand {
		if err := s.RBAC.CheckProject(ctx, rbac.ServersExec, projectID); err != nil {
			return Check{}, err
		}
		if s.Commands == nil {
			return Check{}, errors.New("alerts: the master runs no command checks")
		}
		c := Check{Command: nc.Command, ServerIDs: nc.ServerIDs, AllServers: nc.AllServers, NoRoot: nc.NoRoot,
			Timeout: nc.Timeout}
		if err := s.Commands.ValidateCheck(ctx, projectID, c.commandRequest()); err != nil {
			return Check{}, err
		}
	}
	now := s.now().UTC()
	c := Check{
		ID: ids.New(), ProjectID: projectID, Name: nc.Name, Description: nc.Description, Kind: nc.Kind, Method: nc.Method,
		URL: nc.URL, ExpectedStatus: nc.ExpectedStatus, Command: nc.Command, ServerIDs: nc.ServerIDs,
		AllServers: nc.AllServers, NoRoot: nc.NoRoot, Timeout: nc.Timeout, Interval: nc.Interval, For: nc.For,
		Severity: nc.Severity, NextRunAt: now, CreatedBy: request.FromContext(ctx).Principal.ID, CreatedAt: now,
		PatID: deref(pats.IDOf(ctx)),
	}
	if c.Kind == CheckCommand && c.ServerIDs == nil {
		c.ServerIDs = []string{}
	}
	params := queries.CreateAlertCheckParams{
		ID: c.ID, ProjectID: projectID, Name: c.Name, Description: c.Description, Kind: c.Kind,
		TimeoutSeconds: int64(c.Timeout / time.Second), IntervalSeconds: int64(c.Interval / time.Second),
		ForSeconds: int64(c.For / time.Second), Severity: string(c.Severity), NextRunAt: store.TimeToDB(now),
		CreatedBy: c.CreatedBy, CreatedAt: store.TimeToDB(now), PatID: pats.IDOf(ctx),
	}
	details := audit.Details{"name": c.Name, "kind": c.Kind}
	if c.Kind == CheckURL {
		params.Method, params.Url, params.ExpectedStatus = &c.Method, &c.URL, new(int64(c.ExpectedStatus))
		details["url"] = c.URL
	} else {
		raw, err := json.Marshal(c.ServerIDs)
		if err != nil {
			return Check{}, err
		}
		params.Command, params.ServerIDs = &c.Command, new(string(raw))
		params.AllServers, params.NoRoot = new(boolDB(c.AllServers)), new(boolDB(c.NoRoot))
		details["command"], details["server_ids"], details["all"], details["no_root"] = c.Command, c.ServerIDs,
			c.AllServers, c.NoRoot
	}
	err := s.DB.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		n, err := q.CountProjectAlertChecks(ctx, projectID)
		if err != nil {
			return err
		}
		if n >= MaxChecks {
			return ErrCheckLimit
		}
		if err := q.CreateAlertCheck(ctx, params); err != nil {
			return checkErrors.Translate(err)
		}
		return s.Audit.Record(ctx, q, audit.Event{
			Action: audit.AlertCheckCreated, Outcome: audit.Success, ProjectID: projectID,
			TargetType: "alert_check", TargetID: c.ID, Details: details,
		})
	})
	if err != nil {
		return Check{}, fmt.Errorf("alerts: create a check: %w", err)
	}
	s.wakeChecks()
	return c, nil
}

// CheckUpdate is a change of a check (UI-43): each field that isn't nil
// replaces the check's. Its kind doesn't change. ServerIDs replace a
// command check's servers, and turn AllServers off; AllServers true runs it
// on every server, and clears its servers.
type CheckUpdate struct {
	Name, Description, Method, URL, Command *string
	ExpectedStatus                          *int
	ServerIDs                               *[]string
	AllServers, NoRoot                      *bool
	Timeout, Interval, For                  *time.Duration
	Severity                                *Severity
}

// apply returns nc with u's changes, and the names of the fields that u
// changes, as the API names them.
func (u CheckUpdate) apply(nc NewCheck) (NewCheck, []string, error) {
	var changed []string
	set := func(name string, ok bool) {
		if ok {
			changed = append(changed, name)
		}
	}
	setString := func(name string, from *string, to *string) {
		if from != nil {
			*to = *from
		}
		set(name, from != nil)
	}
	setString("name", u.Name, &nc.Name)
	setString("description", u.Description, &nc.Description)
	setString("method", u.Method, &nc.Method)
	setString("url", u.URL, &nc.URL)
	setString("command", u.Command, &nc.Command)
	if u.ExpectedStatus != nil {
		nc.ExpectedStatus = *u.ExpectedStatus
	}
	set("expected_status", u.ExpectedStatus != nil)
	if u.ServerIDs != nil && u.AllServers != nil && *u.AllServers && len(*u.ServerIDs) > 0 {
		return nc, nil, invalidCheck("body.all", "is every server: give server_ids, or all, not both")
	}
	if u.ServerIDs != nil {
		nc.ServerIDs, nc.AllServers = *u.ServerIDs, false
	}
	set("server_ids", u.ServerIDs != nil)
	if u.AllServers != nil {
		nc.AllServers = *u.AllServers
		if nc.AllServers {
			nc.ServerIDs = nil
		}
	}
	set("all", u.AllServers != nil)
	if u.NoRoot != nil {
		nc.NoRoot = *u.NoRoot
	}
	set("no_root", u.NoRoot != nil)
	for _, d := range []struct {
		name     string
		from, to *time.Duration
	}{{"timeout_seconds", u.Timeout, &nc.Timeout}, {"interval_seconds", u.Interval, &nc.Interval}, {"for_seconds", u.For, &nc.For}} {
		if d.from != nil {
			*d.to = *d.from
		}
		set(d.name, d.from != nil)
	}
	if u.Severity != nil {
		nc.Severity = *u.Severity
	}
	set("severity", u.Severity != nil)
	return nc, changed, nil
}

// newCheckOf returns the fields of c, as NewCheck has them.
func newCheckOf(c Check) NewCheck {
	return NewCheck{Name: c.Name, Description: c.Description, Kind: c.Kind, Method: c.Method, URL: c.URL,
		ExpectedStatus: c.ExpectedStatus, Command: c.Command, ServerIDs: c.ServerIDs, AllServers: c.AllServers,
		NoRoot: c.NoRoot, Timeout: c.Timeout, Interval: c.Interval, For: c.For, Severity: c.Severity}
}

// UpdateCheck changes the project's check with the ID (UI-43), under
// alerts.checks.manage, and a command check under servers.exec too, as
// CreateCheck checks a new one, and records alert_check.updated, with the
// fields that changed. A change that changes nothing is a change all the
// same. The check runs at once, as a new one does, and then every
// interval: its alert, if one fires, follows that run.
func (s *Service) UpdateCheck(ctx context.Context, projectID, id string, u CheckUpdate) (Check, error) {
	if err := s.RBAC.CheckProject(ctx, rbac.AlertsChecksManage, projectID); err != nil {
		return Check{}, err
	}
	row, err := s.DB.Read().GetProjectAlertCheck(ctx, queries.GetProjectAlertCheckParams{ProjectID: projectID, ID: id})
	if err != nil {
		return Check{}, checkErrors.Translate(err)
	}
	old := checkOf(row)
	if old.Kind == CheckCommand {
		if err := s.RBAC.CheckProject(ctx, rbac.ServersExec, projectID); err != nil {
			return Check{}, err
		}
	}
	nc, changed, err := u.apply(newCheckOf(old))
	if err != nil {
		return Check{}, err
	}
	if err := nc.normalize(); err != nil {
		return Check{}, err
	}
	if nc.Kind == CheckCommand {
		if s.Commands == nil {
			return Check{}, errors.New("alerts: the master runs no command checks")
		}
		c := Check{Command: nc.Command, ServerIDs: nc.ServerIDs, AllServers: nc.AllServers, NoRoot: nc.NoRoot,
			Timeout: nc.Timeout}
		if err := s.Commands.ValidateCheck(ctx, projectID, c.commandRequest()); err != nil {
			return Check{}, err
		}
	}
	now := s.now().UTC()
	params := queries.UpdateAlertCheckParams{
		ProjectID: projectID, ID: id, Name: nc.Name, Description: nc.Description,
		TimeoutSeconds: int64(nc.Timeout / time.Second), IntervalSeconds: int64(nc.Interval / time.Second),
		ForSeconds: int64(nc.For / time.Second), Severity: string(nc.Severity), NextRunAt: store.TimeToDB(now),
		PatID: pats.IDOf(ctx),
	}
	details := audit.Details{"name": nc.Name, "kind": nc.Kind, "changed": changed}
	if old.Name != nc.Name {
		details["old_name"] = old.Name
	}
	if nc.Kind == CheckURL {
		params.Method, params.Url, params.ExpectedStatus = &nc.Method, &nc.URL, new(int64(nc.ExpectedStatus))
		details["url"] = nc.URL
	} else {
		ids := nc.ServerIDs
		if ids == nil {
			ids = []string{}
		}
		raw, err := json.Marshal(ids)
		if err != nil {
			return Check{}, err
		}
		params.Command, params.ServerIDs = &nc.Command, new(string(raw))
		params.AllServers, params.NoRoot = new(boolDB(nc.AllServers)), new(boolDB(nc.NoRoot))
		details["command"], details["server_ids"], details["all"], details["no_root"] = nc.Command, ids,
			nc.AllServers, nc.NoRoot
	}
	var c Check
	err = s.DB.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		n, err := q.UpdateAlertCheck(ctx, params)
		if err != nil {
			return checkErrors.Translate(err)
		}
		if n == 0 {
			return ErrCheckNotFound
		}
		row, err := q.GetProjectAlertCheck(ctx, queries.GetProjectAlertCheckParams{ProjectID: projectID, ID: id})
		if err != nil {
			return checkErrors.Translate(err)
		}
		c = checkOf(row)
		return s.Audit.Record(ctx, q, audit.Event{
			Action: audit.AlertCheckUpdated, Outcome: audit.Success, ProjectID: projectID,
			TargetType: "alert_check", TargetID: id, Details: details,
		})
	})
	if err != nil {
		return Check{}, fmt.Errorf("alerts: update the check %s: %w", id, err)
	}
	s.wakeChecks()
	return c, nil
}

// RunCheck makes the project's check with the ID run now (UI-43), under
// alerts.checks.manage, rather than at its next interval, and records
// alert_check.run_requested. It runs as it does every interval, with the
// same outcome: its run is a moment later, so the check that it returns
// still has its last run's result. One that runs already runs again once
// it ends.
func (s *Service) RunCheck(ctx context.Context, projectID, id string) (Check, error) {
	if err := s.RBAC.CheckProject(ctx, rbac.AlertsChecksManage, projectID); err != nil {
		return Check{}, err
	}
	var c Check
	err := s.DB.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		now := s.now().UTC()
		row, err := q.RunAlertCheckNow(ctx, queries.RunAlertCheckNowParams{ProjectID: projectID, ID: id,
			NextRunAt: store.TimeToDB(now)})
		if err != nil {
			return checkErrors.Translate(err)
		}
		c = checkOf(row)
		// A check whose token ended is skipped now, and its answer says
		// so (LATER-01).
		if c.PatID != "" {
			ended, err := pats.Ended(ctx, q, c.PatID, now)
			if err != nil {
				return err
			}
			if ended != "" {
				c.SkippedAt, c.SkippedReason = now, pats.Stopped(ended)
				if err := q.SkipAlertCheck(ctx, queries.SkipAlertCheckParams{ProjectID: projectID, ID: id,
					SkippedAt: new(store.TimeToDB(now)), SkippedReason: &c.SkippedReason, PatID: &c.PatID}); err != nil {
					return err
				}
			}
		}
		return s.Audit.Record(ctx, q, audit.Event{
			Action: audit.AlertCheckRunRequested, Outcome: audit.Success, ProjectID: projectID,
			TargetType: "alert_check", TargetID: id, Details: audit.Details{"name": c.Name, "kind": c.Kind},
		})
	})
	if err != nil {
		if apperr.Is(err, apperr.NotFound) {
			return Check{}, ErrCheckNotFound
		}
		return Check{}, fmt.Errorf("alerts: run the check %s: %w", id, err)
	}
	s.wakeChecks()
	return c, nil
}

// checkOf returns the check that a row stores.
func checkOf(row queries.AlertCheck) Check {
	c := Check{
		ID: row.ID, ProjectID: row.ProjectID, Name: row.Name, Description: row.Description, Kind: row.Kind,
		Method: deref(row.Method), URL: deref(row.Url), Command: deref(row.Command),
		Timeout: time.Duration(row.TimeoutSeconds) * time.Second, Interval: time.Duration(row.IntervalSeconds) * time.Second,
		For: time.Duration(row.ForSeconds) * time.Second, Severity: Severity(row.Severity),
		NextRunAt: store.TimeFromDB(row.NextRunAt), LastRunAt: store.NullTimeFromDB(row.LastRunAt),
		LastSummary: deref(row.LastSummary), CreatedBy: row.CreatedBy, CreatedAt: store.TimeFromDB(row.CreatedAt),
	}
	if row.ExpectedStatus != nil {
		c.ExpectedStatus = int(*row.ExpectedStatus)
	}
	if row.ServerIDs != nil {
		_ = json.Unmarshal([]byte(*row.ServerIDs), &c.ServerIDs)
	}
	c.AllServers = row.AllServers != nil && *row.AllServers == 1
	c.NoRoot = row.NoRoot != nil && *row.NoRoot == 1
	if row.LastOk != nil {
		c.LastOK = new(*row.LastOk == 1)
	}
	c.PatID, c.SkippedAt, c.SkippedReason = deref(row.PatID), store.NullTimeFromDB(row.SkippedAt), deref(row.SkippedReason)
	return c
}

// ListChecks returns up to limit of the project's checks, under
// alerts.read, in the order of their names, from the one after the name
// after, or from the first when it's "".
func (s *Service) ListChecks(ctx context.Context, projectID, after string, limit int) ([]Check, error) {
	if err := s.RBAC.CheckProject(ctx, rbac.AlertsRead, projectID); err != nil {
		return nil, err
	}
	rows, err := s.DB.Read().ListProjectAlertChecks(ctx, queries.ListProjectAlertChecksParams{
		ProjectID: projectID, AfterName: after, RowLimit: int64(limit),
	})
	if err != nil {
		return nil, fmt.Errorf("alerts: list the checks of %s: %w", projectID, err)
	}
	out := make([]Check, len(rows))
	for i, row := range rows {
		out[i] = checkOf(row)
	}
	return out, nil
}

// GetCheck returns the project's check with the ID, under alerts.read.
func (s *Service) GetCheck(ctx context.Context, projectID, id string) (Check, error) {
	if err := s.RBAC.CheckProject(ctx, rbac.AlertsRead, projectID); err != nil {
		return Check{}, err
	}
	row, err := s.DB.Read().GetProjectAlertCheck(ctx, queries.GetProjectAlertCheckParams{ProjectID: projectID, ID: id})
	if err != nil {
		return Check{}, checkErrors.Translate(err)
	}
	return checkOf(row), nil
}

// DeleteCheck deletes the project's check with the ID, under
// alerts.checks.manage, records alert_check.deleted, and resolves its
// alerts: nothing checks them any more.
func (s *Service) DeleteCheck(ctx context.Context, projectID, id string) error {
	if err := s.RBAC.CheckProject(ctx, rbac.AlertsChecksManage, projectID); err != nil {
		return err
	}
	err := s.DB.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		row, err := q.DeleteProjectAlertCheck(ctx, queries.DeleteProjectAlertCheckParams{ProjectID: projectID, ID: id})
		if err != nil {
			return checkErrors.Translate(err)
		}
		return s.Audit.Record(ctx, q, audit.Event{
			Action: audit.AlertCheckDeleted, Outcome: audit.Success, ProjectID: projectID,
			TargetType: "alert_check", TargetID: id, Details: audit.Details{"name": row.Name, "kind": row.Kind},
		})
	})
	if err != nil {
		if apperr.Is(err, apperr.NotFound) {
			return ErrCheckNotFound
		}
		return fmt.Errorf("alerts: delete the check %s: %w", id, err)
	}
	s.enqueue(func(ctx context.Context) {
		s.resolveWhere(ctx, func(a *Alert) bool {
			return a.ProjectID == projectID && a.Rule == RuleCustomCheck && a.Target.Type == TargetCheck && a.Target.ID == id
		})
	})
	return nil
}

// checkLoop runs the checks that are due, ChecksAtOnce at a time, every
// second and whenever a check is created or ends, until ctx is done.
func (s *Service) checkLoop(ctx context.Context) {
	ticker := time.NewTicker(checkEvery)
	defer ticker.Stop()
	for {
		s.runDueChecks(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		case <-s.checks.wake:
		}
	}
}

// runDueChecks starts the checks that are due, as many as there's room
// for: each is claimed, its next run moved an interval ahead, before it
// starts, so that it runs once.
func (s *Service) runDueChecks(ctx context.Context) {
	s.checks.mu.Lock()
	room := ChecksAtOnce - len(s.checks.running)
	s.checks.mu.Unlock()
	if room <= 0 {
		return
	}
	now := s.now()
	rows, err := s.DB.Read().ListDueAlertChecks(ctx, queries.ListDueAlertChecksParams{
		Now: store.TimeToDB(now), RowLimit: int64(room + ChecksAtOnce),
	})
	if err != nil {
		if ctx.Err() == nil {
			s.Log.Error("alerts: can't list the checks that are due", "error", err.Error())
		}
		return
	}
	for _, row := range rows {
		if room == 0 {
			return
		}
		s.checks.mu.Lock()
		busy := s.checks.running[row.ID]
		s.checks.mu.Unlock()
		if busy {
			continue
		}
		c := checkOf(row)
		var n int64
		err := s.DB.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
			var err error
			n, err = q.ClaimAlertCheck(ctx, queries.ClaimAlertCheckParams{
				ProjectID: c.ProjectID, ID: c.ID, WasDueAt: row.NextRunAt, NextRunAt: store.TimeToDB(now.Add(c.Interval)),
			})
			return err
		})
		if err != nil {
			if ctx.Err() == nil {
				s.Log.Error("alerts: can't claim a check", "check_id", c.ID, "error", err.Error())
			}
			return
		}
		if n == 0 {
			continue
		}
		if skipped, err := s.skipEnded(ctx, c, now); err != nil || skipped {
			if err != nil && ctx.Err() == nil {
				s.Log.Error("alerts: can't check a check's token", "check_id", c.ID, "error", err.Error())
			}
			continue
		}
		room--
		s.checks.mu.Lock()
		s.checks.running[c.ID] = true
		s.checks.mu.Unlock()
		s.eng.watchers.Go(func() { s.runCheck(ctx, c, now) })
	}
}

// skipEnded skips the check, which runs no more, when the personal access
// token that set it up is revoked or expired at now (LATER-01): it records
// when and why, and reports whether it skipped it. Its alerts stay as they
// are, since it didn't run; a change with a session or another active
// token takes it over.
func (s *Service) skipEnded(ctx context.Context, c Check, now time.Time) (bool, error) {
	if c.PatID == "" {
		return false, nil
	}
	ended, err := pats.Ended(ctx, s.DB.Read(), c.PatID, now)
	if err != nil || ended == "" {
		return false, err
	}
	err = s.DB.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		return q.SkipAlertCheck(ctx, queries.SkipAlertCheckParams{
			ProjectID: c.ProjectID, ID: c.ID, SkippedAt: new(store.TimeToDB(now)), SkippedReason: new(pats.Stopped(ended)),
			PatID: &c.PatID,
		})
	})
	return true, err
}

// checkOutcome is how a check's run went: passed, or what failed, with its
// figure, such as a status.
type checkOutcome struct {
	ok      bool
	summary string
	value   *float64
}

// runCheck runs the check, which started at the time at, and queues its
// outcome for the engine's loop, unless ctx ended first.
func (s *Service) runCheck(ctx context.Context, c Check, at time.Time) {
	defer func() {
		s.checks.mu.Lock()
		delete(s.checks.running, c.ID)
		s.checks.mu.Unlock()
		s.wakeChecks()
	}()
	var o checkOutcome
	if c.Kind == CheckURL {
		o = s.runURLCheck(ctx, c)
	} else {
		o = s.runCommandCheck(ctx, c)
	}
	if ctx.Err() != nil {
		return
	}
	o.summary = cut("Check "+c.Name+": "+o.summary, maxSummary)
	s.enqueue(func(ctx context.Context) { s.applyCheck(ctx, c, o, at) })
}

// cut returns s, cut to at most n bytes of whole characters, with "…" at
// the end when it was cut.
func cut(s string, n int) string {
	if len(s) <= n {
		return s
	}
	// A character that the cut splits is dropped.
	return strings.ToValidUTF8(s[:n-len("…")], "") + "…"
}

// runURLCheck sends the check's request, and compares the status with the
// expected one. The answer is read, up to 64 KiB, and thrown away.
func (s *Service) runURLCheck(ctx context.Context, c Check) checkOutcome {
	rctx, cancel := context.WithTimeout(ctx, c.Timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(rctx, c.Method, c.URL, nil)
	if err != nil {
		return checkOutcome{summary: "the URL isn't one that a request can go to"}
	}
	req.Header.Set("User-Agent", "myLab")
	resp, err := s.checks.client.Do(req)
	if err != nil {
		return checkOutcome{summary: egress.Describe(err, c.Timeout)}
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxAnswerBytes))
	_ = resp.Body.Close()
	status := float64(resp.StatusCode)
	if resp.StatusCode == c.ExpectedStatus {
		return checkOutcome{ok: true, summary: fmt.Sprintf("HTTP %d", resp.StatusCode), value: &status}
	}
	return checkOutcome{summary: fmt.Sprintf("HTTP %d, expected %d", resp.StatusCode, c.ExpectedStatus), value: &status}
}

// runCommandCheck runs the check's command on its servers, and fails when
// it fails on any: the summary names the first that failed, with the last
// line of its output, and the figure is how many failed.
func (s *Service) runCommandCheck(ctx context.Context, c Check) checkOutcome {
	if s.Commands == nil {
		return checkOutcome{summary: "the master runs no command checks"}
	}
	results, err := s.Commands.Check(ctx, c.ProjectID, c.commandRequest())
	if err != nil {
		if ae, ok := errors.AsType[*apperr.Error](err); ok {
			return checkOutcome{summary: "the command can't run: " + ae.Message}
		}
		s.Log.Error("alerts: can't run a command check", "check_id", c.ID, "error", err.Error())
		return checkOutcome{summary: "the command can't run"}
	}
	var failed []serverexecs.CheckResult
	for _, r := range results {
		if r.Failed() {
			failed = append(failed, r)
		}
	}
	n := float64(len(failed))
	if len(failed) == 0 {
		return checkOutcome{ok: true, summary: fmt.Sprintf("exit 0 on %d servers", len(results)), value: &n}
	}
	first := failed[0]
	var what string
	switch {
	case first.Error != nil:
		what = first.Name + ": " + *first.Error
		if first.Message != nil {
			what += ", " + *first.Message
		}
	default:
		what = fmt.Sprintf("%s exited with %d", first.Name, *first.ExitCode)
	}
	if first.LastLine != "" {
		what += ": " + first.LastLine
	}
	if len(results) > 1 {
		what = fmt.Sprintf("%d of %d servers failed; %s", len(failed), len(results), what)
	}
	return checkOutcome{summary: what, value: &n}
}

// applyCheck records the outcome of the check's run at the time at, and
// raises its alert, or ends it: a check that was deleted meanwhile is left
// alone, since its deletion resolved its alerts.
func (s *Service) applyCheck(ctx context.Context, c Check, o checkOutcome, at time.Time) {
	err := s.DB.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		return q.RecordAlertCheckRun(ctx, queries.RecordAlertCheckRunParams{
			ProjectID: c.ProjectID, ID: c.ID, At: new(store.TimeToDB(at)), Ok: new(boolDB(o.ok)), Summary: &o.summary,
		})
	})
	if err != nil {
		s.Log.Error("alerts: can't record a check's run", "check_id", c.ID, "error", err.Error())
	}
	exists, err := s.DB.Read().AlertCheckExists(ctx, queries.AlertCheckExistsParams{ProjectID: c.ProjectID, ID: c.ID})
	if errors.Is(err, sql.ErrNoRows) || (err == nil && !exists) {
		return
	}
	if err != nil {
		s.Log.Error("alerts: can't check a check", "check_id", c.ID, "error", err.Error())
		return
	}
	var obs []observation
	if !o.ok {
		obs = []observation{{rule: RuleCustomCheck, severity: c.Severity, own: true, ownFor: c.For,
			target: Target{Type: TargetCheck, ID: c.ID, Name: c.Name}, summary: o.summary, value: o.value}}
	}
	s.reconcile(ctx, c.ProjectID, obs, func(a *Alert) bool {
		return a.Rule == RuleCustomCheck && a.Target.Type == TargetCheck && a.Target.ID == c.ID
	}, at)
}
